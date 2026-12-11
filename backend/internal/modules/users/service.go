package users

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
)

// CreateInput / UpdateInput 是管理员提交的账号信息。
// 密码永远单独走 ResetPassword，不混在资料更新里，避免误清空密码。
type CreateInput struct {
	Email    string
	Name     string
	Password string
	Role     string
}

type UpdateInput struct {
	Name  string
	Email string
	Role  string
}

type Service struct {
	repo  *Repository
	audit *audit.Repository
	log   *slog.Logger
}

func NewService(repo *Repository, auditRepo *audit.Repository, log *slog.Logger) *Service {
	return &Service{repo: repo, audit: auditRepo, log: log}
}

func (s *Service) List(ctx context.Context) ([]View, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.toView())
	}
	return out, nil
}

func (s *Service) Create(ctx context.Context, in CreateInput, actor identity.User) (View, error) {
	email, name, err := normalizeIdentity(in.Email, in.Name)
	if err != nil {
		return View{}, err
	}
	if err := validatePassword(in.Password); err != nil {
		return View{}, err
	}
	role, err := parseRole(in.Role)
	if err != nil {
		return View{}, err
	}
	if existing, err := s.repo.FindByEmail(ctx, email); err != nil {
		return View{}, err
	} else if existing != nil {
		return View{}, apperr.Conflict("该邮箱已被其他账号使用")
	}

	hash, err := hashPassword(in.Password)
	if err != nil {
		return View{}, err
	}
	rec := Record{
		ID: uuid.NewString(), Email: email, Name: name,
		PasswordHash: hash, Role: role, CreatedAt: clock.Now(),
	}
	if err := s.repo.Create(ctx, rec); err != nil {
		return View{}, err
	}
	s.record(ctx, actor, "user.create", rec.ID,
		fmt.Sprintf("创建账号 %s（%s），角色 %s", rec.Name, rec.Email, role.Label()))
	return rec.toView(), nil
}

func (s *Service) Update(ctx context.Context, id string, in UpdateInput, actor identity.User) (View, error) {
	target, err := s.mustFind(ctx, id)
	if err != nil {
		return View{}, err
	}
	email, name, err := normalizeIdentity(in.Email, in.Name)
	if err != nil {
		return View{}, err
	}
	role, err := parseRole(in.Role)
	if err != nil {
		return View{}, err
	}

	if email != target.Email {
		if existing, err := s.repo.FindByEmail(ctx, email); err != nil {
			return View{}, err
		} else if existing != nil && existing.ID != id {
			return View{}, apperr.Conflict("该邮箱已被其他账号使用")
		}
	}

	// 系统必须始终留有一个可管理账号，否则所有人都被锁在门外。
	if target.Role == identity.RoleAdmin && role != identity.RoleAdmin {
		if id == actor.ID {
			return View{}, apperr.Conflict("不能取消自己的管理员权限，请先由另一位管理员接管")
		}
		admins, err := s.repo.CountAdmins(ctx)
		if err != nil {
			return View{}, err
		}
		if admins <= 1 {
			return View{}, apperr.Conflict("系统必须保留至少一个管理员")
		}
	}

	if err := s.repo.Update(ctx, id, name, email, role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return View{}, apperr.NotFound("用户")
		}
		return View{}, err
	}

	detail := fmt.Sprintf("修改账号 %s（%s）", name, email)
	if role != target.Role {
		detail += fmt.Sprintf("，角色 %s → %s", target.Role.Label(), role.Label())
		// 角色变了就作废旧会话，避免旧 refresh token 续出带旧权限的令牌。
		if err := s.repo.RevokeSessions(ctx, id); err != nil {
			return View{}, err
		}
		detail += "，已要求重新登录"
	}
	s.record(ctx, actor, "user.update", id, detail)

	latest, err := s.mustFind(ctx, id)
	if err != nil {
		return View{}, err
	}
	return latest.toView(), nil
}

func (s *Service) ResetPassword(ctx context.Context, id, password string, actor identity.User) error {
	target, err := s.mustFind(ctx, id)
	if err != nil {
		return err
	}
	if err := validatePassword(password); err != nil {
		return err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	if err := s.repo.UpdatePasswordHash(ctx, id, hash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("用户")
		}
		return err
	}
	if err := s.repo.RevokeSessions(ctx, id); err != nil {
		return err
	}
	s.record(ctx, actor, "user.password.reset", id,
		fmt.Sprintf("重置账号 %s（%s）的密码，已强制其重新登录", target.Name, target.Email))
	return nil
}

func (s *Service) Delete(ctx context.Context, id string, actor identity.User) error {
	target, err := s.mustFind(ctx, id)
	if err != nil {
		return err
	}
	if id == actor.ID {
		return apperr.Conflict("不能删除当前登录的账号")
	}
	if err := s.repo.Delete(ctx, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("用户")
		}
		return err
	}
	s.record(ctx, actor, "user.delete", id,
		fmt.Sprintf("删除账号 %s（%s）", target.Name, target.Email))
	return nil
}

func (s *Service) mustFind(ctx context.Context, id string) (*Record, error) {
	rec, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, apperr.NotFound("用户")
	}
	return rec, nil
}

func (s *Service) record(ctx context.Context, actor identity.User, action, targetID, detail string) {
	err := s.audit.Record(ctx, audit.Entry{
		ActorID: actor.ID, ActorName: actor.Name, Action: action,
		TargetType: "user", TargetID: targetID, Detail: detail,
	})
	if err != nil {
		s.log.Error("写用户管理审计失败", "action", action, "targetId", targetID, "error", err)
	}
}

// ── 校验工具 ────────────────────────────────────────────────

func normalizeIdentity(email, name string) (string, string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	name = strings.TrimSpace(name)
	if email == "" || len(email) > 120 || !strings.Contains(email, "@") || strings.ContainsAny(email, " \t") {
		return "", "", apperr.Validation("请输入合法的邮箱地址", nil)
	}
	if name == "" || len([]rune(name)) > 40 {
		return "", "", apperr.Validation("姓名不能为空且不超过 40 个字符", nil)
	}
	return email, name, nil
}

func parseRole(raw string) (identity.Role, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return identity.RoleViewer, nil
	}
	role := identity.Role(raw)
	if !role.Valid() {
		return "", apperr.Validation("角色只能是 admin / operator / approver / viewer", nil)
	}
	return role, nil
}

func validatePassword(password string) error {
	if len([]rune(password)) < 8 {
		return apperr.Validation("密码至少 8 个字符", nil)
	}
	if len([]rune(password)) > 128 {
		return apperr.Validation("密码不能超过 128 个字符", nil)
	}
	return nil
}

func hashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", apperr.Internal("生成密码摘要失败", err)
	}
	return string(hash), nil
}

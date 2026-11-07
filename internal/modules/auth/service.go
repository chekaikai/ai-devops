package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
)

// Session 是一次成功登录/刷新后返回给客户端的凭据集合。
type Session struct {
	AccessToken      string
	RefreshToken     string
	RefreshExpiresAt time.Time
	User             identity.User
}

// Service 负责认证与令牌生命周期。
type Service struct {
	repo  *Repository
	audit *audit.Repository
	cfg   config.Auth
	log   *slog.Logger
}

func NewService(repo *Repository, auditRepo *audit.Repository, cfg config.Auth, log *slog.Logger) *Service {
	return &Service{repo: repo, audit: auditRepo, cfg: cfg, log: log}
}

// accessClaims 是 JWT 负载。
// 带上 name/role 是为了让鉴权中间件不必每次请求都查库——
// 代价是用户改角色后旧令牌在有效期内仍持原角色，15 分钟的窗口可以接受。
type accessClaims struct {
	Role  string `json:"role"`
	Name  string `json:"name"`
	Email string `json:"email"`
	jwt.RegisteredClaims
}

// Login 校验账号口令并签发一对令牌。账号可以是完整邮箱，也可以是邮箱 @ 前的账号名。
func (s *Service) Login(ctx context.Context, account, password string) (*Session, error) {
	user, err := s.repo.FindUserByAccount(ctx, account)
	if err != nil {
		return nil, err
	}

	// 用户不存在时也走一次 bcrypt 比较，避免「响应快 = 用户不存在」的时序侧信道。
	if user == nil {
		_ = bcrypt.CompareHashAndPassword([]byte("$2a$10$invalidinvalidinvalidinvalidinvalidinvalidinvalidinvalidin"), []byte(password))
		return nil, apperr.Unauthorized("邮箱或密码不正确")
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)); err != nil {
		s.log.Warn("登录失败：口令不匹配", "email", user.Email)
		return nil, apperr.Unauthorized("邮箱或密码不正确")
	}

	if !user.Role.Valid() {
		return nil, apperr.Forbidden("账号角色配置异常，请联系管理员")
	}

	session, err := s.issueSession(ctx, user, "")
	if err != nil {
		return nil, err
	}
	s.log.Info("登录成功", "userId", user.ID, "email", user.Email, "role", user.Role)
	return session, nil
}

// Refresh 用 refresh token 换新的一对令牌，并轮换掉旧的 refresh token。
func (s *Service) Refresh(ctx context.Context, token string) (*Session, error) {
	return s.refreshOne(ctx, token)
}

// RefreshAny 依次尝试 tokens 里的每个 refresh token，返回第一个能成功刷新的会话。
//
// 背景：新旧版本后端曾用同一个 cookie 名（pcxx_rt）但不同 Path 签发 cookie，
// 浏览器可能同时携带多个同名 cookie（旧版 token 排在前）。逐个 token 尝试，
// 跳过「数据库里查不到」的旧 token（无害），找到仍有效的那个，避免旧 token
// 挡住新 token 导致刷新失败、用户被踢回登录页。
func (s *Service) RefreshAny(ctx context.Context, tokens []string) (*Session, error) {
	var lastErr error
	for _, token := range tokens {
		if token == "" {
			continue
		}
		session, err := s.refreshOne(ctx, token)
		if err == nil {
			return session, nil
		}
		// 只有「会话不存在」（token 在库中查不到）才继续尝试下一个；
		// 重放、过期、账号异常等错误是真正的失败，直接返回，不再掩盖。
		if isUnknownToken(err) {
			lastErr = err
			continue
		}
		return nil, err
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, apperr.Unauthorized("缺少会话凭据，请重新登录")
}

func (s *Service) refreshOne(ctx context.Context, token string) (*Session, error) {
	if token == "" {
		return nil, apperr.Unauthorized("缺少会话凭据，请重新登录")
	}

	record, err := s.repo.FindRefreshTokenByHash(ctx, hashToken(token))
	if err != nil {
		return nil, err
	}
	// 找不到就是伪造或凭空构造的，按未认证处理。
	if record == nil {
		return nil, apperr.Unauthorized("会话不存在，请重新登录")
	}

	// 已作废的令牌被再次使用 = 重放：典型场景是令牌被窃取后两边都在刷新。
	// 这里直接清空该用户全部会话，宁可让用户重新登录，也不能让攻击者维持访问。
	if record.RevokedAt.Valid {
		s.log.Warn("检测到 refresh token 重放，已撤销该用户全部会话", "userId", record.UserID, "tokenId", record.ID)
		if err := s.repo.RevokeAllForUser(ctx, record.UserID); err != nil {
			return nil, err
		}
		return nil, apperr.Unauthorized("会话已失效，请重新登录")
	}

	if !clock.After(record.ExpiresAt, time.Now()) {
		return nil, apperr.TokenExpired("会话已过期，请重新登录")
	}

	user, err := s.repo.FindUserByID(ctx, record.UserID)
	if err != nil {
		return nil, err
	}
	if user == nil {
		return nil, apperr.Unauthorized("账号不存在，请重新登录")
	}

	session, err := s.issueSession(ctx, user, record.ID)
	if err != nil {
		return nil, err
	}
	return session, nil
}

// isUnknownToken 判断错误是否表示「token 在库中查不到」（可安全跳过继续尝试）。
// 只有这一种情况允许 RefreshAny 继续尝试下一个 token；重放/过期/账号异常必须停止。
func isUnknownToken(err error) bool {
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		return false
	}
	return appErr.Code == apperr.CodeUnauthorized && appErr.Message == "会话不存在，请重新登录"
}

// Logout 作废当前 refresh token。access token 无法主动失效，
// 但它只有 15 分钟有效期，且前端会立即丢弃，风险可控。
func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	record, err := s.repo.FindRefreshTokenByHash(ctx, hashToken(token))
	if err != nil {
		return err
	}
	if record == nil || record.RevokedAt.Valid {
		return nil
	}
	return s.repo.RevokeToken(ctx, record.ID, "")
}

// Authenticate 校验 access token 并返回操作者。
//
// 解析完 JWT 后会回库读一次用户：管理员改角色、改邮箱或删号后，
// 手里那张还没过期的令牌不能继续带着旧权限访问。运维平台请求量很低，
// 一次主键查询换「权限变更即时生效 + 删号即时下线」是划算的。
func (s *Service) Authenticate(ctx context.Context, token string) (identity.User, error) {
	claims := &accessClaims{}
	parsed, err := jwt.ParseWithClaims(token, claims, func(t *jwt.Token) (any, error) {
		// 只接受 HMAC：若允许 alg=none 或 RSA，攻击者可自签令牌。
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("不支持的签名算法 %v", t.Header["alg"])
		}
		return []byte(s.cfg.AccessSecret), nil
	}, jwt.WithValidMethods([]string{"HS256"}))

	if err != nil {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return identity.User{}, apperr.TokenExpired("登录状态已过期，请刷新后重试")
		}
		return identity.User{}, apperr.Unauthorized("登录凭据无效，请重新登录")
	}
	if !parsed.Valid {
		return identity.User{}, apperr.Unauthorized("登录凭据无效，请重新登录")
	}

	if tokenRole := identity.Role(claims.Role); !tokenRole.Valid() {
		return identity.User{}, apperr.Unauthorized("登录凭据中的角色非法")
	}

	fresh, err := s.repo.FindUserByID(ctx, claims.Subject)
	if err != nil {
		return identity.User{}, err
	}
	if fresh == nil {
		return identity.User{}, apperr.Unauthorized("账号已不存在，请重新登录")
	}
	if !fresh.Role.Valid() {
		return identity.User{}, apperr.Forbidden("账号角色配置异常，请联系管理员")
	}
	return identity.User{ID: fresh.ID, Email: fresh.Email, Name: fresh.Name, Role: fresh.Role}, nil
}

// ChangeOwnPassword 修改当前登录者自己的密码。
// 需要校验原密码；成功后撤销该用户全部会话（含当前这次），前端应引导重新登录。
func (s *Service) ChangeOwnPassword(ctx context.Context, user identity.User, oldPassword, newPassword string) error {
	if oldPassword == "" {
		return apperr.Validation("请输入原密码", nil)
	}
	if n := len([]rune(newPassword)); n < 8 || n > 128 {
		return apperr.Validation("新密码长度需在 8~128 个字符之间", nil)
	}
	if newPassword == oldPassword {
		return apperr.Validation("新密码不能与原密码相同", nil)
	}

	rec, err := s.repo.FindUserByID(ctx, user.ID)
	if err != nil {
		return err
	}
	if rec == nil {
		return apperr.Unauthorized("账号不存在，请重新登录")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(rec.PasswordHash), []byte(oldPassword)); err != nil {
		return apperr.Validation("原密码不正确", nil)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return apperr.Internal("生成密码摘要失败", err)
	}
	if err := s.repo.UpdatePasswordHash(ctx, user.ID, string(hash)); err != nil {
		return err
	}
	if err := s.repo.RevokeAllForUser(ctx, user.ID); err != nil {
		return err
	}
	if s.audit != nil {
		if err := s.audit.Record(ctx, audit.Entry{
			ActorID: user.ID, ActorName: user.Name, Action: "user.password.change",
			TargetType: "user", TargetID: user.ID, Detail: "修改了自己的登录密码，全部会话已失效",
		}); err != nil {
			s.log.Error("写改密审计失败", "userId", user.ID, "error", err)
		}
	}
	return nil
}

// Me 按 ID 读取用户最新信息，用于 GET /auth/me。
func (s *Service) Me(ctx context.Context, id string) (identity.User, error) {
	user, err := s.repo.FindUserByID(ctx, id)
	if err != nil {
		return identity.User{}, err
	}
	if user == nil {
		return identity.User{}, apperr.NotFound("用户")
	}
	return identity.User{ID: user.ID, Email: user.Email, Name: user.Name, Role: user.Role}, nil
}

// issueSession 生成 access + refresh 令牌。
// previousTokenID 非空时表示这是一次轮换，需要把旧令牌标记为已作废。
func (s *Service) issueSession(ctx context.Context, user *UserRecord, previousTokenID string) (*Session, error) {
	accessToken, err := s.signAccess(user)
	if err != nil {
		return nil, err
	}

	rawRefresh, err := randomToken()
	if err != nil {
		return nil, apperr.Internal("生成会话凭据失败", err)
	}

	expiresAt := time.Now().AddDate(0, 0, s.cfg.RefreshTTLDays)
	record := RefreshTokenRecord{
		ID:        uuid.NewString(),
		UserID:    user.ID,
		TokenHash: hashToken(rawRefresh),
		ExpiresAt: clock.Format(expiresAt),
	}
	if err := s.repo.InsertRefreshToken(ctx, record); err != nil {
		return nil, err
	}

	if previousTokenID != "" {
		if err := s.repo.RevokeToken(ctx, previousTokenID, record.ID); err != nil {
			return nil, err
		}
	}

	return &Session{
		AccessToken:      accessToken,
		RefreshToken:     rawRefresh,
		RefreshExpiresAt: expiresAt,
		User:             identity.User{ID: user.ID, Email: user.Email, Name: user.Name, Role: user.Role},
	}, nil
}

func (s *Service) signAccess(user *UserRecord) (string, error) {
	now := time.Now()
	claims := accessClaims{
		Role:  string(user.Role),
		Name:  user.Name,
		Email: user.Email,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   user.ID,
			Issuer:    "pcxx-ops-platform",
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(s.cfg.AccessTTL)),
		},
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(s.cfg.AccessSecret))
	if err != nil {
		return "", apperr.Internal("签发访问令牌失败", err)
	}
	return signed, nil
}

// randomToken 生成 256 位随机串。用 crypto/rand，
// 不用 math/rand——后者可预测，等于把会话交给运气。
func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("读取随机数失败: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// hashToken 只存摘要不存原文：数据库泄露时攻击者也拿不到可用的 refresh token。
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

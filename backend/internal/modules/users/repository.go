// Package users 提供账号与角色权限的管理能力（仅管理员可用）。
//
// 与 auth 模块的分工：auth 管「当前登录者是谁、令牌怎么签」，
// users 管「管理员怎么维护账号」。两者共用同一张 users 表，但写路径互不重叠。
package users

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/store"
)

// Record 是 users 表的一行。PasswordHash 只在服务端使用，绝不出现在任何 API 响应里。
type Record struct {
	ID           string
	Email        string
	Name         string
	PasswordHash string
	Role         identity.Role
	CreatedAt    string
}

// View 是返回给浏览器的用户信息：明确不含密码哈希。
type View struct {
	ID        string `json:"id"`
	Email     string `json:"email"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	RoleLabel string `json:"roleLabel"`
	CreatedAt string `json:"createdAt"`
}

func (r Record) toView() View {
	return View{
		ID: r.ID, Email: r.Email, Name: r.Name,
		Role: string(r.Role), RoleLabel: r.Role.Label(), CreatedAt: r.CreatedAt,
	}
}

type Repository struct{ db *store.DB }

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

const userCols = `id, email, name, password_hash, role, created_at`

func scanUser(row *sql.Row) (*Record, error) {
	var u Record
	var role string
	err := row.Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &role, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取用户失败: %w", err)
	}
	u.Role = identity.Role(role)
	return &u, nil
}

func scanUsers(rows *sql.Rows) ([]Record, error) {
	out := []Record{}
	for rows.Next() {
		var u Record
		var role string
		if err := rows.Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &role, &u.CreatedAt); err != nil {
			return nil, fmt.Errorf("扫描用户列表失败: %w", err)
		}
		u.Role = identity.Role(role)
		out = append(out, u)
	}
	return out, rows.Err()
}

func (r *Repository) List(ctx context.Context) ([]Record, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+userCols+` FROM users ORDER BY created_at ASC, email ASC`)
	if err != nil {
		return nil, fmt.Errorf("查询用户列表失败: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanUsers(rows)
}

func (r *Repository) FindByID(ctx context.Context, id string) (*Record, error) {
	return scanUser(r.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

func (r *Repository) FindByEmail(ctx context.Context, email string) (*Record, error) {
	return scanUser(r.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE email = ?`, email))
}

func (r *Repository) Create(ctx context.Context, u Record) error {
	const q = `INSERT INTO users (id, email, name, password_hash, role, created_at) VALUES (?, ?, ?, ?, ?, ?)`
	if _, err := r.db.ExecContext(ctx, q, u.ID, u.Email, u.Name, u.PasswordHash, string(u.Role), u.CreatedAt); err != nil {
		return fmt.Errorf("创建用户失败: %w", err)
	}
	return nil
}

// Update 只改展示信息与角色，不动密码。
func (r *Repository) Update(ctx context.Context, id, name, email string, role identity.Role) error {
	res, err := r.db.ExecContext(ctx, `UPDATE users SET name = ?, email = ?, role = ? WHERE id = ?`,
		name, email, string(role), id)
	if err != nil {
		return fmt.Errorf("更新用户失败: %w", err)
	}
	return ensureAffected(res)
}

func (r *Repository) UpdatePasswordHash(ctx context.Context, id, hash string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, id)
	if err != nil {
		return fmt.Errorf("更新密码失败: %w", err)
	}
	return ensureAffected(res)
}

func (r *Repository) Delete(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除用户失败: %w", err)
	}
	return ensureAffected(res)
}

func (r *Repository) CountAdmins(ctx context.Context) (int, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&n); err != nil {
		return 0, fmt.Errorf("统计管理员数量失败: %w", err)
	}
	return n, nil
}

// RevokeSessions 让目标用户的全部 refresh token 立即作废：
// 改角色、重置密码、删号之后，不能让旧会话继续带着旧权限访问。
func (r *Repository) RevokeSessions(ctx context.Context, userID string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE refresh_tokens SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`, clock.Now(), userID)
	if err != nil {
		return fmt.Errorf("撤销用户会话失败: %w", err)
	}
	return nil
}

func ensureAffected(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

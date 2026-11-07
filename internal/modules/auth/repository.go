// Package auth 负责身份认证与会话管理。
//
// 会话模型（沿用 Node 版并保持行为一致）：
//   - access token：JWT，15 分钟，只存在前端内存里，不落 localStorage；
//   - refresh token：随机串，放在 httpOnly cookie，数据库只存 sha256 摘要；
//   - 每次刷新都轮换 refresh token，旧的立刻作废；
//   - 检测到已作废的 token 被再次使用（重放）时，撤销该用户的全部会话。
package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/store"
)

// UserRecord 是 users 表的一行。
type UserRecord struct {
	ID           string
	Email        string
	Name         string
	PasswordHash string
	Role         identity.Role
	CreatedAt    string
}

// RefreshTokenRecord 是 refresh_tokens 表的一行。
type RefreshTokenRecord struct {
	ID         string
	UserID     string
	TokenHash  string
	ExpiresAt  string
	RevokedAt  sql.NullString
	ReplacedBy sql.NullString
	CreatedAt  string
}

// Repository 是 auth 模块的持久化边界。
type Repository struct {
	db *store.DB
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

func (r *Repository) FindUserByEmail(ctx context.Context, email string) (*UserRecord, error) {
	const q = `SELECT id, email, name, password_hash, role, created_at FROM users WHERE email = ?`
	return scanUser(r.db.QueryRowContext(ctx, q, email))
}

func (r *Repository) FindUserByID(ctx context.Context, id string) (*UserRecord, error) {
	const q = `SELECT id, email, name, password_hash, role, created_at FROM users WHERE id = ?`
	return scanUser(r.db.QueryRowContext(ctx, q, id))
}

func scanUser(row *sql.Row) (*UserRecord, error) {
	var u UserRecord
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

// FindUserByAccount 支持两种登录名：完整邮箱，或邮箱 @ 前的账号名。
// 账号名必须唯一命中；同名前缀有多个账号时按「用户不存在」处理，避免歧义登录。
func (r *Repository) FindUserByAccount(ctx context.Context, account string) (*UserRecord, error) {
	account = strings.ToLower(strings.TrimSpace(account))
	if account == "" {
		return nil, nil
	}
	if u, err := r.FindUserByEmail(ctx, account); err != nil || u != nil {
		return u, err
	}
	if strings.Contains(account, "@") {
		return nil, nil
	}

	// 用字符串精确比较而不是 LIKE：账号名里的 _ / % 不能被当成通配符。
	const q = `SELECT id, email, name, password_hash, role, created_at
	           FROM users WHERE lower(substr(email, 1, instr(email, '@') - 1)) = ? LIMIT 2`
	rows, err := r.db.QueryContext(ctx, q, account)
	if err != nil {
		return nil, fmt.Errorf("按账号查询用户失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var found *UserRecord
	count := 0
	for rows.Next() {
		var u UserRecord
		var role string
		if err := rows.Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &role, &u.CreatedAt); err != nil {
			return nil, fmt.Errorf("扫描用户失败: %w", err)
		}
		u.Role = identity.Role(role)
		count++
		if count == 1 {
			found = &u
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if count != 1 {
		return nil, nil
	}
	return found, nil
}

// UpdatePasswordHash 只改密码摘要，供「修改自己的密码」使用。
func (r *Repository) UpdatePasswordHash(ctx context.Context, id, hash string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, id)
	if err != nil {
		return fmt.Errorf("更新密码失败: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("用户不存在")
	}
	return nil
}

func (r *Repository) InsertRefreshToken(ctx context.Context, t RefreshTokenRecord) error {
	const q = `INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at, created_at) VALUES (?, ?, ?, ?, ?)`
	if _, err := r.db.ExecContext(ctx, q, t.ID, t.UserID, t.TokenHash, t.ExpiresAt, clock.Now()); err != nil {
		return fmt.Errorf("写入会话失败: %w", err)
	}
	return nil
}

func (r *Repository) FindRefreshTokenByHash(ctx context.Context, hash string) (*RefreshTokenRecord, error) {
	const q = `SELECT id, user_id, token_hash, expires_at, revoked_at, replaced_by, created_at FROM refresh_tokens WHERE token_hash = ?`
	var t RefreshTokenRecord
	err := r.db.QueryRowContext(ctx, q, hash).Scan(
		&t.ID, &t.UserID, &t.TokenHash, &t.ExpiresAt, &t.RevokedAt, &t.ReplacedBy, &t.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取会话失败: %w", err)
	}
	return &t, nil
}

// RevokeToken 作废单个会话，并记下它被哪个新会话替代（用于追踪轮换链）。
func (r *Repository) RevokeToken(ctx context.Context, id, replacedBy string) error {
	const q = `UPDATE refresh_tokens SET revoked_at = ?, replaced_by = ? WHERE id = ? AND revoked_at IS NULL`
	var replaced any
	if replacedBy != "" {
		replaced = replacedBy
	}
	if _, err := r.db.ExecContext(ctx, q, clock.Now(), replaced, id); err != nil {
		return fmt.Errorf("作废会话失败: %w", err)
	}
	return nil
}

// RevokeAllForUser 在检测到令牌重放时清空该用户全部会话，强制重新登录。
func (r *Repository) RevokeAllForUser(ctx context.Context, userID string) error {
	const q = `UPDATE refresh_tokens SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`
	if _, err := r.db.ExecContext(ctx, q, clock.Now(), userID); err != nil {
		return fmt.Errorf("撤销用户会话失败: %w", err)
	}
	return nil
}

// PurgeExpired 清理过期会话，避免 refresh_tokens 无限增长。
// 只删「已过期」的：未过期但已作废的行要留着，重放检测依赖它们。
func (r *Repository) PurgeExpired(ctx context.Context) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM refresh_tokens WHERE expires_at < ?`, clock.Now())
	if err != nil {
		return 0, fmt.Errorf("清理过期会话失败: %w", err)
	}
	return res.RowsAffected()
}

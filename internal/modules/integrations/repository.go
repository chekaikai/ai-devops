// Package integrations 对接平台外部的研发基础设施：Jenkins（持续集成）与 GitLab（代码仓库）。
//
// 为什么要单独一个模块，而不是塞进 releases：
//   - 「怎么连 Jenkins」和「发布状态怎么流转」是两个独立的变更轴；
//   - 集成信息要在界面上单独维护、单独测试连通性，生命周期比发布单长得多；
//   - 将来接 Gitea、GitHub Actions 只需要在这个模块里加一个 kind。
package integrations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

// Kind 是集成类型。用常量而不是裸字符串，避免各处拼写不一致。
const (
	KindJenkins = "jenkins"
	KindGitLab  = "gitlab"
	KindGitee   = "gitee"
)

// Row 是 integrations 表的一行。Secret 在库里是密文，由 service 层负责解密，
// repository 只做存取，不碰加解密——这样换加密方案时只需要改一个地方。
type Row struct {
	ID            string
	Kind          string
	Name          string
	BaseURL       string
	Username      string
	Secret        string
	VerifySSL     bool
	Enabled       bool
	LastStatus    string
	LastCheckedAt *string
	LastError     string
	CreatedAt     string
	UpdatedAt     string
}

type Repository struct {
	db *store.DB
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

const columns = `id, kind, name, base_url, username, secret, verify_ssl, enabled,
	last_status, last_checked_at, last_error, created_at, updated_at`

func (r *Repository) List(ctx context.Context, kind string) ([]Row, error) {
	q := `SELECT ` + columns + ` FROM integrations`
	args := []any{}
	if kind != "" {
		q += ` WHERE kind = ?`
		args = append(args, kind)
	}
	q += ` ORDER BY kind, name`

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询集成列表失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]Row, 0, 8)
	for rows.Next() {
		row, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *Repository) FindByID(ctx context.Context, id string) (*Row, error) {
	q := `SELECT ` + columns + ` FROM integrations WHERE id = ?`
	row, err := scan(r.db.QueryRowContext(ctx, q, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// FindByName 用于按「名称」绑定：界面上用户选的是名字，不是 UUID。
func (r *Repository) FindByName(ctx context.Context, kind, name string) (*Row, error) {
	q := `SELECT ` + columns + ` FROM integrations WHERE kind = ? AND name = ?`
	row, err := scan(r.db.QueryRowContext(ctx, q, kind, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (r *Repository) Insert(ctx context.Context, row Row) error {
	now := clock.Now()
	if row.CreatedAt == "" {
		row.CreatedAt = now
	}
	row.UpdatedAt = now
	const q = `INSERT INTO integrations
		(id, kind, name, base_url, username, secret, verify_ssl, enabled,
		 last_status, last_checked_at, last_error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := r.db.ExecContext(ctx, q,
		row.ID, row.Kind, row.Name, row.BaseURL, row.Username, row.Secret,
		boolToInt(row.VerifySSL), boolToInt(row.Enabled),
		defaultString(row.LastStatus, "unknown"), row.LastCheckedAt, row.LastError,
		row.CreatedAt, row.UpdatedAt)
	if err != nil {
		return fmt.Errorf("新增集成失败: %w", err)
	}
	return nil
}

func (r *Repository) Update(ctx context.Context, row Row) error {
	const q = `UPDATE integrations SET
		name = ?, base_url = ?, username = ?, secret = ?, verify_ssl = ?, enabled = ?, updated_at = ?
		WHERE id = ?`
	res, err := r.db.ExecContext(ctx, q,
		row.Name, row.BaseURL, row.Username, row.Secret,
		boolToInt(row.VerifySSL), boolToInt(row.Enabled), clock.Now(), row.ID)
	if err != nil {
		return fmt.Errorf("更新集成失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("集成不存在")
	}
	return nil
}

// MarkProbe 记录一次连通性测试结果，界面上可以直接看到「上次是否连得上」。
func (r *Repository) MarkProbe(ctx context.Context, id, status, lastErr string) error {
	const q = `UPDATE integrations SET last_status = ?, last_checked_at = ?, last_error = ? WHERE id = ?`
	if _, err := r.db.ExecContext(ctx, q, status, clock.Now(), lastErr, id); err != nil {
		return fmt.Errorf("记录集成状态失败: %w", err)
	}
	return nil
}

// SetUsernameIfEmpty 在探测成功后回填账号名（GitLab / Gitee 的用户名来自 token）。
// 只在为空时写入，避免覆盖用户手工填写的备注式账号。
func (r *Repository) SetUsernameIfEmpty(ctx context.Context, id, username string) error {
	if strings.TrimSpace(username) == "" {
		return nil
	}
	const q = `UPDATE integrations SET username = ?, updated_at = ? WHERE id = ? AND username = ''`
	if _, err := r.db.ExecContext(ctx, q, username, clock.Now(), id); err != nil {
		return fmt.Errorf("回填集成账号失败: %w", err)
	}
	return nil
}

func (r *Repository) Delete(ctx context.Context, id string) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM integrations WHERE id = ?`, id); err != nil {
		return fmt.Errorf("删除集成失败: %w", err)
	}
	return nil
}

// scan 同时适用于 *sql.Row 与 *sql.Rows。
func scan(s interface{ Scan(...any) error }) (Row, error) {
	var (
		row           Row
		verifySSL     int
		enabled       int
		lastCheckedAt sql.NullString
	)
	if err := s.Scan(&row.ID, &row.Kind, &row.Name, &row.BaseURL, &row.Username, &row.Secret,
		&verifySSL, &enabled, &row.LastStatus, &lastCheckedAt, &row.LastError,
		&row.CreatedAt, &row.UpdatedAt); err != nil {
		return Row{}, err
	}
	row.VerifySSL = verifySSL == 1
	row.Enabled = enabled == 1
	if lastCheckedAt.Valid {
		row.LastCheckedAt = &lastCheckedAt.String
	}
	return row, nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func defaultString(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

// Package registries 纳管镜像仓库：连接配置、凭据加密、镜像与 tag 浏览。
//
// 与 deploy.Registry（部署目标类型的注册表）是两件事，所以包名用复数区分。
// 这里只负责「制品从哪来」；「发到哪里」由 deploy 包决定。
package registries

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

// Row 是 image_registries 的一行。Password 存的是密文，只在服务层解密后进入内存。
type Row struct {
	ID            string
	Name          string
	Kind          string
	URL           string
	Username      string
	Password      string
	Project       string
	InsecureTLS   bool
	IsDefault     bool
	Demo          bool
	Enabled       bool
	LastStatus    string
	LastCheckedAt *string
	LastError     string
	CreatedAt     string
	UpdatedAt     string
}

type Repository struct{ db *store.DB }

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

const columns = `id, name, kind, url, username, password, project, insecure_tls,
	is_default, demo, enabled, last_status, last_checked_at, last_error, created_at, updated_at`

func (r *Repository) List(ctx context.Context) ([]Row, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+columns+` FROM image_registries
		ORDER BY demo ASC, is_default DESC, name ASC`)
	if err != nil {
		return nil, fmt.Errorf("查询镜像仓库失败: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]Row, 0, 4)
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
	row, err := scan(r.db.QueryRowContext(ctx, `SELECT `+columns+` FROM image_registries WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// FindDefault 返回发布表单默认使用的仓库。
//
// is_default 是用户显式设定的，必须最先尊重；只有没人被设为默认时，
// 才让真实仓库优先于演示仓库（顺序不能反，否则手动切回演示仓库不生效）。
func (r *Repository) FindDefault(ctx context.Context) (*Row, error) {
	row, err := scan(r.db.QueryRowContext(ctx,
		`SELECT `+columns+` FROM image_registries WHERE enabled = 1
		 ORDER BY is_default DESC, demo ASC, created_at ASC LIMIT 1`))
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
	_, err := r.db.ExecContext(ctx, `INSERT INTO image_registries
		(id, name, kind, url, username, password, project, insecure_tls, is_default, demo,
		 enabled, last_status, last_checked_at, last_error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'unknown', NULL, '', ?, ?)`,
		row.ID, row.Name, row.Kind, row.URL, row.Username, row.Password, row.Project,
		boolInt(row.InsecureTLS), boolInt(row.IsDefault), boolInt(row.Demo),
		boolInt(row.Enabled), now, now)
	return err
}

func (r *Repository) Update(ctx context.Context, row Row) error {
	const q = `UPDATE image_registries SET name=?, kind=?, url=?, username=?, password=?, project=?,
		insecure_tls=?, is_default=?, enabled=?, updated_at=? WHERE id=?`
	res, err := r.db.ExecContext(ctx, q, row.Name, row.Kind, row.URL, row.Username,
		row.Password, row.Project, boolInt(row.InsecureTLS), boolInt(row.IsDefault),
		boolInt(row.Enabled), clock.Now(), row.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// SetDefault 在同一个事务里清零再置位，避免出现「两个默认仓库」或「一个都没有」的中间态。
func (r *Repository) SetDefault(ctx context.Context, id string) error {
	return r.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE image_registries SET is_default = 0`); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE image_registries SET is_default = 1 WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

func (r *Repository) MarkProbe(ctx context.Context, id, status, lastErr string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE image_registries SET last_status=?, last_checked_at=?, last_error=? WHERE id=?`,
		status, clock.Now(), lastErr, id)
	return err
}

func (r *Repository) Delete(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM image_registries WHERE id = ?`, id)
	return err
}

func scan(s interface{ Scan(...any) error }) (Row, error) {
	var (
		row                                Row
		insecure, isDefault, demo, enabled int
		lastCheckedAt                      sql.NullString
	)
	err := s.Scan(&row.ID, &row.Name, &row.Kind, &row.URL, &row.Username, &row.Password,
		&row.Project, &insecure, &isDefault, &demo, &enabled,
		&row.LastStatus, &lastCheckedAt, &row.LastError, &row.CreatedAt, &row.UpdatedAt)
	if err != nil {
		return Row{}, err
	}
	row.InsecureTLS = insecure == 1
	row.IsDefault = isDefault == 1
	row.Demo = demo == 1
	row.Enabled = enabled == 1
	if lastCheckedAt.Valid {
		row.LastCheckedAt = &lastCheckedAt.String
	}
	return row, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

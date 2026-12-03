// Package k8s 提供多集群纳管：凭据加密落库，只读查询 + 受控的扩缩容/重启。
//
// 明确不引入 client-go：只需要几个 REST 读接口和两个 PATCH，
// client-go 会拖进整套 scheme 与 informer 依赖，对单二进制部署是纯负担。
package k8s

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

type ClusterRow struct {
	ID               string
	Name             string
	Description      string
	APIServer        string
	AuthType         string
	Token            string
	Kubeconfig       string
	CACert           string
	SkipTLSVerify    bool
	DefaultNamespace string
	Enabled          bool
	LastStatus       string
	LastCheckedAt    *string
	LastError        string
	CreatedAt        string
	UpdatedAt        string
}

type Repository struct{ db *store.DB }

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

const columns = `id, name, description, api_server, auth_type, token, kubeconfig, ca_cert, skip_tls_verify,
	default_namespace, enabled, last_status, last_checked_at, last_error, created_at, updated_at`

func (r *Repository) List(ctx context.Context) ([]ClusterRow, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+columns+` FROM k8s_clusters ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("查询集群失败: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]ClusterRow, 0, 4)
	for rows.Next() {
		row, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *Repository) FindByID(ctx context.Context, id string) (*ClusterRow, error) {
	row, err := scan(r.db.QueryRowContext(ctx, `SELECT `+columns+` FROM k8s_clusters WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (r *Repository) Insert(ctx context.Context, row ClusterRow) error {
	now := clock.Now()
	const q = `INSERT INTO k8s_clusters
		(id, name, description, api_server, auth_type, token, kubeconfig, ca_cert, skip_tls_verify,
		 default_namespace, enabled, last_status, last_checked_at, last_error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'unknown', NULL, '', ?, ?)`
	_, err := r.db.ExecContext(ctx, q, row.ID, row.Name, row.Description, row.APIServer, row.AuthType,
		row.Token, row.Kubeconfig, row.CACert, boolInt(row.SkipTLSVerify),
		row.DefaultNamespace, boolInt(row.Enabled), now, now)
	return err
}

func (r *Repository) Update(ctx context.Context, row ClusterRow) error {
	const q = `UPDATE k8s_clusters SET name=?, description=?, api_server=?, auth_type=?, token=?, kubeconfig=?,
		ca_cert=?, skip_tls_verify=?, default_namespace=?, enabled=?, updated_at=? WHERE id=?`
	res, err := r.db.ExecContext(ctx, q, row.Name, row.Description, row.APIServer, row.AuthType, row.Token,
		row.Kubeconfig, row.CACert, boolInt(row.SkipTLSVerify), row.DefaultNamespace,
		boolInt(row.Enabled), clock.Now(), row.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) MarkProbe(ctx context.Context, id, status, lastErr string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE k8s_clusters SET last_status=?, last_checked_at=?, last_error=? WHERE id=?`,
		status, clock.Now(), lastErr, id)
	return err
}

func (r *Repository) Delete(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM k8s_clusters WHERE id = ?`, id)
	return err
}

func scan(s interface{ Scan(...any) error }) (ClusterRow, error) {
	var (
		row           ClusterRow
		skipTLS       int
		enabled       int
		lastCheckedAt sql.NullString
	)
	err := s.Scan(&row.ID, &row.Name, &row.Description, &row.APIServer, &row.AuthType, &row.Token,
		&row.Kubeconfig, &row.CACert, &skipTLS, &row.DefaultNamespace, &enabled,
		&row.LastStatus, &lastCheckedAt, &row.LastError, &row.CreatedAt, &row.UpdatedAt)
	if err != nil {
		return ClusterRow{}, err
	}
	row.SkipTLSVerify, row.Enabled = skipTLS == 1, enabled == 1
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

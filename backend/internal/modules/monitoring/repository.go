// Package monitoring 提供「自定义 Prometheus 数据源 + 可编排监控面板 + 大屏聚合」。
//
// 与 nodes 指标采集（SSH 读 /proc）是两条独立的路：
//   - SSH 直连解决「没装 exporter 的机器也有基础水位」；
//   - Prometheus 数据源解决「用户自己已有监控体系，填个地址就能上大屏」。
package monitoring

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

type DatasourceRow struct {
	ID            string
	Name          string
	Kind          string
	BaseURL       string
	AuthType      string
	Username      string
	Secret        string
	IsDefault     bool
	Enabled       bool
	LastStatus    string
	LastCheckedAt *string
	LastError     string
	CreatedAt     string
	UpdatedAt     string
}

type PanelRow struct {
	ID           string
	DatasourceID string
	Title        string
	Query        string
	Unit         string
	Kind         string
	Span         int
	Sort         int
	Warn         float64
	Crit         float64
	CreatedAt    string
	UpdatedAt    string
}

type Repository struct{ db *store.DB }

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

const dsColumns = `id, name, kind, base_url, auth_type, username, secret, is_default, enabled,
	last_status, last_checked_at, last_error, created_at, updated_at`

func (r *Repository) ListDatasources(ctx context.Context) ([]DatasourceRow, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+dsColumns+` FROM prom_datasources ORDER BY is_default DESC, name`)
	if err != nil {
		return nil, fmt.Errorf("查询数据源失败: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]DatasourceRow, 0, 4)
	for rows.Next() {
		row, err := scanDatasource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *Repository) FindDatasource(ctx context.Context, id string) (*DatasourceRow, error) {
	row, err := scanDatasource(r.db.QueryRowContext(ctx, `SELECT `+dsColumns+` FROM prom_datasources WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (r *Repository) FindDefaultDatasource(ctx context.Context) (*DatasourceRow, error) {
	row, err := scanDatasource(r.db.QueryRowContext(ctx,
		`SELECT `+dsColumns+` FROM prom_datasources WHERE enabled = 1 ORDER BY is_default DESC, created_at LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (r *Repository) InsertDatasource(ctx context.Context, row DatasourceRow) error {
	now := clock.Now()
	const q = `INSERT INTO prom_datasources
		(id, name, kind, base_url, auth_type, username, secret, is_default, enabled,
		 last_status, last_checked_at, last_error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'unknown', NULL, '', ?, ?)`
	_, err := r.db.ExecContext(ctx, q, row.ID, row.Name, row.Kind, row.BaseURL, row.AuthType, row.Username,
		row.Secret, boolInt(row.IsDefault), boolInt(row.Enabled), now, now)
	return err
}

func (r *Repository) UpdateDatasource(ctx context.Context, row DatasourceRow) error {
	const q = `UPDATE prom_datasources SET name=?, kind=?, base_url=?, auth_type=?, username=?, secret=?,
		is_default=?, enabled=?, updated_at=? WHERE id=?`
	res, err := r.db.ExecContext(ctx, q, row.Name, row.Kind, row.BaseURL, row.AuthType, row.Username, row.Secret,
		boolInt(row.IsDefault), boolInt(row.Enabled), clock.Now(), row.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// SetDefault 保证最多一个默认数据源：先全部清零再置位，放在事务里。
func (r *Repository) SetDefault(ctx context.Context, id string) error {
	return r.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE prom_datasources SET is_default = 0`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE prom_datasources SET is_default = 1 WHERE id = ?`, id)
		return err
	})
}

func (r *Repository) MarkProbe(ctx context.Context, id, status, lastErr string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE prom_datasources SET last_status=?, last_checked_at=?, last_error=? WHERE id=?`,
		status, clock.Now(), lastErr, id)
	return err
}

func (r *Repository) DeleteDatasource(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM prom_datasources WHERE id = ?`, id)
	return err
}

func scanDatasource(s interface{ Scan(...any) error }) (DatasourceRow, error) {
	var (
		row           DatasourceRow
		isDefault     int
		enabled       int
		lastCheckedAt sql.NullString
	)
	err := s.Scan(&row.ID, &row.Name, &row.Kind, &row.BaseURL, &row.AuthType, &row.Username, &row.Secret,
		&isDefault, &enabled, &row.LastStatus, &lastCheckedAt, &row.LastError, &row.CreatedAt, &row.UpdatedAt)
	if err != nil {
		return DatasourceRow{}, err
	}
	row.IsDefault, row.Enabled = isDefault == 1, enabled == 1
	if lastCheckedAt.Valid {
		row.LastCheckedAt = &lastCheckedAt.String
	}
	return row, nil
}

// ── 面板 ────────────────────────────────────────────────────

const panelColumns = `id, datasource_id, title, query, unit, kind, span, sort, warn, crit, created_at, updated_at`

func (r *Repository) ListPanels(ctx context.Context) ([]PanelRow, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+panelColumns+` FROM monitor_panels ORDER BY sort, created_at`)
	if err != nil {
		return nil, fmt.Errorf("查询监控面板失败: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]PanelRow, 0, 16)
	for rows.Next() {
		row, err := scanPanel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *Repository) FindPanel(ctx context.Context, id string) (*PanelRow, error) {
	row, err := scanPanel(r.db.QueryRowContext(ctx, `SELECT `+panelColumns+` FROM monitor_panels WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (r *Repository) InsertPanel(ctx context.Context, row PanelRow) error {
	now := clock.Now()
	const q = `INSERT INTO monitor_panels
		(id, datasource_id, title, query, unit, kind, span, sort, warn, crit, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := r.db.ExecContext(ctx, q, row.ID, row.DatasourceID, row.Title, row.Query, row.Unit,
		row.Kind, row.Span, row.Sort, row.Warn, row.Crit, now, now)
	return err
}

func (r *Repository) UpdatePanel(ctx context.Context, row PanelRow) error {
	const q = `UPDATE monitor_panels SET title=?, query=?, unit=?, kind=?, span=?, sort=?,
		warn=?, crit=?, updated_at=? WHERE id=?`
	res, err := r.db.ExecContext(ctx, q, row.Title, row.Query, row.Unit, row.Kind, row.Span,
		row.Sort, row.Warn, row.Crit, clock.Now(), row.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) DeletePanel(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM monitor_panels WHERE id = ?`, id)
	return err
}

func scanPanel(s interface{ Scan(...any) error }) (PanelRow, error) {
	var p PanelRow
	err := s.Scan(&p.ID, &p.DatasourceID, &p.Title, &p.Query, &p.Unit, &p.Kind,
		&p.Span, &p.Sort, &p.Warn, &p.Crit, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

// PlatformKPI 是大屏顶部那排数字，直接查业务库，不依赖 Prometheus。
type PlatformKPI struct {
	Hosts             int `json:"hosts"`
	OnlineHosts       int `json:"onlineHosts"`
	OfflineHosts      int `json:"offlineHosts"`
	DegradedHosts     int `json:"degradedHosts"`
	Services          int `json:"services"`
	Clusters          int `json:"clusters"`
	HealthyCluster    int `json:"healthyClusters"`
	Datasources       int `json:"datasources"`
	HealthyDatasource int `json:"healthyDatasources"`
	RunningRelease    int `json:"runningRelease"`
	PendingApprove    int `json:"pendingApprove"`
	FailedRelease     int `json:"failedRelease"`
	SuccessRelease    int `json:"successRelease"`
	OpenFindings      int `json:"openFindings"`
}

func (r *Repository) KPI(ctx context.Context) (PlatformKPI, error) {
	var out PlatformKPI
	const q = `SELECT
		(SELECT COUNT(*) FROM hosts),
		(SELECT COUNT(*) FROM hosts WHERE status = 'online' AND (last_probe_status IS NULL OR last_probe_status = '' OR last_probe_status = 'ok')),
		(SELECT COUNT(*) FROM hosts WHERE status = 'offline' OR last_probe_status = 'failed'),
		(SELECT COUNT(*) FROM hosts WHERE status = 'degraded'),
		(SELECT COUNT(*) FROM services),
		(SELECT COUNT(*) FROM k8s_clusters WHERE enabled = 1),
		(SELECT COUNT(*) FROM k8s_clusters WHERE enabled = 1 AND last_status = 'ok'),
		(SELECT COUNT(*) FROM prom_datasources WHERE enabled = 1),
		(SELECT COUNT(*) FROM prom_datasources WHERE enabled = 1 AND last_status = 'ok'),
		(SELECT COUNT(*) FROM releases WHERE status = 'deploying'),
		(SELECT COUNT(*) FROM releases WHERE status = 'pending_approval'),
		(SELECT COUNT(*) FROM releases WHERE status = 'failed'),
		(SELECT COUNT(*) FROM releases WHERE status = 'success'),
		(SELECT COUNT(*) FROM aiops_findings WHERE status = 'open')`
	if err := r.db.QueryRowContext(ctx, q).Scan(&out.Hosts, &out.OnlineHosts, &out.OfflineHosts,
		&out.DegradedHosts, &out.Services, &out.Clusters, &out.HealthyCluster,
		&out.Datasources, &out.HealthyDatasource, &out.RunningRelease, &out.PendingApprove,
		&out.FailedRelease, &out.SuccessRelease, &out.OpenFindings); err != nil {
		return PlatformKPI{}, err
	}
	return out, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

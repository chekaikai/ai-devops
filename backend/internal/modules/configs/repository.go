// Package configs 管理「按环境分布的配置项」：编辑、版本递增、下发到主机组。
//
// 与发布的区别：发布是「一个服务的一次上线」，配置下发是「改一份配置并推到目标组」，
// 两者生命周期和审批要求都不同，所以不复用发布流水线。
package configs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/store"
)

// Row 是配置项（含服务信息）。
type Row struct {
	ID          string
	ServiceID   string
	ServiceName string
	ServiceKey  string
	Env         string
	Name        string
	Format      string
	Content     string
	Version     int
	UpdatedBy   string
	UpdatedAt   string
	CreatedAt   string
}

// DeploymentRow 是一次下发记录。
type DeploymentRow struct {
	ID           string
	ConfigID     string
	ServiceID    string
	Env          string
	Status       string
	TargetGroup  string
	OperatorID   string
	OperatorName string
	AnsibleTask  string
	Output       string
	CreatedAt    string
	FinishedAt   string
}

// Filter 是配置列表查询条件。
type Filter struct {
	ServiceID string
	Env       string
	Keyword   string
}

type Repository struct {
	db *store.DB
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

const selectConfig = `SELECT c.id, c.service_id, s.name, s.service_key, c.env, c.name, c.format, c.content,
	c.version, c.updated_by, c.updated_at, c.created_at
	FROM configs c JOIN services s ON s.id = c.service_id`

// List 返回配置列表（不含正文，列表页不需要）。
func (r *Repository) List(ctx context.Context, f Filter) ([]Row, error) {
	var (
		where []string
		args  []any
	)
	if f.ServiceID != "" {
		where = append(where, "c.service_id = ?")
		args = append(args, f.ServiceID)
	}
	if f.Env != "" {
		where = append(where, "c.env = ?")
		args = append(args, f.Env)
	}
	if f.Keyword != "" {
		where = append(where, "(c.name LIKE ? OR s.name LIKE ?)")
		like := "%" + f.Keyword + "%"
		args = append(args, like, like)
	}

	q := selectConfig
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY c.updated_at DESC LIMIT 200"

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询配置列表失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]Row, 0, 32)
	for rows.Next() {
		var row Row
		if err := rows.Scan(&row.ID, &row.ServiceID, &row.ServiceName, &row.ServiceKey, &row.Env,
			&row.Name, &row.Format, &row.Content, &row.Version, &row.UpdatedBy,
			&row.UpdatedAt, &row.CreatedAt); err != nil {
			return nil, fmt.Errorf("扫描配置失败: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// FindByID 查询配置项，不存在时返回 (nil, nil)。
func (r *Repository) FindByID(ctx context.Context, id string) (*Row, error) {
	var row Row
	err := r.db.QueryRowContext(ctx, selectConfig+` WHERE c.id = ?`, id).Scan(
		&row.ID, &row.ServiceID, &row.ServiceName, &row.ServiceKey, &row.Env,
		&row.Name, &row.Format, &row.Content, &row.Version, &row.UpdatedBy,
		&row.UpdatedAt, &row.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询配置失败: %w", err)
	}
	return &row, nil
}

// FindUnique 检查同一服务/环境/名称是否已存在。
func (r *Repository) FindUnique(ctx context.Context, serviceID, env, name string) (*Row, error) {
	var id string
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM configs WHERE service_id = ? AND env = ? AND name = ?`, serviceID, env, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询配置失败: %w", err)
	}
	return &Row{ID: id}, nil
}

// Insert 新建配置项。
func (r *Repository) Insert(ctx context.Context, row Row) error {
	const q = `INSERT INTO configs (id, service_id, env, name, format, content, version, updated_by, updated_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`
	_, err := r.db.ExecContext(ctx, q, row.ID, row.ServiceID, row.Env, row.Name, row.Format,
		row.Content, row.UpdatedBy, row.UpdatedAt, row.CreatedAt)
	if err != nil {
		return fmt.Errorf("创建配置失败: %w", err)
	}
	return nil
}

// UpdateContent 更新正文并把版本号 +1。
func (r *Repository) UpdateContent(ctx context.Context, id, content, updatedBy, updatedAt string) error {
	const q = `UPDATE configs SET content = ?, version = version + 1, updated_by = ?, updated_at = ? WHERE id = ?`
	res, err := r.db.ExecContext(ctx, q, content, updatedBy, updatedAt, id)
	if err != nil {
		return fmt.Errorf("更新配置失败: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return fmt.Errorf("配置不存在")
	}
	return nil
}

// ── 下发记录 ────────────────────────────────────────────────

// InsertDeployment 创建下发记录。
func (r *Repository) InsertDeployment(ctx context.Context, row DeploymentRow) error {
	const q = `INSERT INTO config_deployments (id, config_id, service_id, env, status, target_group,
		operator_id, operator_name, ansible_task_id, output, created_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, '', ?, NULL)`
	_, err := r.db.ExecContext(ctx, q, row.ID, row.ConfigID, row.ServiceID, row.Env, row.Status,
		row.TargetGroup, row.OperatorID, row.OperatorName, row.CreatedAt)
	if err != nil {
		return fmt.Errorf("创建下发记录失败: %w", err)
	}
	return nil
}

// FindDeployment 查询下发记录，不存在时返回 (nil, nil)。
func (r *Repository) FindDeployment(ctx context.Context, id string) (*DeploymentRow, error) {
	const q = `SELECT id, config_id, service_id, env, status, target_group, operator_id, operator_name,
		COALESCE(ansible_task_id, ''), output, created_at, COALESCE(finished_at, '')
		FROM config_deployments WHERE id = ?`
	var row DeploymentRow
	err := r.db.QueryRowContext(ctx, q, id).Scan(&row.ID, &row.ConfigID, &row.ServiceID, &row.Env,
		&row.Status, &row.TargetGroup, &row.OperatorID, &row.OperatorName,
		&row.AnsibleTask, &row.Output, &row.CreatedAt, &row.FinishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询下发记录失败: %w", err)
	}
	return &row, nil
}

// DeploymentExists 只判断下发记录是否存在，不读取 output。
func (r *Repository) DeploymentExists(ctx context.Context, id string) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM config_deployments WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("查询下发记录失败: %w", err)
	}
	return true, nil
}

// DeploymentOutputFrom 返回下发状态与从第 offset 个字符开始的输出片段（offset 从 0 开始）。
// SSE 轮询用它只取新增日志，避免每 400ms 重读整份 output。
func (r *Repository) DeploymentOutputFrom(ctx context.Context, id string, offset int) (string, string, bool, error) {
	const q = `SELECT status, SUBSTRING(output, ?) FROM config_deployments WHERE id = ?`
	var status, chunk string
	err := r.db.QueryRowContext(ctx, q, offset+1, id).Scan(&status, &chunk)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("查询下发日志失败: %w", err)
	}
	return status, chunk, true, nil
}

// ListDeployments 返回某配置项最近的下发记录。
func (r *Repository) ListDeployments(ctx context.Context, configID string, limit int) ([]DeploymentRow, error) {
	if limit <= 0 {
		limit = 10
	}
	const q = `SELECT id, config_id, service_id, env, status, target_group, operator_id, operator_name,
		COALESCE(ansible_task_id, ''), output, created_at, COALESCE(finished_at, '')
		FROM config_deployments WHERE config_id = ? ORDER BY created_at DESC LIMIT ?`
	rows, err := r.db.QueryContext(ctx, q, configID, limit)
	if err != nil {
		return nil, fmt.Errorf("查询下发记录失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []DeploymentRow
	for rows.Next() {
		var row DeploymentRow
		if err := rows.Scan(&row.ID, &row.ConfigID, &row.ServiceID, &row.Env, &row.Status,
			&row.TargetGroup, &row.OperatorID, &row.OperatorName, &row.AnsibleTask,
			&row.Output, &row.CreatedAt, &row.FinishedAt); err != nil {
			return nil, fmt.Errorf("扫描下发记录失败: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// UpdateDeployment 更新下发结果。
func (r *Repository) UpdateDeployment(ctx context.Context, id, status, taskID, output, finishedAt string) error {
	const q = `UPDATE config_deployments SET status = ?, ansible_task_id = NULLIF(?, ''), output = ?,
		finished_at = NULLIF(?, '') WHERE id = ?`
	if _, err := r.db.ExecContext(ctx, q, status, taskID, output, finishedAt, id); err != nil {
		return fmt.Errorf("更新下发记录失败: %w", err)
	}
	return nil
}

// SetDeploymentStatus 只改状态（例如 queued → running）。
func (r *Repository) SetDeploymentStatus(ctx context.Context, id, status string) error {
	const q = `UPDATE config_deployments SET status = ? WHERE id = ?`
	if _, err := r.db.ExecContext(ctx, q, status, id); err != nil {
		return fmt.Errorf("更新下发状态失败: %w", err)
	}
	return nil
}

// LatestPerConfig 返回每个配置项最近一次下发，避免列表页 N+1 查询。
func (r *Repository) LatestPerConfig(ctx context.Context) (map[string]DeploymentRow, error) {
	const q = `SELECT d.id, d.config_id, d.service_id, d.env, d.status, d.target_group, d.operator_id,
			d.operator_name, COALESCE(d.ansible_task_id, ''), d.output, d.created_at, COALESCE(d.finished_at, '')
		FROM config_deployments d
		JOIN (SELECT config_id, MAX(created_at) AS latest FROM config_deployments GROUP BY config_id) m
			ON m.config_id = d.config_id AND m.latest = d.created_at`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("查询最近下发记录失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]DeploymentRow, 32)
	for rows.Next() {
		var row DeploymentRow
		if err := rows.Scan(&row.ID, &row.ConfigID, &row.ServiceID, &row.Env, &row.Status,
			&row.TargetGroup, &row.OperatorID, &row.OperatorName, &row.AnsibleTask,
			&row.Output, &row.CreatedAt, &row.FinishedAt); err != nil {
			return nil, fmt.Errorf("扫描最近下发记录失败: %w", err)
		}
		out[row.ConfigID] = row
	}
	return out, rows.Err()
}

// HasInFlight 判断某配置是否已有排队或执行中的下发。
func (r *Repository) HasInFlight(ctx context.Context, configID string) (bool, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM config_deployments WHERE config_id = ? AND status IN ('queued','running')`,
		configID).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("查询进行中的下发失败: %w", err)
	}
	return count > 0, nil
}

// ListRunningDeployments 供启动恢复使用。
func (r *Repository) ListRunningDeployments(ctx context.Context) ([]DeploymentRow, error) {
	const q = `SELECT id, config_id, service_id, env, status, target_group, operator_id, operator_name,
		COALESCE(ansible_task_id, ''), output, created_at, COALESCE(finished_at, '')
		FROM config_deployments WHERE status IN ('queued','running')`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("查询进行中的下发失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []DeploymentRow
	for rows.Next() {
		var row DeploymentRow
		if err := rows.Scan(&row.ID, &row.ConfigID, &row.ServiceID, &row.Env, &row.Status,
			&row.TargetGroup, &row.OperatorID, &row.OperatorName, &row.AnsibleTask,
			&row.Output, &row.CreatedAt, &row.FinishedAt); err != nil {
			return nil, fmt.Errorf("扫描下发记录失败: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

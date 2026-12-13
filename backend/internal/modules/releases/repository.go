// Package releases 是发布编排：状态机 + 流水线 + 进度推送。
//
// 这个包是整个平台的核心，也是最容易写乱的地方，因此边界划得很清楚：
//   - repository：只做 SQL，不含状态判断
//   - service：状态机与事务边界，不碰 HTTP、不碰 SQL 细节
//   - runner：纯执行器，只认「这一步该干什么」，不决定能不能执行
//   - handler：参数校验与响应装配
package releases

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/store"
)

// 发布单状态。
const (
	StatusPendingApproval = "pending_approval"
	StatusApproved        = "approved"
	StatusDeploying       = "deploying"
	StatusSuccess         = "success"
	StatusFailed          = "failed"
	StatusRejected        = "rejected"
	StatusCancelled       = "cancelled"
	// StatusRollingBack 是「指定版本回滚」的执行态：
	// 回滚单创建后即进入该状态，由执行器把目标版本重新部署上去。
	StatusRollingBack = "rolling_back"
)

// 流水线步骤状态。
const (
	StepPending = "pending"
	StepRunning = "running"
	StepSuccess = "success"
	StepFailed  = "failed"
	StepSkipped = "skipped"
)

// Row 是带服务信息的发布单。
type Row struct {
	ID              string
	ServiceID       string
	Env             string
	Version         string
	Branch          string
	CommitSHA       string
	Status          string
	RequestedBy     string
	RequestedByName string
	ApprovedBy      string
	ApprovedByName  string
	ApprovedAt      string
	RejectReason    string
	JenkinsBuildNo  int
	HasBuildNo      bool
	FailureReason   string
	StartedAt       string
	FinishedAt      string
	CreatedAt       string
	UpdatedAt       string
	ServiceName     string
	ServiceKey      string
	JenkinsJob      string
	TargetType      string
	Target          deploy.Target
	DryRun          bool
	SkipBuild       bool
	RegistryID      string
	RedeployFrom    string
	// Image 是本次发布实际使用的完整镜像地址（含 tag）。
	// 空串是历史数据，读取时按 target + version 现算。
	Image string
	// Pipeline 是用户编辑过的 Jenkinsfile 快照。
	// 空串表示「用平台默认生成」，非空则原样存档，下次发布继续沿用。
	Pipeline string
	// Language 是这条发布单选定的语言（java / node / python / go / other）。
	// 空串表示历史数据，按服务目录的 runtime 解释；非空则以发布单为准，
	// 这样同一次发布用哪套通用流水线模板是固定的、可复现的。
	Language string
	// ApprovalChain 是多级会签链的级名（JSON 数组，如 ["运营","运维","安全"]）。
	// 空串或 "[]" 表示单级审批，行为与旧版完全一致。
	ApprovalChain string
	// GrayWeights 是灰度放量序列（JSON 数组，如 [10,50,100]，百分比）。
	// 空串或 "[]" 表示一次性全量发布（不灰度）。
	GrayWeights string
	// RollbackFrom 是回滚来源发布单 id，空串表示本单不是回滚单。
	RollbackFrom string
	// RollbackToVersion 是回滚目标版本，仅在回滚单上非空。
	RollbackToVersion string
}

// StepRow 是流水线的一步。
type StepRow struct {
	ID         string
	ReleaseID  string
	Seq        int
	Name       string
	Status     string
	Detail     string
	StartedAt  string
	FinishedAt string
}

// Filter 是列表查询条件。
type Filter struct {
	Status    string
	Env       string
	ServiceID string
	Keyword   string
	Limit     int
}

// Stats 是发布统计。
type Stats struct {
	Total       int     `json:"total"`
	Success     int     `json:"success"`
	Failed      int     `json:"failed"`
	Running     int     `json:"running"`
	Pending     int     `json:"pending"`
	SuccessRate float64 `json:"successRate"`
}

// Patch 是发布单的可更新字段。用指针区分「不改」与「改成空」。
type Patch struct {
	Status         *string
	ApprovedBy     *string
	ApprovedByName *string
	ApprovedAt     *string
	RejectReason   *string
	JenkinsBuildNo *int
	FailureReason  *string
	StartedAt      *string
	FinishedAt     *string
	UpdatedAt      *string
	// GrayWeights 更新灰度序列（回滚单用）。
	GrayWeights *string
}

type Repository struct {
	db *store.DB
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

const selectRelease = `SELECT r.id, r.service_id, r.env, r.version, r.branch, r.commit_sha, r.status,
	r.requested_by, r.requested_by_name, r.approved_by, r.approved_by_name, r.approved_at,
	r.reject_reason, r.jenkins_build_no, r.failure_reason, r.started_at, r.finished_at,
	r.created_at, r.updated_at, r.target_type, r.target_json, r.dry_run,
	r.skip_build, r.registry_id, r.redeploy_from, r.image, r.pipeline, r.language,
	r.approval_chain, r.gray_weights, r.rollback_from, r.rollback_to_version,
	s.name, s.service_key, s.jenkins_job
	FROM releases r JOIN services s ON s.id = r.service_id`

func scanRow(scanner interface{ Scan(...any) error }) (Row, error) {
	var (
		row                                    Row
		approvedBy, approvedByName, approvedAt sql.NullString
		rejectReason, failureReason            sql.NullString
		startedAt, finishedAt                  sql.NullString
		buildNo                                sql.NullInt64
		targetJSON                             sql.NullString
		dryRun, skipBuild                      sql.NullInt64
		approvalChain, grayWeights             sql.NullString
		rollbackFrom, rollbackToVersion        sql.NullString
	)
	err := scanner.Scan(
		&row.ID, &row.ServiceID, &row.Env, &row.Version, &row.Branch, &row.CommitSHA, &row.Status,
		&row.RequestedBy, &row.RequestedByName, &approvedBy, &approvedByName, &approvedAt,
		&rejectReason, &buildNo, &failureReason, &startedAt, &finishedAt,
		&row.CreatedAt, &row.UpdatedAt, &row.TargetType, &targetJSON, &dryRun,
		&skipBuild, &row.RegistryID, &row.RedeployFrom, &row.Image, &row.Pipeline, &row.Language,
		&approvalChain, &grayWeights, &rollbackFrom, &rollbackToVersion,
		&row.ServiceName, &row.ServiceKey, &row.JenkinsJob,
	)
	if err != nil {
		return Row{}, err
	}
	row.ApprovedBy = approvedBy.String
	row.ApprovedByName = approvedByName.String
	row.ApprovedAt = approvedAt.String
	row.RejectReason = rejectReason.String
	row.FailureReason = failureReason.String
	row.StartedAt = startedAt.String
	row.FinishedAt = finishedAt.String
	if buildNo.Valid {
		row.JenkinsBuildNo = int(buildNo.Int64)
		row.HasBuildNo = true
	}
	row.ApprovalChain = approvalChain.String
	row.GrayWeights = grayWeights.String
	row.RollbackFrom = rollbackFrom.String
	row.RollbackToVersion = rollbackToVersion.String
	// 历史发布单没有目标列，统一按「虚拟机 / 预演」解释，保证老数据可读。
	row.DryRun = true
	parsed, parseErr := deploy.ParseTarget(targetJSON.String)
	if parseErr != nil {
		return Row{}, parseErr
	}
	row.Target = parsed
	row.TargetType = parsed.Type
	if dryRun.Valid {
		row.DryRun = dryRun.Int64 != 0
	}
	row.SkipBuild = skipBuild.Valid && skipBuild.Int64 != 0
	return row, nil
}

// FindByID 查询发布单，不存在时返回 (nil, nil)。
func (r *Repository) FindByID(ctx context.Context, id string) (*Row, error) {
	row, err := scanRow(r.db.QueryRowContext(ctx, selectRelease+` WHERE r.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询发布单失败: %w", err)
	}
	return &row, nil
}

// List 按条件查询发布单（不查步骤，避免 N+1）。
func (r *Repository) List(ctx context.Context, f Filter) ([]Row, error) {
	var (
		where []string
		args  []any
	)
	if f.Status != "" {
		where = append(where, "r.status = ?")
		args = append(args, f.Status)
	}
	if f.Env != "" {
		where = append(where, "r.env = ?")
		args = append(args, f.Env)
	}
	if f.ServiceID != "" {
		where = append(where, "r.service_id = ?")
		args = append(args, f.ServiceID)
	}
	if f.Keyword != "" {
		where = append(where, "(s.name LIKE ? OR s.service_key LIKE ? OR r.version LIKE ?)")
		like := "%" + f.Keyword + "%"
		args = append(args, like, like, like)
	}

	q := selectRelease
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q += " ORDER BY r.created_at DESC LIMIT ?"
	args = append(args, limit)

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询发布列表失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]Row, 0, limit)
	for rows.Next() {
		row, err := scanRow(rows)
		if err != nil {
			return nil, fmt.Errorf("扫描发布单失败: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// Insert 写入发布单。事务由 service 层控制（发布单 + 审批单 + 步骤必须原子）。
func (r *Repository) Insert(ctx context.Context, tx *sql.Tx, row Row) error {
	const q = `INSERT INTO releases (id, service_id, env, version, branch, commit_sha, status,
		requested_by, requested_by_name, approved_by, approved_by_name, approved_at,
		reject_reason, jenkins_build_no, failure_reason, started_at, finished_at, created_at, updated_at,
		target_type, target_json, dry_run, skip_build, registry_id, redeploy_from, image, pipeline,
		language, approval_chain, gray_weights, rollback_from, rollback_to_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := tx.ExecContext(ctx, q,
		row.ID, row.ServiceID, row.Env, row.Version, row.Branch, row.CommitSHA, row.Status,
		row.RequestedBy, row.RequestedByName, row.CreatedAt, row.UpdatedAt,
		row.TargetType, row.Target.JSON(), boolInt(row.DryRun),
		boolInt(row.SkipBuild), row.RegistryID, row.RedeployFrom, row.Image, row.Pipeline,
		row.Language, row.ApprovalChain, row.GrayWeights, row.RollbackFrom, row.RollbackToVersion)
	if err != nil {
		return fmt.Errorf("写入发布单失败: %w", err)
	}
	return nil
}

// Update 局部更新发布单。
func (r *Repository) Update(ctx context.Context, id string, p Patch) error {
	var (
		sets []string
		args []any
	)
	add := func(expr string, value any) {
		sets = append(sets, expr)
		args = append(args, value)
	}
	if p.Status != nil {
		add("status = ?", *p.Status)
	}
	if p.ApprovedBy != nil {
		add("approved_by = ?", *p.ApprovedBy)
	}
	if p.ApprovedByName != nil {
		add("approved_by_name = ?", *p.ApprovedByName)
	}
	if p.ApprovedAt != nil {
		add("approved_at = ?", *p.ApprovedAt)
	}
	if p.RejectReason != nil {
		add("reject_reason = ?", nullIfEmpty(*p.RejectReason))
	}
	if p.JenkinsBuildNo != nil {
		add("jenkins_build_no = ?", *p.JenkinsBuildNo)
	}
	if p.FailureReason != nil {
		add("failure_reason = ?", nullIfEmpty(*p.FailureReason))
	}
	if p.StartedAt != nil {
		add("started_at = ?", nullIfEmpty(*p.StartedAt))
	}
	if p.FinishedAt != nil {
		add("finished_at = ?", nullIfEmpty(*p.FinishedAt))
	}
	if p.GrayWeights != nil {
		add("gray_weights = ?", *p.GrayWeights)
	}
	add("updated_at = ?", clock.Now())

	if len(sets) == 0 {
		return nil
	}
	q := "UPDATE releases SET " + strings.Join(sets, ", ") + " WHERE id = ?"
	args = append(args, id)

	if _, err := r.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("更新发布单失败: %w", err)
	}
	return nil
}

// UpdateInTx 与 Update 相同，但复用外部事务。
func (r *Repository) UpdateInTx(ctx context.Context, tx *sql.Tx, id string, p Patch) error {
	var (
		sets []string
		args []any
	)
	add := func(expr string, value any) {
		sets = append(sets, expr)
		args = append(args, value)
	}
	if p.Status != nil {
		add("status = ?", *p.Status)
	}
	if p.ApprovedBy != nil {
		add("approved_by = ?", *p.ApprovedBy)
	}
	if p.ApprovedByName != nil {
		add("approved_by_name = ?", *p.ApprovedByName)
	}
	if p.ApprovedAt != nil {
		add("approved_at = ?", *p.ApprovedAt)
	}
	if p.RejectReason != nil {
		add("reject_reason = ?", nullIfEmpty(*p.RejectReason))
	}
	if p.FinishedAt != nil {
		add("finished_at = ?", nullIfEmpty(*p.FinishedAt))
	}
	add("updated_at = ?", clock.Now())

	q := "UPDATE releases SET " + strings.Join(sets, ", ") + " WHERE id = ?"
	args = append(args, id)
	if _, err := tx.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("更新发布单失败: %w", err)
	}
	return nil
}

// ListSteps 按顺序返回流水线步骤。
func (r *Repository) ListSteps(ctx context.Context, releaseID string) ([]StepRow, error) {
	const q = `SELECT id, release_id, seq, name, status, detail, started_at, finished_at
		FROM release_steps WHERE release_id = ? ORDER BY seq`
	rows, err := r.db.QueryContext(ctx, q, releaseID)
	if err != nil {
		return nil, fmt.Errorf("查询流水线步骤失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []StepRow
	for rows.Next() {
		var (
			step                  StepRow
			startedAt, finishedAt sql.NullString
		)
		if err := rows.Scan(&step.ID, &step.ReleaseID, &step.Seq, &step.Name, &step.Status,
			&step.Detail, &startedAt, &finishedAt); err != nil {
			return nil, fmt.Errorf("扫描流水线步骤失败: %w", err)
		}
		step.StartedAt = startedAt.String
		step.FinishedAt = finishedAt.String
		out = append(out, step)
	}
	return out, rows.Err()
}

// InsertSteps 批量写入步骤，必须与发布单在同一事务里。
func (r *Repository) InsertSteps(ctx context.Context, tx *sql.Tx, steps []StepRow) error {
	const q = `INSERT INTO release_steps (id, release_id, seq, name, status, detail, started_at, finished_at)
		VALUES (?, ?, ?, ?, 'pending', '', NULL, NULL)`
	stmt, err := tx.PrepareContext(ctx, q)
	if err != nil {
		return fmt.Errorf("准备步骤写入失败: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	for _, step := range steps {
		if _, err := stmt.ExecContext(ctx, step.ID, step.ReleaseID, step.Seq, step.Name); err != nil {
			return fmt.Errorf("写入流水线步骤失败: %w", err)
		}
	}
	return nil
}

// UpdateStep 更新单步状态与输出。
func (r *Repository) UpdateStep(ctx context.Context, id string, patch StepPatch) error {
	var (
		sets []string
		args []any
	)
	if patch.Status != nil {
		sets = append(sets, "status = ?")
		args = append(args, *patch.Status)
	}
	if patch.Detail != nil {
		sets = append(sets, "detail = ?")
		args = append(args, *patch.Detail)
	}
	if patch.StartedAt != nil {
		sets = append(sets, "started_at = ?")
		args = append(args, nullIfEmpty(*patch.StartedAt))
	}
	if patch.FinishedAt != nil {
		sets = append(sets, "finished_at = ?")
		args = append(args, nullIfEmpty(*patch.FinishedAt))
	}
	if len(sets) == 0 {
		return nil
	}
	q := "UPDATE release_steps SET " + strings.Join(sets, ", ") + " WHERE id = ?"
	args = append(args, id)
	if _, err := r.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("更新流水线步骤失败: %w", err)
	}
	return nil
}

// StepPatch 是步骤的可更新字段。
type StepPatch struct {
	Status     *string
	Detail     *string
	StartedAt  *string
	FinishedAt *string
}

// ResetSteps 把所有步骤恢复为初始状态，供重试使用。
func (r *Repository) ResetSteps(ctx context.Context, tx *sql.Tx, releaseID string) error {
	const q = `UPDATE release_steps SET status = 'pending', detail = '', started_at = NULL, finished_at = NULL
		WHERE release_id = ?`
	if _, err := tx.ExecContext(ctx, q, releaseID); err != nil {
		return fmt.Errorf("重置流水线步骤失败: %w", err)
	}
	return nil
}

// Stats 汇总发布数据。
func (r *Repository) Stats(ctx context.Context) (Stats, error) {
	// MySQL 的 SUM() 返回 DECIMAL，显式 CAST 成 SIGNED 才能稳定扫描进 int64。
	// 成功率只统计真实下发（dry_run = 0）的终态：预演单没有触碰目标环境，
	// 不能算作一次「发布成功」，否则成功率会被预演记录虚高。
	const q = `SELECT COUNT(*),
		CAST(SUM(CASE WHEN status = 'success' AND dry_run = 0 THEN 1 ELSE 0 END) AS SIGNED),
		CAST(SUM(CASE WHEN status = 'failed' AND dry_run = 0 THEN 1 ELSE 0 END) AS SIGNED),
		CAST(SUM(CASE WHEN status IN ('approved','deploying') THEN 1 ELSE 0 END) AS SIGNED),
		CAST(SUM(CASE WHEN status = 'pending_approval' THEN 1 ELSE 0 END) AS SIGNED)
		FROM releases`
	var (
		stats                             Stats
		success, failed, running, pending sql.NullInt64
	)
	if err := r.db.QueryRowContext(ctx, q).Scan(&stats.Total, &success, &failed, &running, &pending); err != nil {
		return Stats{}, fmt.Errorf("统计发布数据失败: %w", err)
	}
	stats.Success = int(success.Int64)
	stats.Failed = int(failed.Int64)
	stats.Running = int(running.Int64)
	stats.Pending = int(pending.Int64)
	if finished := stats.Success + stats.Failed; finished > 0 {
		stats.SuccessRate = float64(stats.Success) / float64(finished) * 100
	}
	return stats, nil
}

// LatestTerminal 找「可复用配置」的最近一条终态发布单：成功单优先，其次其它终态。
// 一键重新发布用它当模板，用户不必再填一遍集群 / 主机 / 命令。
func (r *Repository) LatestTerminal(ctx context.Context, serviceID, env string) (*Row, error) {
	q := selectRelease + ` WHERE r.service_id = ? AND r.env = ?
		AND r.status IN ('success','failed','cancelled','rejected')
		ORDER BY CASE WHEN r.status = 'success' THEN 0 ELSE 1 END, r.created_at DESC LIMIT 1`
	row, err := scanRow(r.db.QueryRowContext(ctx, q, serviceID, env))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询可复用发布单失败: %w", err)
	}
	return &row, nil
}

// HasActive 判断某服务在某环境是否已有进行中的发布单。
func (r *Repository) HasActive(ctx context.Context, serviceID, env string) (*Row, error) {
	q := selectRelease + ` WHERE r.service_id = ? AND r.env = ? AND r.status IN ('pending_approval','approved','deploying','rolling_back')
		ORDER BY r.created_at DESC LIMIT 1`
	row, err := scanRow(r.db.QueryRowContext(ctx, q, serviceID, env))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询进行中的发布单失败: %w", err)
	}
	return &row, nil
}

// Delete 删除一条终态发布单及其事件。
// release_steps / approvals 有 ON DELETE CASCADE 外键，release_events 没有，需要显式清理。
func (r *Repository) Delete(ctx context.Context, id string) error {
	return r.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM release_events WHERE release_id = ?`, id); err != nil {
			return fmt.Errorf("清理发布日志失败: %w", err)
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM releases WHERE id = ?`, id)
		if err != nil {
			return fmt.Errorf("删除发布单失败: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return apperr.NotFound("发布单")
		}
		return nil
	})
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

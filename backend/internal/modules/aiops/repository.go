// Package aiops 把平台里散落的信号收敛成可处置的「发现项」。
//
// 设计原则：规则引擎是默认且永远可用的能力，LLM 只是可选的解释增强。
// 未配置 LLM 时界面明确显示「规则引擎」，绝不把关键词匹配包装成大模型推断。
package aiops

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

type Finding struct {
	ID          string  `json:"id"`
	Fingerprint string  `json:"fingerprint"`
	Title       string  `json:"title"`
	Severity    string  `json:"severity"`
	Category    string  `json:"category"`
	Target      string  `json:"target"`
	Metric      string  `json:"metric"`
	Value       float64 `json:"value"`
	Threshold   float64 `json:"threshold"`
	Evidence    string  `json:"evidence"`
	Analysis    string  `json:"analysis"`
	Suggestion  string  `json:"suggestion"`
	Status      string  `json:"status"`
	DetectedAt  string  `json:"detectedAt"`
	UpdatedAt   string  `json:"updatedAt"`
}

const (
	StatusOpen     = "open"
	StatusAcked    = "acknowledged"
	StatusResolved = "resolved"
)

type Filter struct {
	Status   string
	Severity string
	Category string
	Limit    int
	Offset   int
}

type Repository struct{ db *store.DB }

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

const columns = `id, fingerprint, title, severity, category, target, metric, value, threshold,
	evidence, analysis, suggestion, status, detected_at, updated_at`

func (r *Repository) List(ctx context.Context, f Filter) ([]Finding, int, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.Status != "" {
		if f.Status == "unresolved" {
			// 默认视图：只展示还需要处置的（待处置 + 已确认），已解决的自动隐藏。
			where = append(where, "status != ?")
			args = append(args, StatusResolved)
		} else {
			where = append(where, "status = ?")
			args = append(args, f.Status)
		}
	}
	if f.Severity != "" {
		where = append(where, "severity = ?")
		args = append(args, f.Severity)
	}
	if f.Category != "" {
		where = append(where, "category = ?")
		args = append(args, f.Category)
	}
	clause := ""
	for i, w := range where {
		if i > 0 {
			clause += " AND "
		}
		clause += w
	}

	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM aiops_findings WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit, offset := f.Limit, f.Offset
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+columns+` FROM aiops_findings WHERE `+clause+` ORDER BY
		 CASE severity WHEN 'critical' THEN 0 WHEN 'warning' THEN 1 ELSE 2 END,
		 detected_at DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []Finding{}
	for rows.Next() {
		item, err := scanFinding(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, item)
	}
	return out, total, rows.Err()
}

// FindByID 查询单条发现项，不存在时返回 (nil, nil)。
func (r *Repository) FindByID(ctx context.Context, id string) (*Finding, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+columns+` FROM aiops_findings WHERE id = ?`, id)
	item, err := scanFinding(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (r *Repository) OpenFingerprints(ctx context.Context) (map[string]Finding, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+columns+` FROM aiops_findings WHERE status != ?`, StatusResolved)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]Finding{}
	for rows.Next() {
		item, err := scanFinding(rows)
		if err != nil {
			return nil, err
		}
		out[item.Fingerprint] = item
	}
	return out, rows.Err()
}

func (r *Repository) Upsert(ctx context.Context, item Finding) error {
	// MySQL 8.0.19+ 的行别名语法：new.* 指代本次 INSERT 想写入的值，
	// 不带前缀的列名/表名限定指代已存在的行。
	const q = `INSERT INTO aiops_findings
		(id, fingerprint, title, severity, category, target, metric, value, threshold,
		 evidence, analysis, suggestion, status, detected_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) AS new
		ON DUPLICATE KEY UPDATE
			title=new.title, severity=new.severity, value=new.value,
			threshold=new.threshold, evidence=new.evidence,
			analysis=CASE WHEN aiops_findings.analysis LIKE 'LLM%' THEN aiops_findings.analysis ELSE new.analysis END,
			suggestion=CASE WHEN aiops_findings.analysis LIKE 'LLM%' THEN aiops_findings.suggestion ELSE new.suggestion END,
			status=CASE WHEN aiops_findings.status = 'resolved' THEN 'open' ELSE aiops_findings.status END,
			updated_at=new.updated_at`
	_, err := r.db.ExecContext(ctx, q, item.ID, item.Fingerprint, item.Title, item.Severity,
		item.Category, item.Target, item.Metric, item.Value, item.Threshold, item.Evidence,
		item.Analysis, item.Suggestion, StatusOpen, item.DetectedAt, item.UpdatedAt)
	return err
}

// ResolveMissing 把「本轮没再出现」的开放发现项自动收敛为已解决。
func (r *Repository) ResolveMissing(ctx context.Context, seen map[string]bool) (int64, error) {
	open, err := r.OpenFingerprints(ctx)
	if err != nil {
		return 0, err
	}
	var n int64
	for fp := range open {
		if seen[fp] {
			continue
		}
		res, err := r.db.ExecContext(ctx,
			`UPDATE aiops_findings SET status = ?, updated_at = ? WHERE fingerprint = ?`,
			StatusResolved, clock.Now(), fp)
		if err != nil {
			return n, err
		}
		if c, _ := res.RowsAffected(); c > 0 {
			n += c
		}
	}
	return n, nil
}

func (r *Repository) SetStatus(ctx context.Context, id, status string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE aiops_findings SET status = ?, updated_at = ? WHERE id = ?`, status, clock.Now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) SaveAnalysis(ctx context.Context, id, analysis, suggestion string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE aiops_findings SET analysis = ?, suggestion = ?, updated_at = ? WHERE id = ?`,
		analysis, suggestion, clock.Now(), id)
	return err
}

func (r *Repository) Stats(ctx context.Context) (map[string]int, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT status, severity, COUNT(*) FROM aiops_findings GROUP BY status, severity`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{"open": 0, "critical": 0, "warning": 0, "info": 0, "resolved": 0}
	for rows.Next() {
		var status, severity string
		var count int
		if err := rows.Scan(&status, &severity, &count); err != nil {
			return nil, err
		}
		out[status] += count
		if status != StatusResolved {
			out[severity] += count
		}
	}
	return out, rows.Err()
}

// RunRecord 是一轮巡检的留档：汇总指标 + 当轮发现项快照，供历史报告下载。
type RunRecord struct {
	ID         string    `json:"id"`
	RunAt      string    `json:"runAt"`
	Engine     string    `json:"engine"`
	Categories []string  `json:"categories"`
	Scanned    int       `json:"scanned"`
	NewCount   int       `json:"newCount"`
	Resolved   int64     `json:"resolved"`
	DurationMS int64     `json:"durationMs"`
	Warnings   []string  `json:"warnings"`
	LLMEnabled bool      `json:"llmEnabled"`
	LLMModel   string    `json:"llmModel"`
	Findings   []Finding `json:"findings,omitempty"`
}

const runColumns = `id, run_at, engine, categories, scanned, new_count, resolved_count,
	duration_ms, warnings, llm_enabled, llm_model`

// SaveRun 保存一轮巡检，并只保留最近 1000 轮，避免历史表无限增长。
func (r *Repository) SaveRun(ctx context.Context, run RunRecord) error {
	categories, err := json.Marshal(run.Categories)
	if err != nil {
		return err
	}
	warnings, err := json.Marshal(run.Warnings)
	if err != nil {
		return err
	}
	findings, err := json.Marshal(run.Findings)
	if err != nil {
		return err
	}
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO aiops_runs
			(id, run_at, engine, categories, scanned, new_count, resolved_count,
			 duration_ms, warnings, findings, llm_enabled, llm_model)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, run.RunAt, run.Engine, string(categories), run.Scanned, run.NewCount,
		run.Resolved, run.DurationMS, string(warnings), string(findings),
		run.LLMEnabled, run.LLMModel); err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`DELETE FROM aiops_runs WHERE id NOT IN (
			SELECT id FROM (SELECT id FROM aiops_runs ORDER BY run_at DESC LIMIT 1000) t)`)
	return err
}

// ListRuns 按时间倒序返回巡检历史（不含发现项明细）。
func (r *Repository) ListRuns(ctx context.Context, limit, offset int) ([]RunRecord, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM aiops_runs`).Scan(&total); err != nil {
		return nil, 0, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+runColumns+` FROM aiops_runs ORDER BY run_at DESC LIMIT ? OFFSET ?`,
		limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	out := []RunRecord{}
	for rows.Next() {
		var rec RunRecord
		var categories, warnings string
		if err := rows.Scan(&rec.ID, &rec.RunAt, &rec.Engine, &categories, &rec.Scanned,
			&rec.NewCount, &rec.Resolved, &rec.DurationMS, &warnings,
			&rec.LLMEnabled, &rec.LLMModel); err != nil {
			return nil, 0, err
		}
		_ = json.Unmarshal([]byte(categories), &rec.Categories)
		_ = json.Unmarshal([]byte(warnings), &rec.Warnings)
		out = append(out, rec)
	}
	return out, total, rows.Err()
}

// GetRun 查询单轮巡检（含发现项快照），不存在时返回 (nil, nil)。
func (r *Repository) GetRun(ctx context.Context, id string) (*RunRecord, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+runColumns+`, findings FROM aiops_runs WHERE id = ?`, id)
	var rec RunRecord
	var categories, warnings, findings string
	err := row.Scan(&rec.ID, &rec.RunAt, &rec.Engine, &categories, &rec.Scanned,
		&rec.NewCount, &rec.Resolved, &rec.DurationMS, &warnings,
		&rec.LLMEnabled, &rec.LLMModel, &findings)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(categories), &rec.Categories)
	_ = json.Unmarshal([]byte(warnings), &rec.Warnings)
	_ = json.Unmarshal([]byte(findings), &rec.Findings)
	return &rec, nil
}

// Signals 是规则引擎的输入，全部从业务库一次查出，避免 N+1。
type Signals struct {
	FailedReleases24h int
	TotalReleases24h  int
	StaleApprovals    int
	FailedDatasources []string
	FailedClusters    []string
	OfflineHosts      []string
	OpenCritical      int
}

func (r *Repository) Signals(ctx context.Context) (Signals, error) {
	var s Signals
	// 真正的「近 24 小时」：用 clock.Format 保持与库里毫秒 ISO 字符串同一格式，
	// 字符串比较才成立。取当天零点会把昨天下午的失败发布漏掉。
	cutoff := clock.Format(time.Now().Add(-24 * time.Hour))
	if err := r.db.QueryRowContext(ctx,
		`SELECT
			(SELECT COUNT(*) FROM releases WHERE status='failed' AND created_at >= ?),
			(SELECT COUNT(*) FROM releases WHERE created_at >= ?),
			(SELECT COUNT(*) FROM approvals WHERE status='pending' AND created_at < ?),
			(SELECT COUNT(*) FROM aiops_findings WHERE status='open' AND severity='critical')`,
		cutoff, cutoff, cutoff).Scan(&s.FailedReleases24h, &s.TotalReleases24h, &s.StaleApprovals, &s.OpenCritical); err != nil {
		return s, err
	}

	collect := func(query string) ([]string, error) {
		rows, err := r.db.QueryContext(ctx, query)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		out := []string{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return nil, err
			}
			out = append(out, name)
		}
		return out, rows.Err()
	}
	var err error
	if s.FailedDatasources, err = collect(`SELECT name FROM prom_datasources WHERE last_status='failed'`); err != nil {
		return s, err
	}
	if s.FailedClusters, err = collect(`SELECT name FROM k8s_clusters WHERE last_status='failed'`); err != nil {
		return s, err
	}
	if s.OfflineHosts, err = collect(`SELECT name FROM hosts WHERE status='offline'`); err != nil {
		return s, err
	}
	return s, nil
}

func scanFinding(s interface{ Scan(...any) error }) (Finding, error) {
	var f Finding
	err := s.Scan(&f.ID, &f.Fingerprint, &f.Title, &f.Severity, &f.Category, &f.Target,
		&f.Metric, &f.Value, &f.Threshold, &f.Evidence, &f.Analysis, &f.Suggestion,
		&f.Status, &f.DetectedAt, &f.UpdatedAt)
	if err != nil {
		return Finding{}, fmt.Errorf("扫描发现项失败: %w", err)
	}
	return f, nil
}

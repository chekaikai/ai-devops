package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/auth"
	"github.com/pcxx/ops-platform/internal/pipeline/engine"
	"github.com/pcxx/ops-platform/internal/pipeline/events"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"github.com/pcxx/ops-platform/internal/store"
)

// Repository 是流水线的 MySQL 持久化入口。
//
// 它同时实现 engine.Store：引擎通过 Update 回调拿到事务内的写能力，
// 状态变更与事件写入在同一事务提交，之后再由这里广播给本地 SSE 订阅者。
// 「先落库、后广播」的顺序不能颠倒，否则前端可能收到一条数据库里还不存在的事件。
type Repository struct {
	db     *store.DB
	pub    *events.Publisher
	cipher *cryptox.Cipher
}

// 编译期断言：仓储必须完整实现引擎需要的存储契约，
// 避免接口加方法后直到运行期才发现某个实现没跟上。
var _ engine.Store = (*Repository)(nil)

func NewRepository(db *store.DB, pub *events.Publisher, cipher *cryptox.Cipher) *Repository {
	return &Repository{db: db, pub: pub, cipher: cipher}
}

// Publisher 供 SSE 与事件查询接口使用。
func (r *Repository) Publisher() *events.Publisher { return r.pub }

// VersionInfo 是版本列表的摘要，不含完整配置（配置可能几十 KB）。
type VersionInfo struct {
	ID         string `json:"id"`
	Version    int    `json:"version"`
	Note       string `json:"note"`
	CreatedBy  string `json:"createdBy"`
	CreatedAt  string `json:"createdAt"`
	ConfigHash string `json:"configHash"`
}

// ── 流水线定义 ────────────────────────────────────────────────

// pipelineColumns 是扫描流水线头信息的固定列清单，列表与详情必须保持一致。
const pipelineColumns = `id, name, description, enabled, latest_version, created_at, updated_at,
	source_type, source_service_id, source_branch, source_path, source_commit, webhook_token`

func scanPipeline(scanner interface{ Scan(dest ...any) error }, p *model.Pipeline) error {
	return scanner.Scan(&p.ID, &p.Name, &p.Description, &p.Enabled, &p.LatestVersion, &p.CreatedAt, &p.UpdatedAt,
		&p.SourceType, &p.SourceServiceID, &p.SourceBranch, &p.SourcePath, &p.SourceCommit, &p.WebhookToken)
}

func (r *Repository) ListPipelines(ctx context.Context) ([]model.Pipeline, error) {
	q := `SELECT ` + pipelineColumns + ` FROM pipelines ORDER BY updated_at DESC`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("查询流水线失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]model.Pipeline, 0, 16)
	for rows.Next() {
		var p model.Pipeline
		if err := scanPipeline(rows, &p); err != nil {
			return nil, fmt.Errorf("扫描流水线失败: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *Repository) GetPipeline(ctx context.Context, id string) (*model.Pipeline, error) {
	q := `SELECT ` + pipelineColumns + ` FROM pipelines WHERE id = ?`
	var p model.Pipeline
	err := scanPipeline(r.db.QueryRowContext(ctx, q, id), &p)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("流水线")
	}
	if err != nil {
		return nil, fmt.Errorf("查询流水线失败: %w", err)
	}
	return &p, nil
}

// CreatePipeline 在同一个事务里写入头信息与第一个版本。
func (r *Repository) CreatePipeline(ctx context.Context, p *model.Pipeline, def model.Definition, note, actor, sourceYAML string) error {
	sourceType := p.SourceType
	if sourceType == "" {
		sourceType = model.SourceInline
	}
	return r.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO pipelines
			 (id, name, description, enabled, latest_version, created_at, updated_at,
			  source_type, source_service_id, source_branch, source_path, source_commit, webhook_token)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.ID, p.Name, p.Description, p.Enabled, p.LatestVersion, p.CreatedAt, p.UpdatedAt,
			sourceType, p.SourceServiceID, p.SourceBranch, p.SourcePath, p.SourceCommit, p.WebhookToken); err != nil {
			return wrapDuplicate(err, "流水线名称已存在")
		}
		return insertVersionTx(ctx, tx, p.ID, 1, def, note, actor, sourceYAML)
	})
}

// UpdateSource 更新流水线的仓库绑定信息（不影响已生成的版本）。
func (r *Repository) UpdateSource(ctx context.Context, id string, p *model.Pipeline) error {
	sourceType := p.SourceType
	if sourceType == "" {
		sourceType = model.SourceInline
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE pipelines SET source_type = ?, source_service_id = ?, source_branch = ?, source_path = ?,
		 source_commit = ?, webhook_token = ?, updated_at = ? WHERE id = ?`,
		sourceType, p.SourceServiceID, p.SourceBranch, p.SourcePath, p.SourceCommit, p.WebhookToken, clock.Now(), id)
	if err != nil {
		return fmt.Errorf("更新流水线仓库绑定失败: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return apperr.NotFound("流水线")
	}
	return nil
}

// SetSourceCommit 只更新最近一次同步到的提交，不改版本。
func (r *Repository) SetSourceCommit(ctx context.Context, id, commit string) error {
	if _, err := r.db.ExecContext(ctx, `UPDATE pipelines SET source_commit = ?, updated_at = ? WHERE id = ?`, commit, clock.Now(), id); err != nil {
		return fmt.Errorf("更新同步提交失败: %w", err)
	}
	return nil
}

// GitDeliveryExecution 按 (pipeline_id, commit_sha) 查询已产生的执行 ID；不存在时返回 sql.ErrNoRows。
func (r *Repository) GitDeliveryExecution(ctx context.Context, pipelineID, commit string) (string, error) {
	var id string
	err := r.db.QueryRowContext(ctx,
		`SELECT execution_id FROM pipeline_git_deliveries WHERE pipeline_id = ? AND commit_sha = ?`,
		pipelineID, commit).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", sql.ErrNoRows
	}
	if err != nil {
		return "", fmt.Errorf("查询 Git 投递记录失败: %w", err)
	}
	return id, nil
}

// AddVersion 追加一个新版本。流水线头信息（名称/描述/启用状态）可以一起更新，
// 但版本号只增不减：历史执行引用的版本永远可读。
func (r *Repository) AddVersion(ctx context.Context, pipelineID string, def model.Definition, note, actor string, name, description string, enabled *bool, sourceYAML string) (int, string, error) {
	var (
		version   int
		versionID string
	)
	err := r.db.Tx(ctx, func(tx *sql.Tx) error {
		var current int
		err := tx.QueryRowContext(ctx, `SELECT latest_version FROM pipelines WHERE id = ? FOR UPDATE`, pipelineID).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("流水线")
		}
		if err != nil {
			return fmt.Errorf("读取流水线版本失败: %w", err)
		}
		version = current + 1
		if err := insertVersionTx(ctx, tx, pipelineID, version, def, note, actor, sourceYAML); err != nil {
			return err
		}
		const upd = `UPDATE pipelines SET name = ?, description = ?, enabled = COALESCE(?, enabled), latest_version = ?, updated_at = ? WHERE id = ?`
		if _, err := tx.ExecContext(ctx, upd, name, description, enabled, version, clock.Now(), pipelineID); err != nil {
			return wrapDuplicate(err, "流水线名称已存在")
		}
		return tx.QueryRowContext(ctx, `SELECT id FROM pipeline_versions WHERE pipeline_id = ? AND version = ?`, pipelineID, version).Scan(&versionID)
	})
	return version, versionID, err
}

func insertVersionTx(ctx context.Context, tx *sql.Tx, pipelineID string, version int, def model.Definition, note, actor, sourceYAML string) error {
	def.Version = version
	raw, err := json.Marshal(def)
	if err != nil {
		return fmt.Errorf("序列化流水线配置失败: %w", err)
	}
	versionID := uuid.NewString()
	var yamlValue any
	if strings.TrimSpace(sourceYAML) != "" {
		yamlValue = sourceYAML
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO pipeline_versions (id, pipeline_id, version, config_json, config_hash, source_yaml, note, created_by, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		versionID, pipelineID, version, string(raw), configHash(raw), yamlValue, truncate(note, 512), actor, clock.Now()); err != nil {
		return fmt.Errorf("写入流水线版本失败: %w", err)
	}

	for stageIndex, stage := range def.Stages {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO pipeline_stages (id, version_id, stage_key, name, seq) VALUES (?, ?, ?, ?, ?)`,
			uuid.NewString(), versionID, stage.Key, stage.Name, stageIndex+1); err != nil {
			return fmt.Errorf("写入阶段失败: %w", err)
		}
		for stepIndex, step := range stage.Steps {
			needs, _ := json.Marshal(step.Needs)
			input, _ := json.Marshal(step.Input)
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO pipeline_steps
				 (id, version_id, stage_key, step_key, name, plugin, needs_json, input_json, condition_expr,
				  retries, timeout_sec, continue_on_error, approval, seq)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				uuid.NewString(), versionID, stage.Key, step.Key, step.Name, step.Plugin,
				string(needs), string(input), step.Condition, step.Retries, step.TimeoutSec,
				step.ContinueOnError, step.Approval, stepIndex+1); err != nil {
				return fmt.Errorf("写入步骤失败: %w", err)
			}
		}
	}
	return nil
}

// LatestDefinition 返回流水线最新版本的配置与版本 ID。
func (r *Repository) LatestDefinition(ctx context.Context, pipelineID string) (*model.Pipeline, *model.Definition, string, error) {
	p, err := r.GetPipeline(ctx, pipelineID)
	if err != nil {
		return nil, nil, "", err
	}
	if p.LatestVersion == 0 {
		return p, nil, "", apperr.Conflict("流水线还没有可用版本")
	}
	def, versionID, err := r.versionDefinition(ctx, pipelineID, p.LatestVersion)
	return p, def, versionID, err
}

// VersionDefinition 按版本号读取配置。
func (r *Repository) VersionDefinition(ctx context.Context, pipelineID string, version int) (*model.Definition, string, error) {
	return r.versionDefinition(ctx, pipelineID, version)
}

func (r *Repository) versionDefinition(ctx context.Context, pipelineID string, version int) (*model.Definition, string, error) {
	var (
		versionID string
		raw       string
	)
	err := r.db.QueryRowContext(ctx,
		`SELECT id, config_json FROM pipeline_versions WHERE pipeline_id = ? AND version = ?`,
		pipelineID, version).Scan(&versionID, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", apperr.NotFound("流水线版本")
	}
	if err != nil {
		return nil, "", fmt.Errorf("读取流水线版本失败: %w", err)
	}
	var def model.Definition
	if err := json.Unmarshal([]byte(raw), &def); err != nil {
		return nil, "", fmt.Errorf("解析流水线版本失败: %w", err)
	}
	return &def, versionID, nil
}

func (r *Repository) ListVersions(ctx context.Context, pipelineID string) ([]VersionInfo, error) {
	const q = `SELECT id, version, note, created_by, created_at, config_hash
		FROM pipeline_versions WHERE pipeline_id = ? ORDER BY version DESC`
	rows, err := r.db.QueryContext(ctx, q, pipelineID)
	if err != nil {
		return nil, fmt.Errorf("查询版本失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]VersionInfo, 0, 8)
	for rows.Next() {
		var v VersionInfo
		if err := rows.Scan(&v.ID, &v.Version, &v.Note, &v.CreatedBy, &v.CreatedAt, &v.ConfigHash); err != nil {
			return nil, fmt.Errorf("扫描版本失败: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// VersionYAML 返回某版本保存的原始 YAML（可能为空：早期版本或纯可视化创建）。
func (r *Repository) VersionYAML(ctx context.Context, pipelineID string, version int) (string, error) {
	var raw sql.NullString
	err := r.db.QueryRowContext(ctx,
		`SELECT source_yaml FROM pipeline_versions WHERE pipeline_id = ? AND version = ?`,
		pipelineID, version).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", apperr.NotFound("流水线版本")
	}
	if err != nil {
		return "", fmt.Errorf("读取流水线 YAML 失败: %w", err)
	}
	return raw.String, nil
}

// ActiveExecutions 统计未进入终态的执行，删除流水线前必须为 0。
func (r *Repository) ActiveExecutions(ctx context.Context, pipelineID string) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pipeline_executions WHERE pipeline_id = ? AND status IN ('pending','queued','running','waiting_approval')`,
		pipelineID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("统计进行中的执行失败: %w", err)
	}
	return count, nil
}

// DeletePipeline 删除定义、版本、变量以及历史执行。
//
// 执行历史里含事件与制品索引，一并删除是有意为之：
// 保留一份指向已删除流水线的孤儿记录，在列表页只会变成永久的「未知流水线」。
// 调用方必须先确认没有进行中的执行。
func (r *Repository) DeletePipeline(ctx context.Context, pipelineID string) error {
	return r.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM pipeline_events WHERE execution_id IN (SELECT id FROM pipeline_executions WHERE pipeline_id = ?)`, pipelineID); err != nil {
			return fmt.Errorf("删除执行事件失败: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM pipeline_git_deliveries WHERE pipeline_id = ?`, pipelineID); err != nil {
			return fmt.Errorf("删除 Git 投递记录失败: %w", err)
		}
		for _, table := range []string{"pipeline_artifacts", "pipeline_approvals", "step_executions", "stage_executions"} {
			if _, err := tx.ExecContext(ctx,
				fmt.Sprintf(`DELETE FROM %s WHERE execution_id IN (SELECT id FROM pipeline_executions WHERE pipeline_id = ?)`, table),
				pipelineID); err != nil {
				return fmt.Errorf("删除 %s 失败: %w", table, err)
			}
		}
		for _, stmt := range []string{
			`DELETE FROM pipeline_executions WHERE pipeline_id = ?`,
			`DELETE FROM pipeline_steps WHERE version_id IN (SELECT id FROM pipeline_versions WHERE pipeline_id = ?)`,
			`DELETE FROM pipeline_stages WHERE version_id IN (SELECT id FROM pipeline_versions WHERE pipeline_id = ?)`,
			`DELETE FROM pipeline_versions WHERE pipeline_id = ?`,
			`DELETE FROM pipeline_variables WHERE pipeline_id = ?`,
			`DELETE FROM pipeline_gitlab_hooks WHERE pipeline_id = ?`,
			`DELETE FROM pipelines WHERE id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, stmt, pipelineID); err != nil {
				return fmt.Errorf("删除流水线失败: %w", err)
			}
		}
		return nil
	})
}

// ── 变量 ────────────────────────────────────────────────────

// ListVariables 返回变量；密钥只返回「已设置」标记，绝不返回明文。
func (r *Repository) ListVariables(ctx context.Context, pipelineID string) ([]model.Variable, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT var_key, var_value, secret, updated_at FROM pipeline_variables WHERE pipeline_id = ? ORDER BY var_key`, pipelineID)
	if err != nil {
		return nil, fmt.Errorf("查询变量失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]model.Variable, 0, 8)
	for rows.Next() {
		var (
			v     model.Variable
			value string
		)
		if err := rows.Scan(&v.Key, &value, &v.Secret, &v.UpdatedAt); err != nil {
			return nil, fmt.Errorf("扫描变量失败: %w", err)
		}
		if v.Secret {
			v.HasValue = value != ""
		} else {
			v.Value = value
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// SaveVariables 全量覆盖变量集合。
//
// 全量覆盖而不是逐条 upsert：删除一个变量必须真的从运行时消失，
// 否则「删了却还在用」会变成安全问题。密钥值加密落库。
func (r *Repository) SaveVariables(ctx context.Context, pipelineID string, vars []model.Variable) error {
	return r.db.Tx(ctx, func(tx *sql.Tx) error {
		keep := make(map[string]bool, len(vars))
		for _, v := range vars {
			keep[v.Key] = true
			value := v.Value
			if v.Secret {
				if r.cipher == nil {
					return fmt.Errorf("密钥变量需要配置 CREDENTIAL_KEY")
				}
				// 接口只返回掩码，前端回传的密钥值通常是空串。
				// 空串语义为「保持原值」：否则每次保存其它变量都会把密钥清空。
				// 要删除密钥，请从列表里移除该变量或取消密钥标记。
				if value == "" {
					var existing string
					err := tx.QueryRowContext(ctx,
						`SELECT var_value FROM pipeline_variables WHERE pipeline_id = ? AND var_key = ?`,
						pipelineID, v.Key).Scan(&existing)
					switch {
					case err == nil:
						value = existing
					case errors.Is(err, sql.ErrNoRows):
						value = ""
					default:
						return fmt.Errorf("读取变量 %s 失败: %w", v.Key, err)
					}
				}
				var err error
				value, err = r.cipher.Encrypt(value)
				if err != nil {
					return fmt.Errorf("加密变量 %s 失败: %w", v.Key, err)
				}
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO pipeline_variables (id, pipeline_id, var_key, var_value, secret, updated_at)
				 VALUES (?, ?, ?, ?, ?, ?)
				 ON DUPLICATE KEY UPDATE var_value = VALUES(var_value), secret = VALUES(secret), updated_at = VALUES(updated_at)`,
				uuid.NewString(), pipelineID, v.Key, value, v.Secret, clock.Now()); err != nil {
				return fmt.Errorf("保存变量失败: %w", err)
			}
		}
		rows, err := tx.QueryContext(ctx, `SELECT var_key FROM pipeline_variables WHERE pipeline_id = ?`, pipelineID)
		if err != nil {
			return fmt.Errorf("读取待清理变量失败: %w", err)
		}
		var stale []string
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				_ = rows.Close()
				return err
			}
			if !keep[key] {
				stale = append(stale, key)
			}
		}
		_ = rows.Close()
		for _, key := range stale {
			if _, err := tx.ExecContext(ctx, `DELETE FROM pipeline_variables WHERE pipeline_id = ? AND var_key = ?`, pipelineID, key); err != nil {
				return fmt.Errorf("删除变量失败: %w", err)
			}
		}
		return nil
	})
}

// LoadVariables implements engine.Store：返回解密后的变量值与密钥标记。
func (r *Repository) LoadVariables(ctx context.Context, pipelineID string) (map[string]string, map[string]bool, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT var_key, var_value, secret FROM pipeline_variables WHERE pipeline_id = ?`, pipelineID)
	if err != nil {
		return nil, nil, fmt.Errorf("读取流水线变量失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	values := make(map[string]string, 8)
	secret := make(map[string]bool, 4)
	for rows.Next() {
		var (
			key   string
			value string
			isSec bool
		)
		if err := rows.Scan(&key, &value, &isSec); err != nil {
			return nil, nil, fmt.Errorf("扫描流水线变量失败: %w", err)
		}
		if isSec {
			if r.cipher != nil {
				plain, err := r.cipher.Decrypt(value)
				if err != nil {
					return nil, nil, fmt.Errorf("解密变量 %s 失败: %w", key, err)
				}
				value = plain
			}
			secret[key] = true
		}
		values[key] = value
	}
	return values, secret, rows.Err()
}

// ── 执行 ────────────────────────────────────────────────────

// CreateExecution 创建执行快照、逐步骤记录与任务队列项。
//
// 四件事必须同事务：执行头、阶段/步骤骨架、queued 事件、jobs 记录。
// 否则会出现「执行创建了但没有任务去跑」或者「任务跑了但没有执行记录」。
func (r *Repository) CreateExecution(ctx context.Context, ex *model.Execution, enqueue func(ctx context.Context, tx *sql.Tx) error) error {
	// Keep the authenticated requester outside the user-editable definition.
	snapshot, err := json.Marshal(struct {
		model.Definition
		RequesterID string `json:"requesterId,omitempty"`
	}{ex.Snapshot, ex.RequesterID})
	if err != nil {
		return fmt.Errorf("序列化配置快照失败: %w", err)
	}
	vars, err := json.Marshal(ex.Variables)
	if err != nil {
		return fmt.Errorf("序列化执行变量失败: %w", err)
	}

	var queued events.Event
	err = r.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO pipeline_executions
			 (id, pipeline_id, version_id, pipeline_name, version, status, trigger_type, actor,
			  variables_json, snapshot_json, cancel_requested, error, created_at, started_at, finished_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', ?, '', '')`,
			ex.ID, ex.PipelineID, ex.VersionID, ex.PipelineName, ex.Version, ex.Status, ex.Trigger, ex.Actor,
			string(vars), string(snapshot), ex.CreatedAt); err != nil {
			return fmt.Errorf("创建执行失败: %w", err)
		}
		for stageIndex, stage := range ex.Snapshot.Stages {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO stage_executions (id, execution_id, stage_key, name, seq, status, started_at, finished_at)
				 VALUES (?, ?, ?, ?, ?, 'pending', '', '')`,
				uuid.NewString(), ex.ID, stage.Key, stage.Name, stageIndex+1); err != nil {
				return fmt.Errorf("创建阶段执行记录失败: %w", err)
			}
			for _, step := range stage.Steps {
				if _, err := tx.ExecContext(ctx,
					`INSERT INTO step_executions
					 (id, execution_id, stage_key, step_key, name, plugin, status, attempts, continue_on_error,
					  started_at, finished_at, error, output_json)
					 VALUES (?, ?, ?, ?, ?, ?, 'pending', 0, ?, '', '', '', '')`,
					uuid.NewString(), ex.ID, stage.Key, step.Key, step.Name, step.Plugin, step.ContinueOnError); err != nil {
					return fmt.Errorf("创建步骤执行记录失败: %w", err)
				}
			}
		}
		queued = events.Event{
			Type:        events.TypeExecutionQueued,
			ExecutionID: ex.ID,
			Status:      string(ex.Status),
			Message:     "已创建执行",
			CreatedAt:   clock.Now(),
		}
		if _, err := events.Append(ctx, tx, &queued); err != nil {
			return fmt.Errorf("写入排队事件失败: %w", err)
		}
		if enqueue != nil {
			return enqueue(ctx, tx)
		}
		return nil
	})
	if err != nil {
		return err
	}
	r.pub.Notify(queued)
	return nil
}

func (r *Repository) LoadExecution(ctx context.Context, id string) (*model.Execution, error) {
	const q = `SELECT id, pipeline_id, pipeline_name, version_id, version, status, trigger_type, actor,
		variables_json, snapshot_json, cancel_requested, error, created_at, started_at, finished_at
		FROM pipeline_executions WHERE id = ?`
	var (
		ex          model.Execution
		varsRaw     string
		snapshotRaw string
	)
	err := r.db.QueryRowContext(ctx, q, id).Scan(
		&ex.ID, &ex.PipelineID, &ex.PipelineName, &ex.VersionID, &ex.Version, &ex.Status, &ex.Trigger, &ex.Actor,
		&varsRaw, &snapshotRaw, &ex.CancelRequested, &ex.Error, &ex.CreatedAt, &ex.StartedAt, &ex.FinishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apperr.NotFound("执行")
	}
	if err != nil {
		return nil, fmt.Errorf("读取执行失败: %w", err)
	}
	if varsRaw != "" {
		_ = json.Unmarshal([]byte(varsRaw), &ex.Variables)
	}
	if err := json.Unmarshal([]byte(snapshotRaw), &ex.Snapshot); err != nil {
		return nil, fmt.Errorf("解析配置快照失败: %w", err)
	}
	return &ex, nil
}

func (r *Repository) LoadStages(ctx context.Context, executionID string) ([]*model.StageExecution, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, execution_id, stage_key, name, seq, status, started_at, finished_at
		 FROM stage_executions WHERE execution_id = ? ORDER BY seq`, executionID)
	if err != nil {
		return nil, fmt.Errorf("读取阶段执行记录失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]*model.StageExecution, 0, 8)
	for rows.Next() {
		var st model.StageExecution
		if err := rows.Scan(&st.ID, &st.ExecutionID, &st.StageKey, &st.Name, &st.Seq, &st.Status, &st.StartedAt, &st.FinishedAt); err != nil {
			return nil, fmt.Errorf("扫描阶段执行记录失败: %w", err)
		}
		out = append(out, &st)
	}
	return out, rows.Err()
}

func (r *Repository) LoadSteps(ctx context.Context, executionID string) (map[string]*model.StepExecution, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, execution_id, stage_key, step_key, name, plugin, status, attempts, continue_on_error,
			started_at, finished_at, error, output_json
		 FROM step_executions WHERE execution_id = ?`, executionID)
	if err != nil {
		return nil, fmt.Errorf("读取步骤执行记录失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]*model.StepExecution, 16)
	for rows.Next() {
		var (
			st     model.StepExecution
			output string
		)
		if err := rows.Scan(&st.ID, &st.ExecutionID, &st.StageKey, &st.StepKey, &st.Name, &st.Plugin,
			&st.Status, &st.Attempts, &st.ContinueOnError, &st.StartedAt, &st.FinishedAt, &st.Error, &output); err != nil {
			return nil, fmt.Errorf("扫描步骤执行记录失败: %w", err)
		}
		if output != "" && output != "null" {
			_ = json.Unmarshal([]byte(output), &st.Output)
		}
		out[st.StepKey] = &st
	}
	return out, rows.Err()
}

func (r *Repository) LoadApproval(ctx context.Context, executionID, stepKey string) (*model.Approval, error) {
	const q = `SELECT id, execution_id, step_key, status, requested_at, decided_at, decided_by, comment
		FROM pipeline_approvals WHERE execution_id = ? AND step_key = ?`
	var a model.Approval
	err := r.db.QueryRowContext(ctx, q, executionID, stepKey).Scan(
		&a.ID, &a.ExecutionID, &a.StepKey, &a.Status, &a.RequestedAt, &a.DecidedAt, &a.DecidedBy, &a.Comment)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取审批记录失败: %w", err)
	}
	return &a, nil
}

func (r *Repository) ListExecutions(ctx context.Context, pipelineID string, limit int) ([]model.Execution, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	const q = `SELECT id, pipeline_id, pipeline_name, version_id, version, status, trigger_type, actor,
		cancel_requested, error, created_at, started_at, finished_at
		FROM pipeline_executions WHERE (? = '' OR pipeline_id = ?) ORDER BY created_at DESC LIMIT ?`
	rows, err := r.db.QueryContext(ctx, q, pipelineID, pipelineID, limit)
	if err != nil {
		return nil, fmt.Errorf("查询执行失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]model.Execution, 0, limit)
	for rows.Next() {
		var ex model.Execution
		if err := rows.Scan(&ex.ID, &ex.PipelineID, &ex.PipelineName, &ex.VersionID, &ex.Version, &ex.Status,
			&ex.Trigger, &ex.Actor, &ex.CancelRequested, &ex.Error, &ex.CreatedAt, &ex.StartedAt, &ex.FinishedAt); err != nil {
			return nil, fmt.Errorf("扫描执行失败: %w", err)
		}
		out = append(out, ex)
	}
	return out, rows.Err()
}

func (r *Repository) ListApprovals(ctx context.Context, executionID string) ([]model.Approval, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, execution_id, step_key, status, requested_at, decided_at, decided_by, comment
		 FROM pipeline_approvals WHERE execution_id = ? ORDER BY requested_at`, executionID)
	if err != nil {
		return nil, fmt.Errorf("查询审批失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]model.Approval, 0, 4)
	for rows.Next() {
		var a model.Approval
		if err := rows.Scan(&a.ID, &a.ExecutionID, &a.StepKey, &a.Status, &a.RequestedAt, &a.DecidedAt, &a.DecidedBy, &a.Comment); err != nil {
			return nil, fmt.Errorf("扫描审批失败: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ApprovalItem 是跨执行汇总的审批视图，用于「审批中心」统一展示。
type ApprovalItem struct {
	model.Approval
	PipelineID      string
	PipelineName    string
	ExecutionStatus string
	StepName        string
}

// ListApprovalItems 按状态汇总全部流水线审批。
func (r *Repository) ListApprovalItems(ctx context.Context, status string) ([]ApprovalItem, error) {
	const q = `SELECT a.id, a.execution_id, a.step_key, a.status, a.requested_at, a.decided_at, a.decided_by, a.comment,
		       e.pipeline_id, e.pipeline_name, e.status, COALESCE(s.name, a.step_key)
		FROM pipeline_approvals a
		JOIN pipeline_executions e ON e.id = a.execution_id
		LEFT JOIN step_executions s ON s.execution_id = a.execution_id AND s.step_key = a.step_key
		WHERE (? = '' OR a.status = ?)
		ORDER BY a.requested_at DESC LIMIT 200`
	rows, err := r.db.QueryContext(ctx, q, status, status)
	if err != nil {
		return nil, fmt.Errorf("查询流水线审批失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ApprovalItem, 0, 16)
	for rows.Next() {
		var a ApprovalItem
		if err := rows.Scan(&a.ID, &a.ExecutionID, &a.StepKey, &a.Status, &a.RequestedAt, &a.DecidedAt,
			&a.DecidedBy, &a.Comment, &a.PipelineID, &a.PipelineName, &a.ExecutionStatus, &a.StepName); err != nil {
			return nil, fmt.Errorf("扫描流水线审批失败: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CountPendingApprovals 返回全部待审批流水线步骤数量，用于侧边栏角标。
func (r *Repository) CountPendingApprovals(ctx context.Context) (int, error) {
	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pipeline_approvals WHERE status = 'pending'`).Scan(&n); err != nil {
		return 0, fmt.Errorf("统计待审批失败: %w", err)
	}
	return n, nil
}

func (r *Repository) ListArtifacts(ctx context.Context, executionID string) ([]model.Artifact, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, execution_id, step_key, name, kind, ref, digest, size, created_at
		 FROM pipeline_artifacts WHERE execution_id = ? ORDER BY created_at`, executionID)
	if err != nil {
		return nil, fmt.Errorf("查询制品失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]model.Artifact, 0, 4)
	for rows.Next() {
		var a model.Artifact
		if err := rows.Scan(&a.ID, &a.ExecutionID, &a.StepKey, &a.Name, &a.Kind, &a.Ref, &a.Digest, &a.Size, &a.CreatedAt); err != nil {
			return nil, fmt.Errorf("扫描制品失败: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CancelExecution 打取消标记。
// 真正把状态改成 canceled 由引擎完成：取消请求可能发生在两个步骤之间，
// 也可能发生在插件调用中，只有引擎知道当前停在哪。
func (r *Repository) CancelExecution(ctx context.Context, executionID string) error {
	var canceled events.Event
	err := r.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE pipeline_executions SET cancel_requested = 1
			 WHERE id = ? AND status IN ('pending','queued','running','waiting_approval')`, executionID)
		if err != nil {
			return fmt.Errorf("请求取消执行失败: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return apperr.StateInvalid("执行已结束或已经在取消中")
		}
		canceled = events.Event{
			Type:        events.TypeExecutionCancelRequested,
			ExecutionID: executionID,
			Message:     "已请求取消执行",
			CreatedAt:   clock.Now(),
		}
		_, err = events.Append(ctx, tx, &canceled)
		return err
	})
	if err != nil {
		return err
	}
	r.pub.Notify(canceled)
	return nil
}

// DecideApproval 处理审批决策。
//
// 通过时 enqueue 会在同一事务里重新投递一个执行任务（等待中的执行没有活动任务，
// 不会与任务队列的去重逻辑冲突）；驳回时直接把步骤与执行收敛为失败，
// 不再投递任务，避免「驳回后又被跑起来」。
func (r *Repository) DecideApproval(ctx context.Context, executionID, stepKey, decision string, user identity.User, comment string, enqueue func(ctx context.Context, tx *sql.Tx) error) error {
	if decision != model.ApprovalApproved && decision != model.ApprovalRejected {
		return apperr.Validation("审批结果不合法", nil)
	}
	actor := actorName(user)
	var decided events.Event
	err := r.db.Tx(ctx, func(tx *sql.Tx) error {
		// 终态守卫：执行已取消/结束（常见于「审批等待时取消」）后，
		// 残留的审批按钮不得再把执行拉回 running。与审批行在同一事务内加锁读取。
		var exStatus, requester, originalActor string
		if err := tx.QueryRowContext(ctx,
			`SELECT status, COALESCE(JSON_UNQUOTE(JSON_EXTRACT(snapshot_json,'$.requesterId')),''),actor FROM pipeline_executions WHERE id = ? FOR UPDATE`, executionID).Scan(&exStatus, &requester, &originalActor); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return apperr.NotFound("执行记录")
			}
			return fmt.Errorf("读取执行状态失败: %w", err)
		}
		if model.Status(exStatus).Terminal() {
			return apperr.StateInvalid("执行已结束，不能审批")
		}

		// Old executions only recorded a display name.
		if requester == "" && originalActor == actor {
			requester = user.ID
		}
		if requester != "" {
			if err := auth.AssertNotSelfApproval(requester, user.ID, user.Role); err != nil {
				return err
			}
		}
		var status string
		err := tx.QueryRowContext(ctx,
			`SELECT status FROM pipeline_approvals WHERE execution_id = ? AND step_key = ? FOR UPDATE`,
			executionID, stepKey).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("待审批步骤")
		}
		if err != nil {
			return fmt.Errorf("读取审批记录失败: %w", err)
		}
		if status != model.ApprovalPending {
			return apperr.StateInvalid("该步骤已经完成审批")
		}

		now := clock.Now()
		if _, err := tx.ExecContext(ctx,
			`UPDATE pipeline_approvals SET status = ?, decided_at = ?, decided_by = ?, comment = ?
			 WHERE execution_id = ? AND step_key = ?`,
			decision, now, actor, truncate(comment, 1024), executionID, stepKey); err != nil {
			return fmt.Errorf("更新审批记录失败: %w", err)
		}

		evType := events.TypeApprovalApproved
		message := "审批通过"
		if decision == model.ApprovalRejected {
			evType = events.TypeApprovalRejected
			message = "审批驳回：" + truncate(comment, 200)
			if _, err := tx.ExecContext(ctx,
				`UPDATE step_executions SET status = 'failed', error = ?, finished_at = ?
				 WHERE execution_id = ? AND step_key = ? AND status = 'waiting_approval'`,
				message, now, executionID, stepKey); err != nil {
				return fmt.Errorf("更新步骤状态失败: %w", err)
			}
			var stageKey string
			if err := tx.QueryRowContext(ctx,
				`SELECT stage_key FROM step_executions WHERE execution_id = ? AND step_key = ?`,
				executionID, stepKey).Scan(&stageKey); err == nil && stageKey != "" {
				if _, err := tx.ExecContext(ctx,
					`UPDATE stage_executions SET status = 'failed', finished_at = ?
					 WHERE execution_id = ? AND stage_key = ?`,
					now, executionID, stageKey); err != nil {
					return fmt.Errorf("更新阶段状态失败: %w", err)
				}
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE step_executions SET status = 'canceled', error = '执行已驳回', finished_at = ?
				 WHERE execution_id = ? AND status IN ('pending','queued')`,
				now, executionID); err != nil {
				return fmt.Errorf("更新未开始步骤失败: %w", err)
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE stage_executions SET status = 'canceled', finished_at = ?
				 WHERE execution_id = ? AND status = 'pending'`,
				now, executionID); err != nil {
				return fmt.Errorf("更新未开始阶段失败: %w", err)
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE pipeline_executions SET status = 'failed', error = ?, finished_at = ? WHERE id = ?`,
				message, now, executionID); err != nil {
				return fmt.Errorf("更新执行状态失败: %w", err)
			}
		}

		decided = events.Event{
			Type:        evType,
			ExecutionID: executionID,
			StepKey:     stepKey,
			Status:      decision,
			Message:     message,
			CreatedAt:   now,
		}
		if _, err := events.Append(ctx, tx, &decided); err != nil {
			return err
		}
		if decision == model.ApprovalApproved && enqueue != nil {
			return enqueue(ctx, tx)
		}
		return nil
	})
	if err != nil {
		return err
	}
	r.pub.Notify(decided)
	return nil
}

// Update implements engine.Store：事务内执行引擎写入，提交后统一广播事件。
func (r *Repository) Update(ctx context.Context, executionID string, fn func(tx engine.Tx) error) error {
	var collected []events.Event
	err := r.db.Tx(ctx, func(sqlTx *sql.Tx) error {
		// Acquire the same parent lock as approval and event publication before writing child rows.
		var locked string
		if err := sqlTx.QueryRowContext(ctx, "SELECT id FROM pipeline_executions WHERE id=? FOR UPDATE", executionID).Scan(&locked); err != nil {
			return err
		}
		t := &txWriter{sqlTx: sqlTx, events: &collected}
		return fn(t)
	})
	if err != nil {
		return err
	}
	for _, ev := range collected {
		r.pub.Notify(ev)
	}
	return nil
}

// txWriter 是 engine.Tx 的事务实现。
type txWriter struct {
	sqlTx  *sql.Tx
	events *[]events.Event
}

func (t *txWriter) SaveExecution(ctx context.Context, ex *model.Execution) error {
	_, err := t.sqlTx.ExecContext(ctx,
		`UPDATE pipeline_executions SET status = ?, error = ?, cancel_requested = GREATEST(cancel_requested, ?), started_at = ?, finished_at = ?
		 WHERE id = ?`,
		ex.Status, ex.Error, ex.CancelRequested, ex.StartedAt, ex.FinishedAt, ex.ID)
	if err != nil {
		return fmt.Errorf("更新执行状态失败: %w", err)
	}
	return nil
}

func (t *txWriter) SaveStage(ctx context.Context, st *model.StageExecution) error {
	_, err := t.sqlTx.ExecContext(ctx,
		`UPDATE stage_executions SET status = ?, started_at = ?, finished_at = ?
		 WHERE execution_id = ? AND stage_key = ?`,
		st.Status, st.StartedAt, st.FinishedAt, st.ExecutionID, st.StageKey)
	if err != nil {
		return fmt.Errorf("更新阶段状态失败: %w", err)
	}
	return nil
}

func (t *txWriter) SaveStep(ctx context.Context, st *model.StepExecution) error {
	output := ""
	if len(st.Output) > 0 {
		raw, err := json.Marshal(st.Output)
		if err != nil {
			return fmt.Errorf("序列化步骤输出失败: %w", err)
		}
		output = string(raw)
	}
	_, err := t.sqlTx.ExecContext(ctx,
		`UPDATE step_executions SET status = ?, attempts = ?, started_at = ?, finished_at = ?, error = ?, output_json = ?
		 WHERE execution_id = ? AND step_key = ?`,
		st.Status, st.Attempts, st.StartedAt, st.FinishedAt, st.Error, output, st.ExecutionID, st.StepKey)
	if err != nil {
		return fmt.Errorf("更新步骤状态失败: %w", err)
	}
	return nil
}

func (t *txWriter) AddArtifact(ctx context.Context, a *model.Artifact) error {
	_, err := t.sqlTx.ExecContext(ctx,
		`INSERT INTO pipeline_artifacts (id, execution_id, step_key, name, kind, ref, digest, size, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.ExecutionID, a.StepKey, a.Name, a.Kind, a.Ref, a.Digest, a.Size, a.CreatedAt)
	if err != nil {
		return fmt.Errorf("写入制品失败: %w", err)
	}
	return nil
}

func (t *txWriter) RequestApproval(ctx context.Context, a *model.Approval) error {
	_, err := t.sqlTx.ExecContext(ctx,
		`INSERT INTO pipeline_approvals (id, execution_id, step_key, status, requested_at, decided_at, decided_by, comment)
		 VALUES (?, ?, ?, 'pending', ?, '', '', '')
		 ON DUPLICATE KEY UPDATE status = status`,
		a.ID, a.ExecutionID, a.StepKey, a.RequestedAt)
	if err != nil {
		return fmt.Errorf("创建审批记录失败: %w", err)
	}
	return nil
}

func (t *txWriter) AppendEvent(ctx context.Context, ev *events.Event) error {
	if ev.CreatedAt == "" {
		ev.CreatedAt = clock.Now()
	}
	if _, err := events.Append(ctx, t.sqlTx, ev); err != nil {
		return fmt.Errorf("写入执行事件失败: %w", err)
	}
	*t.events = append(*t.events, *ev)
	return nil
}

// ── 工具 ────────────────────────────────────────────────────

func configHash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func truncate(s string, n int) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= n {
		return string(runes)
	}
	return string(runes[:n])
}

func wrapDuplicate(err error, message string) error {
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1062 {
		return apperr.Conflict(message)
	}
	return err
}

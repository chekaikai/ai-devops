package aiops

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/httpx"
	"github.com/pcxx/ops-platform/internal/store"
)

// ── 数据模型 ────────────────────────────────────────────────

// ModelRow 是一条自定义模型配置（OpenAI 兼容 chat/completions）。
type ModelRow struct {
	ID        string
	Name      string
	BaseURL   string
	APIKey    string // 落库为密文，对外输出时用 MaskedAPIKey 代替
	Model     string
	TimeoutMS int
	IsDefault bool
	Enabled   bool
	CreatedAt string
	UpdatedAt string
}

// ModelView 是模型的对外表示，绝不回传明文 API Key。
type ModelView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	BaseURL   string `json:"baseUrl"`
	HasAPIKey bool   `json:"hasApiKey"`
	Model     string `json:"model"`
	TimeoutMS int    `json:"timeoutMs"`
	IsDefault bool   `json:"isDefault"`
	Enabled   bool   `json:"enabled"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

// MCPAgentRow 是一条自定义 MCP agent 配置。
type MCPAgentRow struct {
	ID          string
	Name        string
	Transport   string
	URL         string
	Token       string // 落库为密文，对外用 HasToken 表示
	Description string
	Enabled     bool
	CreatedAt   string
	UpdatedAt   string
}

// MCPAgentView 是 MCP agent 的对外表示。
type MCPAgentView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Transport   string `json:"transport"`
	URL         string `json:"url"`
	HasToken    bool   `json:"hasToken"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
}

// ── 仓储 ────────────────────────────────────────────────────

type agentRepo struct{ db *store.DB }

func newAgentRepo(db *store.DB) *agentRepo { return &agentRepo{db: db} }

// ── 模型 CRUD ──

const modelColumns = `id, name, base_url, api_key, model, timeout_ms, is_default, enabled, created_at, updated_at`

func (r *agentRepo) ListModels(ctx context.Context) ([]ModelRow, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+modelColumns+` FROM aiops_models ORDER BY is_default DESC, created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("查询模型列表失败: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []ModelRow{}
	for rows.Next() {
		row, err := scanModel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *agentRepo) FindModel(ctx context.Context, id string) (*ModelRow, error) {
	row, err := scanModel(r.db.QueryRowContext(ctx,
		`SELECT `+modelColumns+` FROM aiops_models WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (r *agentRepo) InsertModel(ctx context.Context, row ModelRow) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO aiops_models (id, name, base_url, api_key, model, timeout_ms, is_default, enabled, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.ID, row.Name, row.BaseURL, row.APIKey, row.Model, row.TimeoutMS,
		boolInt(row.IsDefault), boolInt(row.Enabled), row.CreatedAt, row.UpdatedAt)
	if err != nil {
		return fmt.Errorf("创建模型失败: %w", err)
	}
	return nil
}

func (r *agentRepo) UpdateModel(ctx context.Context, row ModelRow) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE aiops_models SET name = ?, base_url = ?, api_key = ?, model = ?,
		 timeout_ms = ?, is_default = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		row.Name, row.BaseURL, row.APIKey, row.Model, row.TimeoutMS,
		boolInt(row.IsDefault), boolInt(row.Enabled), row.UpdatedAt, row.ID)
	if err != nil {
		return fmt.Errorf("更新模型失败: %w", err)
	}
	return nil
}

func (r *agentRepo) DeleteModel(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM aiops_models WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除模型失败: %w", err)
	}
	return nil
}

// ClearDefault 把某模型之外的所有默认标记清除，保证只有一个默认模型。
func (r *agentRepo) ClearDefault(ctx context.Context, exceptID string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE aiops_models SET is_default = 0 WHERE is_default = 1 AND id != ?`, exceptID)
	if err != nil {
		return fmt.Errorf("清除默认标记失败: %w", err)
	}
	return nil
}

// ── MCP agent CRUD ──

const agentColumns = `id, name, transport, url, token, description, enabled, created_at, updated_at`

func (r *agentRepo) ListAgents(ctx context.Context) ([]MCPAgentRow, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+agentColumns+` FROM aiops_mcp_agents ORDER BY created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("查询 MCP agent 列表失败: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []MCPAgentRow{}
	for rows.Next() {
		row, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *agentRepo) FindAgent(ctx context.Context, id string) (*MCPAgentRow, error) {
	row, err := scanAgent(r.db.QueryRowContext(ctx,
		`SELECT `+agentColumns+` FROM aiops_mcp_agents WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (r *agentRepo) InsertAgent(ctx context.Context, row MCPAgentRow) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO aiops_mcp_agents (id, name, transport, url, token, description, enabled, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		row.ID, row.Name, row.Transport, row.URL, row.Token, row.Description,
		boolInt(row.Enabled), row.CreatedAt, row.UpdatedAt)
	if err != nil {
		return fmt.Errorf("创建 MCP agent 失败: %w", err)
	}
	return nil
}

func (r *agentRepo) UpdateAgent(ctx context.Context, row MCPAgentRow) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE aiops_mcp_agents SET name = ?, transport = ?, url = ?, token = ?,
		 description = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		row.Name, row.Transport, row.URL, row.Token, row.Description,
		boolInt(row.Enabled), row.UpdatedAt, row.ID)
	if err != nil {
		return fmt.Errorf("更新 MCP agent 失败: %w", err)
	}
	return nil
}

func (r *agentRepo) DeleteAgent(ctx context.Context, id string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM aiops_mcp_agents WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除 MCP agent 失败: %w", err)
	}
	return nil
}

// ── 扫描辅助 ──

type rowScanner interface{ Scan(dest ...any) error }

func scanModel(s rowScanner) (ModelRow, error) {
	var row ModelRow
	var isDefault, enabled int
	if err := s.Scan(&row.ID, &row.Name, &row.BaseURL, &row.APIKey, &row.Model,
		&row.TimeoutMS, &isDefault, &enabled, &row.CreatedAt, &row.UpdatedAt); err != nil {
		return row, fmt.Errorf("扫描模型失败: %w", err)
	}
	row.IsDefault = isDefault != 0
	row.Enabled = enabled != 0
	return row, nil
}

func scanAgent(s rowScanner) (MCPAgentRow, error) {
	var row MCPAgentRow
	var enabled int
	if err := s.Scan(&row.ID, &row.Name, &row.Transport, &row.URL, &row.Token,
		&row.Description, &enabled, &row.CreatedAt, &row.UpdatedAt); err != nil {
		return row, fmt.Errorf("扫描 MCP agent 失败: %w", err)
	}
	row.Enabled = enabled != 0
	return row, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ── 服务 ────────────────────────────────────────────────────

// AgentService 管理自定义模型与 MCP agent 配置。
type AgentService struct {
	repo   *agentRepo
	cipher *cryptox.Cipher
}

func NewAgentService(db *store.DB, cipher *cryptox.Cipher) *AgentService {
	return &AgentService{repo: newAgentRepo(db), cipher: cipher}
}

// ── 模型 ──

func (s *AgentService) ListModels(ctx context.Context) ([]ModelView, error) {
	rows, err := s.repo.ListModels(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ModelView, 0, len(rows))
	for _, row := range rows {
		out = append(out, modelToView(row))
	}
	return out, nil
}

type modelInput struct {
	Name      string
	BaseURL   string
	APIKey    string // 明文入参；留空表示「不修改已存 API Key」
	Model     string
	TimeoutMS int
	IsDefault bool
	Enabled   bool
}

func (s *AgentService) CreateModel(ctx context.Context, in modelInput) (ModelView, error) {
	if err := validateModel(in); err != nil {
		return ModelView{}, err
	}
	now := clock.Now()
	row := ModelRow{
		ID: uuid.NewString(), Name: in.Name, BaseURL: in.BaseURL,
		Model: in.Model, TimeoutMS: in.TimeoutMS, IsDefault: in.IsDefault, Enabled: in.Enabled,
		CreatedAt: now, UpdatedAt: now,
	}
	enc, err := s.encrypt(in.APIKey)
	if err != nil {
		return ModelView{}, err
	}
	row.APIKey = enc

	if in.IsDefault {
		if err := s.repo.ClearDefault(ctx, ""); err != nil {
			return ModelView{}, err
		}
	}
	if err := s.repo.InsertModel(ctx, row); err != nil {
		return ModelView{}, err
	}
	return modelToView(row), nil
}

func (s *AgentService) UpdateModel(ctx context.Context, id string, in modelInput) (ModelView, error) {
	if err := validateModel(in); err != nil {
		return ModelView{}, err
	}
	existing, err := s.repo.FindModel(ctx, id)
	if err != nil {
		return ModelView{}, err
	}
	if existing == nil {
		return ModelView{}, apperr.NotFound("模型")
	}

	// API Key 留空 = 保持原值不变，便于只改名字/地址时不用重新输入密钥。
	apiKey := existing.APIKey
	if strings.TrimSpace(in.APIKey) != "" {
		enc, err := s.encrypt(strings.TrimSpace(in.APIKey))
		if err != nil {
			return ModelView{}, err
		}
		apiKey = enc
	}

	row := *existing
	row.Name, row.BaseURL, row.Model = in.Name, in.BaseURL, in.Model
	row.TimeoutMS, row.IsDefault, row.Enabled = in.TimeoutMS, in.IsDefault, in.Enabled
	row.APIKey = apiKey
	row.UpdatedAt = clock.Now()

	if in.IsDefault {
		if err := s.repo.ClearDefault(ctx, id); err != nil {
			return ModelView{}, err
		}
	}
	if err := s.repo.UpdateModel(ctx, row); err != nil {
		return ModelView{}, err
	}
	return modelToView(row), nil
}

func (s *AgentService) DeleteModel(ctx context.Context, id string) error {
	existing, err := s.repo.FindModel(ctx, id)
	if err != nil {
		return err
	}
	if existing == nil {
		return apperr.NotFound("模型")
	}
	return s.repo.DeleteModel(ctx, id)
}

// TestModel 用一次极小的 chat/completions 请求验证模型连通性。
func (s *AgentService) TestModel(ctx context.Context, id string) (string, error) {
	row, err := s.repo.FindModel(ctx, id)
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", apperr.NotFound("模型")
	}
	key, err := s.decrypt(row.APIKey)
	if err != nil {
		return "", err
	}
	timeout := time.Duration(row.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	client, err := httpx.New(row.BaseURL, httpx.Options{Timeout: timeout, Bearer: key})
	if err != nil {
		return "", err
	}
	payload := map[string]any{
		"model": row.Model, "temperature": 0,
		"messages":   []map[string]string{{"role": "user", "content": "ping"}},
		"max_tokens": 4,
	}
	resp, err := client.PostJSON(ctx, "/chat/completions", payload)
	if err != nil {
		// 网络层错误：透传底层原因，便于排查地址/超时/TLS 问题
		return "", apperr.Upstream(fmt.Sprintf("模型连接失败：%v", err), err)
	}
	if err := resp.EnsureOK("调用模型"); err != nil {
		// 上游返回非 2xx（如模型名不存在、鉴权失败）：把状态码与响应片段透传给用户，
		// 否则前端只能看到「模型连接失败」五个字，无法自助排查。
		return "", apperr.Upstream(fmt.Sprintf("模型连接失败：%v", err), err)
	}
	return fmt.Sprintf("模型 %s（%s）连接正常", row.Name, row.Model), nil
}

// ActiveModelInfo 是跨模块读取当前模型配置的只读快照。
//
// 对话助手（assistant）与巡检引擎共用同一份「自定义模型」配置，
// 但 callableModel 是非导出类型，跨包无法声明。这里补一个导出快照，
// 避免 assistant 为了一个字段去重复实现模型的读取与解密。
type ActiveModelInfo struct {
	Name    string
	BaseURL string
	APIKey  string // 明文，仅在进程内存中使用
	Model   string
	Timeout time.Duration
}

// ActiveModelInfo 返回当前启用的自定义模型；没有任何启用模型时返回 (nil, nil)。
func (s *AgentService) ActiveModelInfo(ctx context.Context) (*ActiveModelInfo, error) {
	m, err := s.ActiveModel(ctx)
	if err != nil || m == nil {
		return nil, err
	}
	return &ActiveModelInfo{
		Name: m.Name, BaseURL: m.BaseURL, APIKey: m.APIKey,
		Model: m.Model, Timeout: m.Timeout,
	}, nil
}

// EnabledModelByID 按 ID 返回一个已启用的模型配置；不存在或已停用时返回 (nil, nil)。
// 供对话助手在多个模型之间切换时使用。
func (s *AgentService) EnabledModelByID(ctx context.Context, id string) (*ActiveModelInfo, error) {
	row, err := s.repo.FindModel(ctx, id)
	if err != nil {
		return nil, err
	}
	if row == nil || !row.Enabled {
		return nil, nil
	}
	key, err := s.decrypt(row.APIKey)
	if err != nil {
		return nil, fmt.Errorf("解密模型 API Key 失败: %w", err)
	}
	timeout := time.Duration(row.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &ActiveModelInfo{
		Name: row.Name, BaseURL: row.BaseURL, APIKey: key,
		Model: row.Model, Timeout: timeout,
	}, nil
}

// callableModel 是「可被巡检引擎直接调用」的模型配置，包含解密后的明文 Key。
type callableModel struct {
	Name    string
	BaseURL string
	APIKey  string // 明文，仅在内存中使用，绝不写日志或返回给前端
	Model   string
	Timeout time.Duration
}

// ActiveModel 返回「应被巡检引擎采用」的自定义模型：优先默认模型，其次第一个启用模型。
// 无任何启用模型时返回 nil，由调用方回退到 .env 的静态 LLM 配置。
func (s *AgentService) ActiveModel(ctx context.Context) (*callableModel, error) {
	rows, err := s.repo.ListModels(ctx)
	if err != nil {
		return nil, err
	}
	var fallback *ModelRow
	for i := range rows {
		if !rows[i].Enabled {
			continue
		}
		if fallback == nil {
			fallback = &rows[i]
		}
		if rows[i].IsDefault {
			return s.toCallable(&rows[i])
		}
	}
	if fallback == nil {
		return nil, nil
	}
	return s.toCallable(fallback)
}

func (s *AgentService) toCallable(row *ModelRow) (*callableModel, error) {
	key, err := s.decrypt(row.APIKey)
	if err != nil {
		return nil, fmt.Errorf("解密模型 API Key 失败: %w", err)
	}
	timeout := time.Duration(row.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &callableModel{
		Name: row.Name, BaseURL: row.BaseURL, APIKey: key,
		Model: row.Model, Timeout: timeout,
	}, nil
}

func (s *AgentService) encrypt(plain string) (string, error) {
	if s.cipher == nil {
		return plain, nil // 无密钥环境退化为明文，保证开发环境可用
	}
	return s.cipher.Encrypt(plain)
}

func (s *AgentService) decrypt(stored string) (string, error) {
	if s.cipher == nil {
		return stored, nil
	}
	return s.cipher.Decrypt(stored)
}

func validateModel(in modelInput) error {
	var problems []string
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 64 {
		problems = append(problems, "名称不能为空且不超过 64 个字符")
	}
	if strings.TrimSpace(in.BaseURL) == "" {
		problems = append(problems, "接口地址不能为空")
	}
	if strings.TrimSpace(in.Model) == "" {
		problems = append(problems, "模型名不能为空")
	}
	if in.TimeoutMS <= 0 || in.TimeoutMS > 300_000 {
		problems = append(problems, "超时必须是 1-300000 毫秒")
	}
	if len(problems) > 0 {
		return apperr.Validation("模型参数校验失败", problems)
	}
	return nil
}

func modelToView(row ModelRow) ModelView {
	return ModelView{
		ID: row.ID, Name: row.Name, BaseURL: row.BaseURL, HasAPIKey: row.APIKey != "",
		Model: row.Model, TimeoutMS: row.TimeoutMS, IsDefault: row.IsDefault,
		Enabled: row.Enabled, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

// ── MCP agent ──

func (s *AgentService) ListAgents(ctx context.Context) ([]MCPAgentView, error) {
	rows, err := s.repo.ListAgents(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]MCPAgentView, 0, len(rows))
	for _, row := range rows {
		out = append(out, agentToView(row))
	}
	return out, nil
}

type agentInput struct {
	Name        string
	Transport   string
	URL         string
	Token       string
	Description string
	Enabled     bool
}

func (s *AgentService) CreateAgent(ctx context.Context, in agentInput) (MCPAgentView, error) {
	if err := validateAgent(in); err != nil {
		return MCPAgentView{}, err
	}
	now := clock.Now()
	row := MCPAgentRow{
		ID: uuid.NewString(), Name: in.Name, Transport: in.Transport, URL: in.URL,
		Description: in.Description, Enabled: in.Enabled, CreatedAt: now, UpdatedAt: now,
	}
	enc, err := s.encrypt(in.Token)
	if err != nil {
		return MCPAgentView{}, err
	}
	row.Token = enc
	if err := s.repo.InsertAgent(ctx, row); err != nil {
		return MCPAgentView{}, err
	}
	return agentToView(row), nil
}

func (s *AgentService) UpdateAgent(ctx context.Context, id string, in agentInput) (MCPAgentView, error) {
	if err := validateAgent(in); err != nil {
		return MCPAgentView{}, err
	}
	existing, err := s.repo.FindAgent(ctx, id)
	if err != nil {
		return MCPAgentView{}, err
	}
	if existing == nil {
		return MCPAgentView{}, apperr.NotFound("MCP agent")
	}

	token := existing.Token
	if strings.TrimSpace(in.Token) != "" {
		enc, err := s.encrypt(strings.TrimSpace(in.Token))
		if err != nil {
			return MCPAgentView{}, err
		}
		token = enc
	}

	row := *existing
	row.Name, row.Transport, row.URL = in.Name, in.Transport, in.URL
	row.Token, row.Description, row.Enabled = token, in.Description, in.Enabled
	row.UpdatedAt = clock.Now()
	if err := s.repo.UpdateAgent(ctx, row); err != nil {
		return MCPAgentView{}, err
	}
	return agentToView(row), nil
}

func (s *AgentService) DeleteAgent(ctx context.Context, id string) error {
	existing, err := s.repo.FindAgent(ctx, id)
	if err != nil {
		return err
	}
	if existing == nil {
		return apperr.NotFound("MCP agent")
	}
	return s.repo.DeleteAgent(ctx, id)
}

// TestAgent 通过一次 initialize 握手验证 MCP agent 可达性。
func (s *AgentService) TestAgent(ctx context.Context, id string) (string, error) {
	row, err := s.repo.FindAgent(ctx, id)
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", apperr.NotFound("MCP agent")
	}
	token, err := s.decrypt(row.Token)
	if err != nil {
		return "", err
	}
	client := &mcpClient{transport: row.Transport, url: row.URL, token: token}
	info, err := client.initialize(ctx)
	if err != nil {
		return "", apperr.Upstream(fmt.Sprintf("MCP agent 连接失败：%v", err), err)
	}
	return fmt.Sprintf("MCP agent %s（%s）连接正常，服务端：%s %s", row.Name, info.Name, info.Name, info.Version), nil
}

func validateAgent(in agentInput) error {
	var problems []string
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 64 {
		problems = append(problems, "名称不能为空且不超过 64 个字符")
	}
	if in.Transport != "sse" && in.Transport != "http" {
		problems = append(problems, "传输方式只能是 sse 或 http")
	}
	if strings.TrimSpace(in.URL) == "" {
		problems = append(problems, "地址不能为空")
	}
	if len(in.Description) > 500 {
		problems = append(problems, "描述不能超过 500 个字符")
	}
	if len(problems) > 0 {
		return apperr.Validation("MCP agent 参数校验失败", problems)
	}
	return nil
}

func agentToView(row MCPAgentRow) MCPAgentView {
	return MCPAgentView{
		ID: row.ID, Name: row.Name, Transport: row.Transport, URL: row.URL,
		HasToken: row.Token != "", Description: row.Description, Enabled: row.Enabled,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
}

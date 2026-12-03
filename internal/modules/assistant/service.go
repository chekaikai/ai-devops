// Package assistant 是平台内置的对话助手：对接 OpenAI 兼容的自定义模型，
// 通过只读工具查询平台真实数据（主机、发布、审批、K8s、Docker），
// 让「现在有多少台主机」「哪台主机 CPU 最高」这类问题可以直接用自然语言问。
//
// 设计取舍：
//   - 工具全部只读：助手不会替用户执行发布、删容器等变更操作，
//     需要变更时提示用户去对应页面操作，避免自然语言误触发高风险动作；
//   - 不引入第三方 agent 框架：OpenAI tools 协议本身足够简单，
//     自己实现一轮工具循环（最多 4 轮）即可，依赖越少越容易排查；
//   - 模型配置复用 AIOps 的「自定义模型」（aiops_models 表），
//     没有配置时回退 .env 的 AIOPS_LLM_*，两者都没有则明确提示未配置。
package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/httpx"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/aiops"
	"github.com/pcxx/ops-platform/internal/modules/approvals"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/docker"
	"github.com/pcxx/ops-platform/internal/modules/hosts"
	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"github.com/pcxx/ops-platform/internal/modules/releases"
)

const (
	maxHistoryMessages = 12
	maxMessageRunes    = 4000
	maxToolRounds      = 4
	maxToolResultChars = 8000
	defaultTimeout     = 30 * time.Second
)

// Message 是一条对话消息，仅接受 user / assistant 两种角色。
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ChatRequest struct {
	Messages []Message `json:"messages"`
	// ModelID 为空表示使用默认模型；否则使用指定模型（必须已启用）。
	ModelID string `json:"modelId"`
}

// ModelBrief 是助手可切换的模型（不含地址与密钥）。
type ModelBrief struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Model     string `json:"model"`
	IsDefault bool   `json:"isDefault"`
}

// ToolTrace 记录一次工具调用的痕迹，前端折叠展示「查了哪些数据」。
type ToolTrace struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

type ChatResponse struct {
	Answer string      `json:"answer"`
	Model  string      `json:"model"`
	Source string      `json:"source"`
	Tools  []ToolTrace `json:"tools"`
}

// Status 是助手可用性探测：前端据此决定显示「开始对话」还是「去配置模型」。
type Status struct {
	Configured bool   `json:"configured"`
	Model      string `json:"model"`
	Name       string `json:"name"`
	Source     string `json:"source"` // db | env | none
	Error      string `json:"error,omitempty"`
}

// Service 持有对话所需的外部依赖，全部只读。
type Service struct {
	cfg       config.AIOpsConfig
	models    *aiops.AgentService
	hosts     *hosts.Service
	releases  *releases.Service
	approvals *approvals.Service
	k8s       *k8s.Service
	docker    *docker.Service
	audit     *audit.Repository
	log       *slog.Logger
	tools     map[string]tool
}

func NewService(
	cfg config.AIOpsConfig,
	models *aiops.AgentService,
	hostSvc *hosts.Service,
	releaseSvc *releases.Service,
	approvalSvc *approvals.Service,
	k8sSvc *k8s.Service,
	dockerSvc *docker.Service,
	auditRepo *audit.Repository,
	log *slog.Logger,
) *Service {
	s := &Service{
		cfg: cfg, models: models, hosts: hostSvc, releases: releaseSvc,
		approvals: approvalSvc, k8s: k8sSvc, docker: dockerSvc,
		audit: auditRepo, log: log,
	}
	s.tools = buildTools(s)
	return s
}

// ── 模型解析 ────────────────────────────────────────────────

type modelConfig struct {
	Name    string
	BaseURL string
	APIKey  string
	Model   string
	Timeout time.Duration
	Source  string
}

func (s *Service) resolveModel(ctx context.Context) (*modelConfig, error) {
	if s.models != nil {
		info, err := s.models.ActiveModelInfo(ctx)
		if err != nil {
			// 有模型配置但读不出来（典型是 CREDENTIAL_KEY 更换导致密钥解不开）：
			// 必须如实报错，不能悄悄降级成「未配置」，否则用户会反复怀疑自己没保存。
			return nil, fmt.Errorf("模型配置不可用：%w", err)
		}
		if info != nil && info.BaseURL != "" {
			timeout := info.Timeout
			if timeout <= 0 {
				timeout = defaultTimeout
			}
			return &modelConfig{
				Name: info.Name, BaseURL: info.BaseURL, APIKey: info.APIKey,
				Model: info.Model, Timeout: timeout, Source: "db",
			}, nil
		}
	}
	if s.cfg.LLMBaseURL != "" {
		timeout := s.cfg.Timeout
		if timeout <= 0 {
			timeout = defaultTimeout
		}
		model := s.cfg.LLMModel
		if model == "" {
			model = "gpt-4o-mini"
		}
		return &modelConfig{
			Name: "环境变量模型", BaseURL: s.cfg.LLMBaseURL, APIKey: s.cfg.LLMAPIKey,
			Model: model, Timeout: timeout, Source: "env",
		}, nil
	}
	return nil, nil
}

func (s *Service) Status(ctx context.Context) Status {
	cfg, err := s.resolveModel(ctx)
	if err != nil {
		return Status{Source: "none", Error: err.Error()}
	}
	if cfg == nil {
		return Status{Source: "none"}
	}
	return Status{
		Configured: true, Model: cfg.Model, Name: cfg.Name, Source: cfg.Source,
	}
}

// ── 对话主流程 ──────────────────────────────────────────────

const systemPrompt = `你是 devops 运维平台的智能助手，服务于运维同学。
你可以调用平台提供的只读工具查询真实数据，例如主机数量、主机 CPU/内存使用率、发布记录、待审批、K8s 集群状态、Docker 环境等。

回答要求：
1. 涉及平台数据时，必须先调用工具获取真实数据，绝不凭印象编造数字。
2. 先给结论，再给必要细节；能用列表就用列表，不要长篇大论。
3. 工具报错时如实说明原因（例如某个集群不可达），不要假装成功。
4. 你只能查询，不能执行变更操作；用户要做发布、扩缩容、重启、删除时，提示去对应页面操作。
5. 使用中文回答（用户用英文提问时可用英文），不要输出 HTML 或 Markdown 表格代码块。`

// Models 返回助手可切换的模型列表（只看已启用的）。
func (s *Service) Models(ctx context.Context) ([]ModelBrief, error) {
	if s.models == nil {
		return []ModelBrief{}, nil
	}
	rows, err := s.models.ListModels(ctx)
	if err != nil {
		return nil, apperr.Internal("读取模型列表失败", err)
	}
	out := make([]ModelBrief, 0, len(rows))
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		out = append(out, ModelBrief{ID: row.ID, Name: row.Name, Model: row.Model, IsDefault: row.IsDefault})
	}
	return out, nil
}

func (s *Service) Chat(ctx context.Context, req ChatRequest, actor identity.User) (ChatResponse, error) {
	cfg, err := s.selectModel(ctx, strings.TrimSpace(req.ModelID))
	if err != nil {
		return ChatResponse{}, err
	}
	if cfg == nil {
		return ChatResponse{}, apperr.Conflict("尚未配置自定义模型：请到「智能运维 → 智能体配置」添加一个 OpenAI 兼容模型并设为默认")
	}

	history, err := normalizeMessages(req.Messages)
	if err != nil {
		return ChatResponse{}, err
	}

	messages := make([]apiMessage, 0, len(history)+4)
	messages = append(messages, apiMessage{Role: "system", Content: systemPrompt})
	messages = append(messages, history...)

	tools := s.toolDefinitions()
	traces := make([]ToolTrace, 0, 4)
	var lastContent string

	for round := 0; round < maxToolRounds; round++ {
		reply, callErr := s.complete(ctx, cfg, messages, tools)
		if callErr != nil {
			return ChatResponse{}, callErr
		}
		if content := strings.TrimSpace(reply.Content); content != "" {
			lastContent = content
		}
		if len(reply.ToolCalls) == 0 {
			return ChatResponse{Answer: lastContent, Model: cfg.Model, Source: cfg.Source, Tools: traces}, nil
		}

		messages = append(messages, apiMessage{
			Role: "assistant", Content: reply.Content, ToolCalls: reply.ToolCalls,
		})
		for _, call := range reply.ToolCalls {
			result, summary := s.runTool(ctx, call)
			traces = append(traces, ToolTrace{Name: call.Function.Name, Summary: summary})
			messages = append(messages, apiMessage{
				Role: "tool", ToolCallID: call.ID, Name: call.Function.Name,
				Content: truncateRunes(result, maxToolResultChars),
			})
		}
	}

	if lastContent == "" {
		lastContent = "抱歉，这次查询的步骤太多了，没能得出结论。可以换一种更具体的问法，例如「现在有多少台主机」。"
	}
	return ChatResponse{Answer: lastContent, Model: cfg.Model, Source: cfg.Source, Tools: traces}, nil
}

// selectModel 优先使用用户选中的模型，未指定时回退到默认/首个启用模型。
func (s *Service) selectModel(ctx context.Context, modelID string) (*modelConfig, error) {
	if modelID == "" {
		cfg, err := s.resolveModel(ctx)
		if err != nil {
			return nil, apperr.Conflict(err.Error())
		}
		return cfg, nil
	}
	if s.models == nil {
		return nil, apperr.Conflict("所选模型不可用：模型配置未初始化")
	}
	info, err := s.models.EnabledModelByID(ctx, modelID)
	if err != nil {
		return nil, apperr.Conflict("所选模型不可用：" + err.Error())
	}
	if info == nil {
		return nil, apperr.Conflict("所选模型不存在或已停用，请刷新模型列表")
	}
	timeout := info.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return &modelConfig{
		Name: info.Name, BaseURL: info.BaseURL, APIKey: info.APIKey,
		Model: info.Model, Timeout: timeout, Source: "db",
	}, nil
}

func (s *Service) runTool(ctx context.Context, call apiToolCall) (string, string) {
	name := call.Function.Name
	t, ok := s.tools[name]
	if !ok {
		return fmt.Sprintf("未知工具：%s", name), "未知工具"
	}
	args := json.RawMessage(call.Function.Arguments)
	if len(args) == 0 || !json.Valid(args) {
		args = json.RawMessage("{}")
	}

	runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := t.Run(runCtx, args)
	if err != nil {
		s.log.Warn("助手工具执行失败", "tool", name, "error", err)
		return fmt.Sprintf("工具执行失败：%s", err.Error()), "执行失败：" + truncateRunes(err.Error(), 60)
	}
	return out, truncateRunes(strings.ReplaceAll(strings.TrimSpace(out), "\n", " "), 120)
}

// ── OpenAI 兼容调用 ─────────────────────────────────────────

type apiMessage struct {
	Role       string        `json:"role"`
	Content    string        `json:"content,omitempty"`
	ToolCalls  []apiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	Name       string        `json:"name,omitempty"`
}

type apiToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type apiReply struct {
	Content   string        `json:"content"`
	ToolCalls []apiToolCall `json:"tool_calls"`
}

func (s *Service) complete(ctx context.Context, cfg *modelConfig, messages []apiMessage, tools []map[string]any) (apiReply, error) {
	client, err := httpx.New(cfg.BaseURL, httpx.Options{Timeout: cfg.Timeout, Bearer: cfg.APIKey})
	if err != nil {
		return apiReply{}, apperr.Upstream("模型地址不合法："+err.Error(), err)
	}

	payload := map[string]any{
		"model":       cfg.Model,
		"messages":    messages,
		"temperature": 0.2,
		"tools":       tools,
		"tool_choice": "auto",
	}
	resp, err := client.PostJSON(ctx, "/chat/completions", payload)
	if err != nil {
		return apiReply{}, apperr.Upstream("调用模型失败："+err.Error(), err)
	}
	if err := resp.EnsureOK("调用模型"); err != nil {
		return apiReply{}, apperr.Upstream("模型返回错误："+err.Error(), err)
	}

	var body struct {
		Choices []struct {
			Message struct {
				Content   any           `json:"content"`
				ToolCalls []apiToolCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := resp.JSON(&body); err != nil {
		return apiReply{}, apperr.Upstream("解析模型响应失败："+err.Error(), err)
	}
	if body.Error != nil && body.Error.Message != "" {
		return apiReply{}, apperr.Upstream("模型返回错误："+body.Error.Message, nil)
	}
	if len(body.Choices) == 0 {
		return apiReply{}, apperr.Upstream("模型没有返回任何内容", nil)
	}

	choice := body.Choices[0]
	return apiReply{
		Content:   contentText(choice.Message.Content),
		ToolCalls: choice.Message.ToolCalls,
	}, nil
}

// contentText 兼容 content 为字符串或分段数组两种返回格式。
func contentText(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any:
		var sb strings.Builder
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					sb.WriteString(text)
				}
			}
		}
		return sb.String()
	default:
		return fmt.Sprint(v)
	}
}

// ── 工具定义 ────────────────────────────────────────────────

func (s *Service) toolDefinitions() []map[string]any {
	names := make([]string, 0, len(s.tools))
	for name := range s.tools {
		names = append(names, name)
	}
	// 固定顺序，保证同一轮请求的 tools 数组稳定（部分模型对顺序敏感）。
	order := []string{
		"platform_overview", "list_hosts", "host_detail", "list_recent_releases",
		"list_pending_approvals", "list_k8s_clusters", "k8s_cluster_summary",
		"list_docker_environments", "docker_containers",
	}
	out := make([]map[string]any, 0, len(s.tools))
	for _, name := range order {
		if t, ok := s.tools[name]; ok {
			out = append(out, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name": t.Name, "description": t.Description, "parameters": t.Parameters,
				},
			})
		}
	}
	_ = names
	return out
}

func (s *Service) record(ctx context.Context, actor identity.User, question string, tools []ToolTrace) {
	if s.audit == nil {
		return
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	detail := truncateRunes(question, 160)
	if len(names) > 0 {
		detail += "（工具：" + strings.Join(names, ",") + "）"
	}
	if err := s.audit.Record(ctx, audit.Entry{
		ActorID: actor.ID, ActorName: actor.Name,
		Action: "assistant.chat", TargetType: "assistant", TargetID: actor.ID, Detail: detail,
	}); err != nil {
		s.log.Error("助手对话审计写入失败", "error", err)
	}
}

func normalizeMessages(input []Message) ([]apiMessage, error) {
	cleaned := make([]Message, 0, len(input))
	for _, m := range input {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role != "user" && role != "assistant" {
			continue
		}
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		cleaned = append(cleaned, Message{Role: role, Content: truncateRunes(content, maxMessageRunes)})
	}
	if len(cleaned) == 0 {
		return nil, apperr.Validation("请输入问题", nil)
	}
	if len(cleaned) > maxHistoryMessages {
		cleaned = cleaned[len(cleaned)-maxHistoryMessages:]
	}
	out := make([]apiMessage, 0, len(cleaned))
	for _, m := range cleaned {
		out = append(out, apiMessage{Role: m.Role, Content: m.Content})
	}
	return out, nil
}

func truncateRunes(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + "…"
}

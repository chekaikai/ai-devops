package aiops

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/httpx"
)

// LLMAnalyzer 走 OpenAI 兼容的 chat/completions 接口。
// 不做流式、不做多轮：巡检是批量短请求，一次性拿结构化结论更稳。
type LLMAnalyzer struct {
	client *httpx.Client
	model  string
}

func NewLLMAnalyzer(cfg config.AIOpsConfig) (*LLMAnalyzer, error) {
	if cfg.LLMBaseURL == "" || cfg.LLMAPIKey == "" {
		return nil, nil
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	client, err := httpx.New(cfg.LLMBaseURL, httpx.Options{
		Timeout: timeout,
		Bearer:  cfg.LLMAPIKey,
	})
	if err != nil {
		return nil, err
	}
	return &LLMAnalyzer{client: client, model: cfg.LLMModel}, nil
}

// NewLLMAnalyzerFromModel 从数据库里的自定义模型配置动态构建 analyzer，
// 让「智能体配置」里添加的模型真正参与巡检，而不是只做连通性测试。
func NewLLMAnalyzerFromModel(name, baseURL, apiKey, model string, timeout time.Duration) (*LLMAnalyzer, error) {
	if baseURL == "" || apiKey == "" {
		return nil, nil
	}
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	client, err := httpx.New(baseURL, httpx.Options{Timeout: timeout, Bearer: apiKey})
	if err != nil {
		return nil, err
	}
	_ = name
	return &LLMAnalyzer{client: client, model: model}, nil
}

type llmVerdict struct {
	Analysis   string `json:"analysis"`
	Suggestion string `json:"suggestion"`
}

// Analyze 一次最多分析 8 条，避免把整个巡检结果塞进一个 prompt 导致超长。
// 失败时原样返回规则引擎结论，绝不因为 LLM 挂了就丢掉告警。
func (l *LLMAnalyzer) Analyze(ctx context.Context, findings []Finding) (map[string]llmVerdict, error) {
	if l == nil || len(findings) == 0 {
		return nil, nil
	}
	batch := findings
	if len(batch) > 8 {
		batch = batch[:8]
	}

	type item struct {
		ID        string  `json:"id"`
		Title     string  `json:"title"`
		Severity  string  `json:"severity"`
		Metric    string  `json:"metric"`
		Value     float64 `json:"value"`
		Threshold float64 `json:"threshold"`
		Evidence  string  `json:"evidence"`
	}
	items := make([]item, 0, len(batch))
	for _, f := range batch {
		items = append(items, item{
			ID: f.Fingerprint, Title: f.Title, Severity: f.Severity, Metric: f.Metric,
			Value: f.Value, Threshold: f.Threshold, Evidence: f.Evidence,
		})
	}
	raw, _ := json.Marshal(items)

	payload := map[string]any{
		"model":       l.model,
		"temperature": 0.2,
		"messages": []map[string]string{
			{
				"role": "system",
				"content": "你是资深 SRE。根据给定的运维告警事实，给出简短根因推断与可执行的处置步骤。" +
					"只输出 JSON 数组，每个元素形如 {\"id\":\"...\",\"analysis\":\"...\",\"suggestion\":\"...\"}。" +
					"不要编造未提供的数据，不要输出 Markdown，analysis 与 suggestion 各不超过 120 字。",
			},
			{"role": "user", "content": string(raw)},
		},
	}

	resp, err := l.client.PostJSON(ctx, "/chat/completions", payload)
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("调用 LLM 分析"); err != nil {
		return nil, err
	}
	var decoded struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := resp.JSON(&decoded); err != nil {
		return nil, err
	}
	if len(decoded.Choices) == 0 {
		return nil, fmt.Errorf("LLM 未返回内容")
	}

	content := strings.TrimSpace(decoded.Choices[0].Message.Content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	content = strings.TrimSpace(content)

	var verdicts []struct {
		ID         string `json:"id"`
		Analysis   string `json:"analysis"`
		Suggestion string `json:"suggestion"`
	}
	if err := json.Unmarshal([]byte(content), &verdicts); err != nil {
		return nil, fmt.Errorf("解析 LLM 结论失败: %w", err)
	}
	out := map[string]llmVerdict{}
	for _, v := range verdicts {
		if v.ID == "" {
			continue
		}
		out[v.ID] = llmVerdict{Analysis: "LLM 分析：" + v.Analysis, Suggestion: v.Suggestion}
	}
	return out, nil
}

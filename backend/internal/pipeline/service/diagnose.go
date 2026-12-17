package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpx"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

// ModelConfig 描述用于诊断的 OpenAI 兼容大模型端点。
type ModelConfig struct {
	BaseURL string
	APIKey  string
	Model   string
	Timeout time.Duration
}

// ModelProvider 返回当前启用的模型配置；ok=false 时自动退回内置规则诊断。
type ModelProvider func(ctx context.Context) (ModelConfig, bool)

// DiagnosisResult 是流水线失败诊断的结构化输出。
type DiagnosisResult struct {
	Source      string   `json:"source"`          // llm | rules
	Model       string   `json:"model,omitempty"` // 实际使用的模型名
	FailedSteps []string `json:"failedSteps"`     // 失败的步骤 key
	Summary     string   `json:"summary"`         // 一句话结论
	RootCause   string   `json:"rootCause"`       // 根因定位
	Suggestions []string `json:"suggestions"`     // 可执行的修复建议
}

// Diagnose 收集某次执行中失败/超时步骤的错误与尾部日志，输出根因分析与修复建议。
// 优先调用平台已配置的大模型；未配置或调用失败时自动降级到规则分析，保证始终有明确结论。
func (s *Service) Diagnose(ctx context.Context, executionID string) (*DiagnosisResult, error) {
	detail, err := s.Execution(ctx, executionID)
	if err != nil {
		return nil, err
	}
	if detail.Status != model.StatusFailed && detail.Status != model.StatusTimeout {
		return nil, apperr.StateInvalid("只有失败或超时的执行才支持故障分析")
	}

	var failedSteps []string
	var logSections []string
	publisher := s.repo.Publisher()
	lastID, _ := publisher.LastID(ctx, executionID)

	for _, step := range detail.Steps {
		if step.Status != model.StatusFailed && step.Status != model.StatusTimeout {
			continue
		}
		failedSteps = append(failedSteps, step.StepKey)
		var b strings.Builder
		fmt.Fprintf(&b, "### 步骤 %s（插件：%s，状态：%s）\n", step.StepKey, step.Plugin, step.Status)
		if step.Error != "" {
			fmt.Fprintf(&b, "错误：%s\n", step.Error)
		}
		if lastID > 0 {
			if evs, lerr := publisher.LogPage(ctx, executionID, step.StepKey, 0, lastID); lerr == nil && len(evs) > 0 {
				start := 0
				if len(evs) > 80 {
					start = len(evs) - 80
				}
				b.WriteString("尾部日志：\n")
				for _, ev := range evs[start:] {
					b.WriteString(ev.Message)
					b.WriteByte('\n')
				}
			}
		}
		logSections = append(logSections, b.String())
	}

	evidence := strings.Join(logSections, "\n")
	if evidence == "" {
		evidence = fmt.Sprintf("执行状态：%s\n错误：%s", detail.Status, detail.Error)
	}

	// 优先走大模型分析；未配置或失败时回落规则引擎。
	if s.modelProvider != nil {
		if mcfg, ok := s.modelProvider(ctx); ok && mcfg.BaseURL != "" && mcfg.APIKey != "" {
			if res, err := diagnoseWithLLM(ctx, mcfg, detail.PipelineName, failedSteps, evidence); err == nil {
				return res, nil
			} else {
				s.log.Warn("流水线 AI 诊断调用模型失败，降级到规则诊断", "executionId", executionID, "error", err)
			}
		}
	}

	return diagnoseByRules(failedSteps, detail.Error, evidence), nil
}

func diagnoseWithLLM(ctx context.Context, cfg ModelConfig, pipelineName string, failedSteps []string, evidence string) (*DiagnosisResult, error) {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	client, err := httpx.New(strings.TrimRight(cfg.BaseURL, "/"), httpx.Options{
		Timeout: timeout,
		Bearer:  cfg.APIKey,
	})
	if err != nil {
		return nil, err
	}
	if len(evidence) > 6000 {
		evidence = evidence[len(evidence)-6000:]
	}

	prompt := fmt.Sprintf(
		"你是资深 DevOps/SRE 工程师。请分析以下 CI/CD 流水线「%s」的失败日志，严格返回 JSON 对象（不要 markdown 代码块），包含字段："+
			`{"summary":"一句话结论","rootCause":"具体根因分析","suggestions":["可执行的修复建议1","建议2"]}`+
			"\n\n失败上下文：\n%s",
		pipelineName, evidence,
	)
	payload := map[string]any{
		"model": cfg.Model,
		"messages": []map[string]string{
			{"role": "system", "content": "你只返回合法的 JSON 对象，所有字段使用简体中文。"},
			{"role": "user", "content": prompt},
		},
		"temperature": 0.2,
	}
	resp, err := client.PostJSON(ctx, "/chat/completions", payload)
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, fmt.Errorf("模型返回 HTTP %d", resp.Status)
	}
	var completion struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(resp.Body, &completion); err != nil || len(completion.Choices) == 0 {
		return nil, fmt.Errorf("解析模型响应失败")
	}

	raw := strings.TrimSpace(completion.Choices[0].Message.Content)
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	raw = strings.TrimSpace(raw)

	var parsed struct {
		Summary     string   `json:"summary"`
		RootCause   string   `json:"rootCause"`
		Suggestions []string `json:"suggestions"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil || parsed.Summary == "" {
		return nil, fmt.Errorf("模型输出不是预期的诊断 JSON")
	}
	return &DiagnosisResult{
		Source:      "llm",
		Model:       cfg.Model,
		FailedSteps: failedSteps,
		Summary:     parsed.Summary,
		RootCause:   parsed.RootCause,
		Suggestions: parsed.Suggestions,
	}, nil
}

// diagnoseByRules 内置常见 CI/CD 故障特征库，无需外网/大模型也能给出可操作建议。
func diagnoseByRules(failedSteps []string, execErr, evidence string) *DiagnosisResult {
	lower := strings.ToLower(execErr + "\n" + evidence)
	res := &DiagnosisResult{
		Source:      "rules",
		FailedSteps: failedSteps,
	}

	switch {
	case strings.Contains(lower, "unauthorized") || strings.Contains(lower, "authentication required") || strings.Contains(lower, "401"):
		res.Summary = "外部仓库或镜像仓库鉴权失败"
		res.RootCause = "日志中出现 UNAUTHORIZED / 401，通常是 Git 凭据过期、Harbor 账号密码错误或目标项目无推送权限。"
		res.Suggestions = []string{
			"检查「镜像仓库管理」中对应仓库的用户名、密码及是否勾选「跳过 TLS 校验」",
			"若为代码拉取阶段失败，检查服务目录里配置的 Git 访问凭据（用户名:Token）是否已过期",
		}
	case strings.Contains(lower, "oomkilled") || strings.Contains(lower, "exit code 137") || strings.Contains(lower, "killed"):
		res.Summary = "构建或运行容器发生内存溢出（OOM / Exit 137）"
		res.RootCause = "进程内存超过容器限制被内核 OOM Killer 终止，常见于 Maven/Webpack/Vite 编译或 JVM 堆未设上限。"
		res.Suggestions = []string{
			"调大 Runner Pod 的内存限额（PIPELINE_RUNNER_POD_PROFILE 或集群资源配额）",
			"Node 构建可增加 NODE_OPTIONS=--max-old-space-size=2048；Java 构建可配置 MAVEN_OPTS=-Xmx1536m",
		}
	case strings.Contains(lower, "imagepullbackoff") || strings.Contains(lower, "errimagepull") || strings.Contains(lower, "manifest unknown"):
		res.Summary = "镜像拉取失败（ImagePullBackOff / manifest unknown）"
		res.RootCause = "目标集群或 Docker 主机无法拉取指定镜像，可能是镜像 tag 不存在、Harbor 项目名写错或缺少 imagePullSecrets。"
		res.Suggestions = []string{
			"确认上游 image-build 步骤产出的镜像地址与部署步骤引用的镜像一致",
			"检查目标命名空间是否配置了私有仓库的 imagePullSecrets，或节点能否访问内网 Harbor",
		}
	case strings.Contains(lower, "crashloopbackoff"):
		res.Summary = "新版本容器启动后反复崩溃（CrashLoopBackOff）"
		res.RootCause = "Pod 镜像已拉取但应用进程启动异常退出，常见于缺少环境变量、配置文件错误或数据库连不通。"
		res.Suggestions = []string{
			"前往「K8s 管理」查看对应 Pod 的容器日志与 Events 定位启动报错",
			"建议在部署步骤开启「失败自动回滚」，避免故障版本影响在线流量",
		}
	case strings.Contains(lower, "ssh 主机指纹") || strings.Contains(lower, "host key"):
		res.Summary = "SSH 主机指纹校验未通过"
		res.RootCause = "目标主机的 SSH 公钥指纹与首次登记记录不一致（可能主机重装或 IP 复用）。"
		res.Suggestions = []string{
			"确认目标主机属于合法重装后，由管理员在「主机管理」中重置该主机的 SSH 指纹后重试",
		}
	case strings.Contains(lower, "deadline exceeded") || strings.Contains(lower, "timeout") || strings.Contains(lower, "超时"):
		res.Summary = "步骤执行超时"
		res.RootCause = "步骤在限定超时时间内未完成，常见于依赖下载慢、内网无法访问公网镜像源或工作负载探针一直未就绪。"
		res.Suggestions = []string{
			"检查内网依赖缓存镜像（BUILD_CACHE_IMAGES）与基础镜像（BUILD_BASE_IMAGES）是否配置",
			"适当调大该步骤或整条流水线的超时时间，并检查目标服务的 Readiness 探针",
		}
	default:
		res.Summary = "流水线步骤执行失败，请结合错误摘要与日志排查"
		if execErr != "" {
			res.RootCause = execErr
		} else {
			res.RootCause = "未命中常见故障特征（且当前未启用大模型诊断），请查看失败步骤的完整日志。"
		}
		res.Suggestions = []string{
			"点击「下载日志」查看完整上下文，重点检查失败步骤最后 30 行输出",
			"可在「AIOps → 智能体配置」中启用大模型，以获得更精准的源码/日志级诊断",
		}
	}
	return res
}

package aiops

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
)

// RunResult 是一次巡检的摘要，界面上直接显示「本轮扫了多少、新增几条」。
type RunResult struct {
	Engine     string     `json:"engine"`
	Scanned    int        `json:"scanned"`
	NewCount   int        `json:"newCount"`
	Resolved   int64      `json:"resolved"`
	DurationMS int64      `json:"durationMs"`
	Warnings   []string   `json:"warnings"`
	Findings   []Finding  `json:"findings"`
	Rules      Thresholds `json:"rules"`
	LLMEnabled bool       `json:"llmEnabled"`
	LLMModel   string     `json:"llmModel"`
	LastRunAt  string     `json:"lastRunAt"`
}

type Service struct {
	repo   *Repository
	engine *Engine
	llm    *LLMAnalyzer
	agents *AgentService
	cfg    config.AIOpsConfig
	audit  *audit.Repository
	log    *slog.Logger

	notifier Notifier

	lastRun *RunResult
}

// Notifier 抽象「告警事件推送」，由组装层注入（当前实现见 internal/notify）。
// 空实现时巡检仍正常工作，只是不推送通知。
type Notifier interface {
	SendEvent(ctx context.Context, ev Event)
}

// Event 是一条告警通知事件。
type Event struct {
	Title      string
	Severity   string
	Target     string
	Evidence   string
	Suggestion string
}

func NewService(repo *Repository, engine *Engine, cfg config.AIOpsConfig, auditRepo *audit.Repository, log *slog.Logger) (*Service, error) {
	llm, err := NewLLMAnalyzer(cfg)
	if err != nil {
		return nil, err
	}
	return &Service{repo: repo, engine: engine, llm: llm, cfg: cfg, audit: auditRepo, log: log}, nil
}

// SetAgentService 注入「智能体配置」服务，使巡检能动态采用数据库里配置的自定义模型。
// 必须在 Run / AnalyzeOne 之前调用。
func (s *Service) SetAgentService(agents *AgentService) {
	s.agents = agents
}

// SetNotifier 注入告警通知器。为空时巡检不推送通知。
func (s *Service) SetNotifier(n Notifier) {
	s.notifier = n
}

// resolveAnalyzer 决定本轮巡检用哪个 LLM：
//  1. 优先采用数据库里「启用 + 默认」的自定义模型（智能体配置页添加的）；
//  2. 没有则回退到 .env 的 AIOPS_LLM_* 静态配置；
//  3. 都没有则返回 nil（纯规则引擎）。
func (s *Service) resolveAnalyzer(ctx context.Context) (*LLMAnalyzer, string) {
	if s.agents != nil {
		m, err := s.agents.ActiveModel(ctx)
		if err != nil {
			s.log.Warn("AIOps 读取自定义模型失败，回退到 .env 配置", "reason", err)
		} else if m != nil {
			analyzer, err := NewLLMAnalyzerFromModel(m.Name, m.BaseURL, m.APIKey, m.Model, m.Timeout)
			if err != nil {
				s.log.Warn("AIOps 构建自定义模型 analyzer 失败，回退到 .env 配置", "reason", err)
			} else if analyzer != nil {
				return analyzer, m.Model
			}
		}
	}
	return s.llm, s.cfg.LLMModel
}

func (s *Service) List(ctx context.Context, f Filter) ([]Finding, int, error) {
	return s.repo.List(ctx, f)
}

func (s *Service) Stats(ctx context.Context) (map[string]int, error) {
	return s.repo.Stats(ctx)
}

func (s *Service) Rules() Thresholds { return s.engine.Rules() }

func (s *Service) LastRun() *RunResult { return s.lastRun }

func (s *Service) SetStatus(ctx context.Context, id, status string, actor identity.User) (Finding, error) {
	switch status {
	case StatusOpen, StatusAcked, StatusResolved:
	default:
		return Finding{}, apperr.Validation("状态只能是 open / acknowledged / resolved", nil)
	}
	if err := s.repo.SetStatus(ctx, id, status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Finding{}, apperr.NotFound("发现项")
		}
		return Finding{}, err
	}
	s.record(ctx, actor, "aiops.finding.status", id, status)
	items, _, err := s.repo.List(ctx, Filter{Limit: 200})
	if err != nil {
		return Finding{}, err
	}
	for _, item := range items {
		if item.ID == id {
			return item, nil
		}
	}
	return Finding{}, apperr.NotFound("发现项")
}

// Run 执行一次完整巡检：采信号 → 规则判定 → 可选 LLM 增强 → 落库 → 收敛消失的告警。
//
// 幂等性由 fingerprint 保证：同一问题反复巡检只更新数值与时间，不会刷出一堆重复卡片。
func (s *Service) Run(ctx context.Context, useLLM bool) (RunResult, error) {
	start := time.Now()

	analyzer, llmModel := s.resolveAnalyzer(ctx)
	engineName := "规则引擎"
	if useLLM && analyzer != nil {
		engineName = "规则引擎 + LLM"
	}

	sig, err := s.repo.Signals(ctx)
	if err != nil {
		return RunResult{}, err
	}
	findings, warnings, err := s.engine.Evaluate(ctx, sig)
	if err != nil {
		return RunResult{}, err
	}

	if useLLM && analyzer != nil {
		verdicts, llmErr := analyzer.Analyze(ctx, findings)
		if llmErr != nil {
			warnings = append(warnings, "LLM 分析失败，已保留规则引擎结论："+llmErr.Error())
			s.log.Warn("AIOps LLM 分析失败", "reason", llmErr)
		} else {
			for i := range findings {
				if v, ok := verdicts[findings[i].Fingerprint]; ok {
					if v.Analysis != "" {
						findings[i].Analysis = v.Analysis
					}
					if v.Suggestion != "" {
						findings[i].Suggestion = v.Suggestion
					}
				}
			}
		}
	}

	existing, err := s.repo.OpenFingerprints(ctx)
	if err != nil {
		return RunResult{}, err
	}
	newCount := 0
	for _, item := range findings {
		isNew := false
		if _, ok := existing[item.Fingerprint]; !ok {
			newCount++
			isNew = true
		}
		if err := s.repo.Upsert(ctx, item); err != nil {
			return RunResult{}, err
		}
		// 新增告警触发通知：只有首次出现的 fingerprint 才推送，避免重复轰炸。
		if isNew && s.notifier != nil {
			s.notifier.SendEvent(ctx, Event{
				Title:      item.Title,
				Severity:   item.Severity,
				Target:     item.Target,
				Evidence:   item.Evidence,
				Suggestion: item.Suggestion,
			})
		}
	}
	seen := map[string]bool{}
	for _, item := range findings {
		seen[item.Fingerprint] = true
	}
	resolved, err := s.repo.ResolveMissing(ctx, seen)
	if err != nil {
		return RunResult{}, err
	}

	result := RunResult{
		Engine: engineName, Scanned: len(findings), NewCount: newCount,
		Resolved: resolved, DurationMS: time.Since(start).Milliseconds(),
		Warnings: warnings, Findings: findings, Rules: s.engine.Rules(),
		LLMEnabled: analyzer != nil, LLMModel: llmModel,
		LastRunAt: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	if !result.LLMEnabled {
		result.LLMModel = ""
	}
	s.lastRun = &result
	return result, nil
}

// AnalyzeOne 对单条发现项补一次 LLM 分析，结果直接写回该行。
func (s *Service) AnalyzeOne(ctx context.Context, id string, actor identity.User) (Finding, error) {
	analyzer, _ := s.resolveAnalyzer(ctx)
	if analyzer == nil {
		return Finding{}, apperr.StateInvalid("未配置自定义模型，也未配置 AIOPS_LLM_BASE_URL / AIOPS_LLM_API_KEY，当前仅提供规则引擎分析")
	}
	items, _, err := s.repo.List(ctx, Filter{Limit: 200})
	if err != nil {
		return Finding{}, err
	}
	var target *Finding
	for i := range items {
		if items[i].ID == id {
			target = &items[i]
			break
		}
	}
	if target == nil {
		return Finding{}, apperr.NotFound("发现项")
	}
	verdicts, err := analyzer.Analyze(ctx, []Finding{*target})
	if err != nil {
		return Finding{}, apperr.Upstream("LLM 分析失败", err)
	}
	v, ok := verdicts[target.Fingerprint]
	if !ok {
		return Finding{}, apperr.Upstream("LLM 未返回该条的分析结论", nil)
	}
	if err := s.repo.SaveAnalysis(ctx, id, v.Analysis, v.Suggestion); err != nil {
		return Finding{}, err
	}
	s.record(ctx, actor, "aiops.finding.analyze", id, target.Title)
	target.Analysis, target.Suggestion = v.Analysis, v.Suggestion
	return *target, nil
}

func (s *Service) record(ctx context.Context, actor identity.User, action, targetID, detail string) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Record(ctx, audit.Entry{
		ActorID: actor.ID, ActorName: actor.Name, Action: action,
		TargetType: "aiops", TargetID: targetID, Detail: detail,
	})
}

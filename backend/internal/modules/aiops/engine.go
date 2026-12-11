package aiops

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/clock"
)

// HostSignal 是主机水位信号，由组装层从 hosts 模块适配注入。
type HostSignal struct {
	Name    string
	IP      string
	Status  string
	CPUPct  float64
	MemPct  float64
	DiskPct float64
	HasData bool
	// ProbeFailed 表示最近一次 SSH 探测失败。即便 status 还写着 online，
	// 只要最近探测失败，也说明这台主机实际上已经失联了。
	ProbeFailed bool
}

// ClusterIssue 是 K8s 侧已经判定好的异常，避免在 aiops 里重新实现 K8s 判定逻辑。
type ClusterIssue struct {
	Cluster  string
	Kind     string
	Target   string
	Severity string
	Message  string
}

type SignalsProvider struct {
	Hosts    func(ctx context.Context) ([]HostSignal, error)
	Clusters func(ctx context.Context) ([]ClusterIssue, error)
}

// Thresholds 集中放阈值。规则引擎的可解释性来自「阈值可见、可改」，
// 而不是藏在 if 里的魔法数字，前端 /api/aiops/rules 会原样返回给界面展示。
type Thresholds struct {
	CPUWarning         float64 `json:"cpuWarning"`
	CPUCritical        float64 `json:"cpuCritical"`
	MemWarning         float64 `json:"memWarning"`
	MemCritical        float64 `json:"memCritical"`
	DiskWarning        float64 `json:"diskWarning"`
	DiskCritical       float64 `json:"diskCritical"`
	FailureRateWarning float64 `json:"failureRateWarning"`
	StaleApprovals     int     `json:"staleApprovals"`
}

var DefaultThresholds = Thresholds{
	CPUWarning: 75, CPUCritical: 90,
	MemWarning: 85, MemCritical: 95,
	DiskWarning: 85, DiskCritical: 95,
	FailureRateWarning: 0.3,
	StaleApprovals:     3,
}

type Engine struct {
	thresholds Thresholds
	provider   SignalsProvider
}

func NewEngine(provider SignalsProvider) *Engine {
	return &Engine{thresholds: DefaultThresholds, provider: provider}
}

func (e *Engine) Rules() Thresholds { return e.thresholds }

// Evaluate 生成本轮全部发现项。只做判定与文案，不碰数据库。
func (e *Engine) Evaluate(ctx context.Context, sig Signals) ([]Finding, []string, error) {
	now := clock.Now()
	warnings := []string{}
	out := []Finding{}

	add := func(severity, category, target, metric string, value, threshold float64, title, evidence, suggestion string) {
		out = append(out, Finding{
			ID:          uuid.NewString(),
			Fingerprint: fingerprint(category, target, metric),
			Title:       title, Severity: severity, Category: category, Target: target,
			Metric: metric, Value: value, Threshold: threshold,
			Evidence:   evidence,
			Analysis:   "规则引擎：" + evidence + "。该结论由阈值规则直接判定，未使用大模型推断。",
			Suggestion: suggestion, Status: StatusOpen, DetectedAt: now, UpdatedAt: now,
		})
	}

	// ── 主机水位 ────────────────────────────────────────────
	if e.provider.Hosts != nil {
		hosts, err := e.provider.Hosts(ctx)
		if err != nil {
			warnings = append(warnings, "主机水位读取失败："+err.Error())
		} else {
			for _, h := range hosts {
				if h.Status == "offline" {
					add("critical", "host", h.Name, "status", 1, 1,
						"主机离线："+h.Name,
						fmt.Sprintf("%s (%s) 状态为 offline", h.Name, h.IP),
						"检查主机电源/网络与 SSH 可达性，确认后到主机管理页执行连通性测试")
					continue
				}
				if h.ProbeFailed {
					// status 仍为 online 但最近探测失败：真实失联，按离线告警。
					add("critical", "host", h.Name, "status", 1, 1,
						"主机探测失败："+h.Name,
						fmt.Sprintf("%s (%s) 状态显示在线，但最近一次 SSH 探测失败", h.Name, h.IP),
						"检查网络策略/防火墙与 SSH 服务，确认后到主机管理页重新探测")
					continue
				}
				if !h.HasData {
					continue // 没有采集到数据不代表异常，不能凭空告警
				}
				check := func(metric string, value, warn, crit float64, unit, action string) {
					severity, threshold := "", 0.0
					if value >= crit {
						severity, threshold = "critical", crit
					} else if value >= warn {
						severity, threshold = "warning", warn
					}
					if severity == "" {
						return
					}
					add(severity, "host", h.Name, metric, value, threshold,
						fmt.Sprintf("%s %s 达到 %.1f%s", h.Name, metricLabel(metric), value, unit),
						fmt.Sprintf("%s (%s) 当前 %s = %.1f%s，阈值 %s %.0f%s", h.Name, h.IP,
							metricLabel(metric), value, unit, severity, threshold, unit),
						action)
				}
				check("cpu", h.CPUPct, e.thresholds.CPUWarning, e.thresholds.CPUCritical, "%",
					"用 top/htop 定位高 CPU 进程，检查是否有异常任务或流量突增；必要时扩容或限流")
				check("mem", h.MemPct, e.thresholds.MemWarning, e.thresholds.MemCritical, "%",
					"检查内存泄漏与缓存占用，确认 swap 使用情况；长期高水位建议扩容内存")
				check("disk", h.DiskPct, e.thresholds.DiskWarning, e.thresholds.DiskCritical, "%",
					"清理日志与旧版本制品，检查 /var/log 和大文件；必要时挂载新盘或扩容")
			}
		}
	}

	// ── 发布健康度 ──────────────────────────────────────────
	if sig.TotalReleases24h > 0 {
		rate := float64(sig.FailedReleases24h) / float64(sig.TotalReleases24h)
		if rate >= e.thresholds.FailureRateWarning {
			severity := "warning"
			if rate >= 0.6 {
				severity = "critical"
			}
			add(severity, "release", "近 24h 发布", "failureRate", rate*100, e.thresholds.FailureRateWarning*100,
				fmt.Sprintf("发布失败率偏高：%.0f%%", rate*100),
				fmt.Sprintf("近 24 小时共 %d 次发布，其中 %d 次失败", sig.TotalReleases24h, sig.FailedReleases24h),
				"打开失败发布单查看流水线日志，重点检查 Jenkins 构建与配置下发两步；若集中在同一服务，先回滚该服务")
		}
	}
	if sig.StaleApprovals >= e.thresholds.StaleApprovals {
		add("info", "release", "审批队列", "staleApprovals", float64(sig.StaleApprovals),
			float64(e.thresholds.StaleApprovals),
			fmt.Sprintf("有 %d 个待审批发布单积压", sig.StaleApprovals),
			fmt.Sprintf("审批队列中仍有 %d 个 pending 发布单", sig.StaleApprovals),
			"通知审批人处理，或检查是否存在已废弃但未取消的发布单")
	}

	// ── 外部依赖可用性 ──────────────────────────────────────
	for _, name := range sig.FailedDatasources {
		add("warning", "monitoring", name, "datasourceProbe", 1, 1,
			"Prometheus 数据源不可用："+name,
			"最近一次连通性测试失败，大屏上该数据源的面板将无法显示数据",
			"检查地址、网络与 Token；到自定义监控页执行「测试连接」查看具体错误")
	}
	for _, name := range sig.FailedClusters {
		add("warning", "k8s", name, "clusterProbe", 1, 1,
			"K8s 集群连接失败："+name,
			"最近一次连通性测试失败，集群概览数据可能已过期",
			"确认 API Server 可达、ServiceAccount Token 未过期、RBAC 权限足够")
	}
	for _, name := range sig.OfflineHosts {
		// 与主机水位里的 offline 规则重叠时靠 fingerprint 去重。
		add("critical", "host", name, "status", 1, 1,
			"主机离线："+name, name+" 状态为 offline",
			"检查主机电源/网络与 SSH 可达性，确认后到主机管理页执行连通性测试")
	}

	// ── K8s 异常 ────────────────────────────────────────────
	if e.provider.Clusters != nil {
		issues, err := e.provider.Clusters(ctx)
		if err != nil {
			warnings = append(warnings, "K8s 巡检失败："+err.Error())
		} else {
			for _, issue := range issues {
				severity := issue.Severity
				if severity == "" {
					severity = "warning"
				}
				add(severity, "k8s", issue.Target, issue.Kind, 1, 1,
					fmt.Sprintf("[%s] %s", issue.Cluster, issue.Message),
					issue.Message,
					"在 K8s 集群页查看 Pod 事件与容器日志，确认镜像、资源配额与就绪探针配置")
			}
		}
	}

	// 同一 fingerprint 只保留一条（例如 offline 主机在两个来源都出现）。
	seen := map[string]bool{}
	dedup := make([]Finding, 0, len(out))
	for _, item := range out {
		if seen[item.Fingerprint] {
			continue
		}
		seen[item.Fingerprint] = true
		dedup = append(dedup, item)
	}
	return dedup, warnings, nil
}

func fingerprint(category, target, metric string) string {
	return strings.ToLower(category + "|" + target + "|" + metric)
}

func metricLabel(metric string) string {
	switch metric {
	case "cpu":
		return "CPU 使用率"
	case "mem":
		return "内存使用率"
	case "disk":
		return "磁盘使用率"
	}
	return metric
}

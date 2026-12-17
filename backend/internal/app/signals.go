package app

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/modules/aiops"
	"github.com/pcxx/ops-platform/internal/modules/hosts"
	"github.com/pcxx/ops-platform/internal/modules/monitoring"
	"github.com/pcxx/ops-platform/internal/modules/settings"
	"github.com/pcxx/ops-platform/internal/notify"
)

// ── 跨模块信号适配 ──────────────────────────────────────────
// 这些函数把 hosts / k8s / docker 的领域视图翻译成 monitoring / aiops 需要的最小结构。
// 放在组装根而不是各自模块里，是为了保证依赖方向始终单向：
// 高层模块只认识自己定义的快照结构，不 import 底层模块。

func (a *App) hostSignals(ctx context.Context) ([]monitoring.HostSnapshot, error) {
	overview, err := a.hostService.Overview(ctx, hosts.Filter{})
	if err != nil {
		return nil, err
	}
	out := make([]monitoring.HostSnapshot, 0, len(overview.Items))
	for _, h := range overview.Items {
		item := monitoring.HostSnapshot{
			Name: h.Name, IP: h.IP, Env: h.Env, Status: h.Status, HasData: h.Metrics != nil,
		}
		if h.Metrics != nil {
			item.CPUPct = h.Metrics.CPUPct
			item.MemPct = h.Metrics.MemPct
			item.DiskPct = h.Metrics.DiskPct
		}
		out = append(out, item)
	}
	return out, nil
}

func (a *App) hostSnapshots(ctx context.Context) ([]monitoring.HostSnapshot, error) {
	return a.hostSignals(ctx)
}

// hostServiceInventory 汇总「每台主机上部署了哪些服务」：
// Docker 主机取运行中的容器；K8s 节点按 Pod 聚合。
func (a *App) hostServiceInventory(ctx context.Context) ([]aiops.HostService, error) {
	out := []aiops.HostService{}
	seen := map[string]bool{}
	if a.dockerSvc != nil {
		if hosts, err := a.dockerSvc.List(ctx); err == nil {
			for _, h := range hosts {
				cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
				containers, err := a.dockerSvc.Containers(cctx, h.ID)
				cancel()
				if err != nil {
					continue
				}
				names := make([]string, 0, len(containers))
				for _, c := range containers {
					if c.State == "running" {
						names = append(names, c.Name)
					}
				}
				if len(names) == 0 {
					continue
				}
				key := "docker/" + h.Name
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, aiops.HostService{Host: h.Name, IP: h.IPAddress, Source: "docker", Services: names})
			}
		}
	}
	if a.k8sSvc != nil {
		if clusters, err := a.k8sSvc.List(ctx); err == nil {
			for _, cl := range clusters {
				if !cl.Enabled {
					continue
				}
				cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
				summary, err := a.k8sSvc.Summary(cctx, cl.ID, "")
				cancel()
				if err != nil {
					continue
				}
				ips := map[string]string{}
				for _, n := range summary.Nodes {
					ips[n.Name] = n.InternalIP
				}
				byNode := map[string][]string{}
				for _, p := range summary.Pods {
					if p.Node == "" {
						continue
					}
					byNode[p.Node] = append(byNode[p.Node], p.Namespace+"/"+p.Name)
				}
				for node, list := range byNode {
					key := "k8s/" + node
					if seen[key] {
						continue
					}
					seen[key] = true
					out = append(out, aiops.HostService{Host: node, IP: ips[node], Source: "k8s/" + cl.Name, Services: list})
				}
			}
		}
	}
	return out, nil
}

// clusterIssues 巡检所有启用集群，把不可用的工作负载 / 异常 Pod / 未就绪节点
// 收敛成 aiops 能直接展示的发现项。
func (a *App) clusterIssues(ctx context.Context) ([]aiops.ClusterIssue, error) {
	clusters, err := a.k8sSvc.List(ctx)
	if err != nil {
		return nil, err
	}
	out := []aiops.ClusterIssue{}
	for _, c := range clusters {
		if !c.Enabled {
			continue
		}
		clusterCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		summary, err := a.k8sSvc.Summary(clusterCtx, c.ID, "")
		cancel()
		if err != nil {
			continue
		}
		for _, n := range summary.Nodes {
			if n.Status != "Ready" {
				out = append(out, aiops.ClusterIssue{
					Cluster: c.Name, Kind: "nodeNotReady", Target: c.Name + "/" + n.Name,
					Severity: "critical", Message: fmt.Sprintf("节点 %s 状态为 %s", n.Name, n.Status),
				})
			}
		}
		for _, d := range summary.Deployments {
			if d.Status == "Unavailable" || (d.Replicas > 0 && d.ReadyReplicas < d.Replicas) {
				out = append(out, aiops.ClusterIssue{
					Cluster: c.Name, Kind: "deploymentUnavailable",
					Target:   fmt.Sprintf("%s/%s/%s", c.Name, d.Namespace, d.Name),
					Severity: "warning",
					Message:  fmt.Sprintf("Deployment %s/%s 就绪 %d/%d", d.Namespace, d.Name, d.ReadyReplicas, d.Replicas),
				})
			}
		}
		for _, p := range summary.Pods {
			if p.Phase == "Failed" || p.Phase == "CrashLoopBackOff" || p.Phase == "Pending" || p.Restarts >= 5 {
				out = append(out, aiops.ClusterIssue{
					Cluster: c.Name, Kind: "podAbnormal",
					Target:   fmt.Sprintf("%s/%s/%s", c.Name, p.Namespace, p.Name),
					Severity: "warning",
					Message:  fmt.Sprintf("Pod %s/%s 状态 %s，重启 %d 次", p.Namespace, p.Name, p.Phase, p.Restarts),
				})
			}
		}
	}
	return out, nil
}

// aiopsNotifyAdapter 把 notify.Notifier 适配成 aiops.Notifier 接口，
// 让巡检引擎只依赖一个窄接口，不感知具体通知渠道。
type aiopsNotifyAdapter struct{ n *notify.Notifier }

func (a aiopsNotifyAdapter) SendEvent(ctx context.Context, ev aiops.Event) {
	a.n.Send(ctx, notify.Event{
		Title:      ev.Title,
		Severity:   ev.Severity,
		Target:     ev.Target,
		Evidence:   ev.Evidence,
		Suggestion: ev.Suggestion,
	})
}

func (a aiopsNotifyAdapter) SendReport(ctx context.Context, rep aiops.Report) {
	events := make([]notify.Event, 0, len(rep.Findings))
	for _, ev := range rep.Findings {
		events = append(events, notify.Event{
			Title: ev.Title, Severity: ev.Severity, Target: ev.Target,
			Evidence: ev.Evidence, Suggestion: ev.Suggestion,
		})
	}
	a.n.SendReport(ctx, notify.Report{
		GeneratedAt: rep.GeneratedAt, Engine: rep.Engine, Scanned: rep.Scanned,
		NewCount: rep.NewCount, Resolved: rep.Resolved, DurationMS: rep.DurationMS,
		Findings: events,
	})
}

// startAIOpsScheduler 按「通知设置 → 自动巡检」里的间隔执行巡检。
// 默认 5 分钟、默认开启；间隔为 0 时关闭。每 30 秒重新读一次配置，修改无需重启。
func (a *App) startAIOpsScheduler() {
	ctx, cancel := context.WithCancel(context.Background())
	a.aiopsCancel = cancel
	a.aiopsDone = make(chan struct{})

	go func() {
		defer close(a.aiopsDone)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		last := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}

			minutes := a.aiopsScanIntervalMinutes()
			interval := time.Duration(minutes) * time.Minute
			if minutes <= 0 || time.Since(last) < interval {
				continue
			}
			// 挂到可取消的父 ctx 上：Close 时正在跑的巡检会立刻中断。
			runCtx, cancelRun := context.WithTimeout(ctx, 3*time.Minute)
			// 多副本选主：通过 MySQL 命名锁互斥，防止多个副本同时巡检并重复推告警。
			release, locked, lockErr := a.db.TryAdvisoryLock(runCtx, "ops_platform_aiops_scan")
			if lockErr != nil {
				cancelRun()
				if ctx.Err() == nil {
					a.log.Warn("AIOps 自动巡检获取分布式锁失败", "reason", lockErr)
				}
				continue
			}
			if !locked {
				cancelRun()
				continue
			}
			// 拿到锁后再核对最近一次全集群巡检时间，避免不同副本错峰重复跑。
			if a.aiopsRecentlyRan(runCtx, interval) {
				release()
				cancelRun()
				last = time.Now()
				continue
			}
			last = time.Now()
			res, err := a.aiopsSvc.Run(runCtx, false, nil)
			release()
			cancelRun()
			if err != nil {
				if ctx.Err() == nil {
					a.log.Warn("AIOps 自动巡检失败", "reason", err)
				}
				continue
			}
			if res.NewCount > 0 || res.Resolved > 0 {
				a.log.Info("AIOps 自动巡检完成", "new", res.NewCount, "resolved", res.Resolved)
			}
		}
	}()
}

// aiopsRecentlyRan 检查是否已有其它副本在当前周期内完成过巡检。
func (a *App) aiopsRecentlyRan(ctx context.Context, interval time.Duration) bool {
	var raw sql.NullString
	if err := a.db.QueryRowContext(ctx, `SELECT MAX(run_at) FROM aiops_runs`).Scan(&raw); err != nil || !raw.Valid || raw.String == "" {
		return false
	}
	t, err := clock.Parse(raw.String)
	if err != nil {
		return false
	}
	// 留 15 秒缓冲，避免时钟微差或 ticker 边界导致跳过整轮。
	return time.Since(t) < interval-15*time.Second
}

// aiopsScanIntervalMinutes 从全局设置读取自动巡检间隔（分钟）；缺省 5 分钟。
func (a *App) aiopsScanIntervalMinutes() int {
	view, err := a.settingsSvc.Get(context.Background())
	if err != nil {
		return 5
	}
	enabled := true
	minutes := 5
	for _, g := range view.Groups {
		for _, f := range g.Fields {
			switch f.Key {
			case settings.KeyAIOpsAutoEnabled:
				enabled = strings.EqualFold(strings.TrimSpace(f.Value), "true")
			case settings.KeyAIOpsScanInterval:
				if n, err := strconv.Atoi(strings.TrimSpace(f.Value)); err == nil && n > 0 {
					minutes = n
				}
			}
		}
	}
	if !enabled {
		return 0
	}
	return minutes
}

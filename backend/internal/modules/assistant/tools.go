package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/modules/docker"
	"github.com/pcxx/ops-platform/internal/modules/hosts"
	"github.com/pcxx/ops-platform/internal/modules/releases"
)

// tool 是一个可被模型调用的只读查询。
type tool struct {
	Name        string
	Description string
	Parameters  map[string]any
	Run         func(ctx context.Context, args json.RawMessage) (string, error)
}

func buildTools(s *Service) map[string]tool {
	tools := map[string]tool{}

	tools["platform_overview"] = tool{
		Name:        "platform_overview",
		Description: "平台总览：主机总数与在线/离线数量、CPU/内存平均使用率、发布统计、待审批数量、K8s 集群数量、Docker 环境数量。用户问「平台现在什么情况」「有多少主机」时优先调用。",
		Parameters:  objectSchema(map[string]any{}),
		Run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			hostOverview, err := s.hosts.OverviewCached(ctx, hosts.Filter{})
			if err != nil {
				return "", fmt.Errorf("读取主机概览失败: %w", err)
			}
			releaseStats, err := s.releases.Stats(ctx)
			if err != nil {
				return "", fmt.Errorf("读取发布统计失败: %w", err)
			}
			pending, err := s.approvals.PendingCount(ctx)
			if err != nil {
				pending = 0
			}
			clusters, _ := s.k8s.List(ctx)
			envs, _ := s.docker.List(ctx)

			clusterNames := make([]map[string]any, 0, len(clusters))
			for _, c := range clusters {
				clusterNames = append(clusterNames, map[string]any{
					"name": c.Name, "status": c.LastStatus, "description": c.Description,
				})
			}
			payload := map[string]any{
				"hosts":                hostOverview.Summary,
				"metricsSource":        hostOverview.MetricsSource,
				"releases":             releaseStats,
				"pendingApprovals":     pending,
				"k8sClusterCount":      len(clusters),
				"k8sClusters":          clusterNames,
				"dockerEnvironmentNum": len(envs),
			}
			return marshal(payload)
		},
	}

	tools["list_hosts"] = tool{
		Name:        "list_hosts",
		Description: "查询主机列表，返回名称、IP、环境、分组、在线状态、CPU/内存/磁盘使用率。可按环境、状态、关键字过滤；用户问「哪些主机在线」「生产环境主机」时使用。",
		Parameters: objectSchema(map[string]any{
			"env":     stringSchema("环境，例如 prod / staging / test"),
			"status":  stringSchema("状态：online / offline / degraded"),
			"keyword": stringSchema("按名称、IP 或分组模糊匹配"),
			"limit":   integerSchema("最多返回多少台，默认 30，最大 100"),
		}),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Env     string `json:"env"`
				Status  string `json:"status"`
				Keyword string `json:"keyword"`
				Limit   int    `json:"limit"`
			}
			decodeArgs(args, &in)
			limit := clamp(in.Limit, 30, 100)

			overview, err := s.hosts.OverviewCached(ctx, hosts.Filter{Env: in.Env, Status: in.Status, Keyword: in.Keyword})
			if err != nil {
				return "", fmt.Errorf("读取主机列表失败: %w", err)
			}
			items := make([]map[string]any, 0, len(overview.Items))
			for _, host := range overview.Items {
				if len(items) >= limit {
					break
				}
				entry := map[string]any{
					"name": host.Name, "ip": host.IP, "env": host.Env, "group": host.Group,
					"status": host.Status, "os": host.OS, "cpuCores": host.CPUCores, "memMb": host.MemMB,
				}
				if host.Metrics != nil {
					entry["cpuPct"] = round1(host.Metrics.CPUPct)
					entry["memPct"] = round1(host.Metrics.MemPct)
					entry["diskPct"] = round1(host.Metrics.DiskPct)
					entry["load1"] = round1(host.Metrics.Load1)
				}
				items = append(items, entry)
			}
			return marshal(map[string]any{
				"summary":       overview.Summary,
				"metricsSource": overview.MetricsSource,
				"count":         len(items),
				"items":         items,
			})
		},
	}

	tools["host_detail"] = tool{
		Name:        "host_detail",
		Description: "查询单台主机的详情与实时指标（CPU、内存、磁盘、负载、网络、运行时长）。用户问「某台主机 CPU/内存怎么样」时使用。",
		Parameters: objectSchema(map[string]any{
			"name": stringSchema("主机名称或 IP"),
		}, "name"),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Name string `json:"name"`
			}
			decodeArgs(args, &in)
			target := strings.TrimSpace(in.Name)
			if target == "" {
				return "", fmt.Errorf("请提供主机名称或 IP")
			}

			overview, err := s.hosts.OverviewCached(ctx, hosts.Filter{})
			if err != nil {
				return "", fmt.Errorf("读取主机列表失败: %w", err)
			}
			for _, host := range overview.Items {
				if !strings.EqualFold(host.Name, target) && host.IP != target {
					continue
				}
				payload := map[string]any{
					"name": host.Name, "ip": host.IP, "env": host.Env, "group": host.Group,
					"status": host.Status, "os": host.OS, "cpuCores": host.CPUCores, "memMb": host.MemMB,
					"agentVersion": host.AgentVersion, "lastSeen": host.LastSeen,
				}
				if host.Metrics != nil {
					payload["metrics"] = map[string]any{
						"cpuPct": round1(host.Metrics.CPUPct), "memPct": round1(host.Metrics.MemPct),
						"diskPct": round1(host.Metrics.DiskPct), "load1": round1(host.Metrics.Load1),
						"netInMbps": round1(host.Metrics.NetInMbps), "netOutMbps": round1(host.Metrics.NetOutMbps),
						"uptimeHours": host.Metrics.UptimeHours, "collectedAt": host.Metrics.CollectedAt,
					}
				} else {
					payload["metrics"] = nil
					payload["note"] = "该主机暂无实时指标（可能未配置凭据或采集失败）"
				}
				return marshal(payload)
			}
			return marshal(map[string]any{
				"error": fmt.Sprintf("未找到主机 %q", target),
				"hint":  "可以先用 list_hosts 查看当前纳管的主机名称",
			})
		},
	}

	tools["list_services"] = tool{
		Name:        "list_services",
		Description: "查询服务目录：服务名称、ID、部署方式、代码仓库与已配置的环境目标。用户要做发布、回滚时必须先调用它拿到 serviceId，不要凭印象编造 ID。",
		Parameters: objectSchema(map[string]any{
			"keyword": stringSchema("按名称、key 或仓库地址模糊匹配"),
			"limit":   integerSchema("最多返回多少个服务，默认 30，最大 100"),
		}),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Keyword string `json:"keyword"`
				Limit   int    `json:"limit"`
			}
			decodeArgs(args, &in)
			limit := clamp(in.Limit, 30, 100)

			if s.catalog == nil {
				return "", fmt.Errorf("服务目录不可用")
			}
			list, err := s.catalog.List(ctx)
			if err != nil {
				return "", fmt.Errorf("读取服务目录失败: %w", err)
			}
			keyword := strings.ToLower(strings.TrimSpace(in.Keyword))
			items := make([]map[string]any, 0, len(list))
			for _, svc := range list {
				if len(items) >= limit {
					break
				}
				if keyword != "" {
					haystack := strings.ToLower(svc.Name + " " + svc.Key + " " + svc.RepoURL)
					if !strings.Contains(haystack, keyword) {
						continue
					}
				}
				envs := make([]string, 0, len(svc.Targets))
				for _, target := range svc.Targets {
					envs = append(envs, target.Env)
				}
				items = append(items, map[string]any{
					"id": svc.ID, "name": svc.Name, "key": svc.Key,
					"deployMode": svc.DeployMode, "runtime": svc.Runtime,
					"repoUrl": svc.RepoURL, "defaultBranch": svc.DefaultBranch,
					"targetEnvs": envs,
				})
			}
			return marshal(map[string]any{"count": len(items), "items": items})
		},
	}

	tools["list_recent_releases"] = tool{
		Name:        "list_recent_releases",
		Description: "查询最近的发布单（服务、环境、版本、状态、发起人、时间），可按状态过滤。用户问「最近发布情况」「有没有失败的发布」时使用。",
		Parameters: objectSchema(map[string]any{
			"limit":  integerSchema("返回条数，默认 10，最大 50"),
			"status": stringSchema("状态过滤，例如 success / failed / running / pending"),
			"env":    stringSchema("环境过滤，例如 prod"),
		}),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Limit  int    `json:"limit"`
				Status string `json:"status"`
				Env    string `json:"env"`
			}
			decodeArgs(args, &in)
			limit := clamp(in.Limit, 10, 50)

			rows, err := s.releases.List(ctx, releases.Filter{Status: in.Status, Env: in.Env, Limit: limit})
			if err != nil {
				return "", fmt.Errorf("读取发布列表失败: %w", err)
			}
			items := make([]map[string]any, 0, len(rows))
			for i, row := range rows {
				if i >= limit {
					break
				}
				items = append(items, map[string]any{
					"id": row.ID, "service": row.ServiceName, "env": row.Env, "version": row.Version,
					"status": row.Status, "requestedBy": row.RequestedByName,
					"createdAt": row.CreatedAt, "finishedAt": row.FinishedAt,
				})
			}
			return marshal(map[string]any{"count": len(items), "items": items})
		},
	}

	tools["list_pending_approvals"] = tool{
		Name:        "list_pending_approvals",
		Description: "查询待审批的发布单（服务、环境、版本、发起人、当前审批级）。用户问「有多少待审批」「谁的单子在等」时使用。",
		Parameters:  objectSchema(map[string]any{}),
		Run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			result, err := s.approvals.List(ctx, "pending")
			if err != nil {
				return "", fmt.Errorf("读取待审批列表失败: %w", err)
			}
			items := make([]map[string]any, 0, len(result.Items))
			for _, item := range result.Items {
				items = append(items, map[string]any{
					"service": item.ServiceName, "env": item.Env, "version": item.Version,
					"requestedBy": item.RequestedByName, "createdAt": item.CreatedAt,
					"level": item.LevelName, "seq": item.Seq, "total": item.Total,
				})
			}
			return marshal(map[string]any{"pendingCount": result.PendingCount, "items": items})
		},
	}

	tools["list_k8s_clusters"] = tool{
		Name:        "list_k8s_clusters",
		Description: "查询已纳管的 K8s 集群（名称、API Server、连接状态、描述、默认命名空间）。",
		Parameters:  objectSchema(map[string]any{}),
		Run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			clusters, err := s.k8s.List(ctx)
			if err != nil {
				return "", fmt.Errorf("读取 K8s 集群失败: %w", err)
			}
			items := make([]map[string]any, 0, len(clusters))
			for _, c := range clusters {
				items = append(items, map[string]any{
					"name": c.Name, "apiServer": c.APIServer, "status": c.LastStatus,
					"description": c.Description, "defaultNamespace": c.DefaultNamespace,
					"enabled": c.Enabled, "lastError": c.LastError,
				})
			}
			return marshal(map[string]any{"count": len(items), "items": items})
		},
	}

	tools["k8s_cluster_summary"] = tool{
		Name:        "k8s_cluster_summary",
		Description: "查询某个 K8s 集群的节点、Pod、工作负载、命名空间概况与告警。用户问「集群节点是否正常」「有多少 Pod」时使用。",
		Parameters: objectSchema(map[string]any{
			"cluster":   stringSchema("集群名称或 ID，可先用 list_k8s_clusters 查询"),
			"namespace": stringSchema("命名空间，留空表示全部"),
		}, "cluster"),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Cluster   string `json:"cluster"`
				Namespace string `json:"namespace"`
			}
			decodeArgs(args, &in)
			target := strings.TrimSpace(in.Cluster)
			if target == "" {
				return "", fmt.Errorf("请提供集群名称")
			}
			clusters, err := s.k8s.List(ctx)
			if err != nil {
				return "", fmt.Errorf("读取 K8s 集群失败: %w", err)
			}
			clusterID := ""
			clusterName := ""
			for _, c := range clusters {
				if c.ID == target || strings.EqualFold(c.Name, target) {
					clusterID, clusterName = c.ID, c.Name
					break
				}
			}
			if clusterID == "" {
				return marshal(map[string]any{
					"error": fmt.Sprintf("未找到集群 %q", target),
					"hint":  "可调用 list_k8s_clusters 查看可用集群",
				})
			}

			summary, err := s.k8s.Summary(ctx, clusterID, in.Namespace)
			if err != nil {
				return "", fmt.Errorf("读取集群 %s 概况失败: %w", clusterName, err)
			}
			nodesReady := 0
			nodes := make([]map[string]any, 0, len(summary.Nodes))
			for _, n := range summary.Nodes {
				if n.Status == "Ready" {
					nodesReady++
				}
				nodes = append(nodes, map[string]any{
					"name": n.Name, "status": n.Status, "cpu": n.CPU, "memory": n.Memory,
					"internalIp": n.InternalIP, "version": n.Version, "unschedulable": n.Unschedulable,
				})
			}
			podsRunning := 0
			for _, p := range summary.Pods {
				if p.Phase == "Running" {
					podsRunning++
				}
			}
			deployReady := 0
			for _, d := range summary.Deployments {
				if d.Replicas > 0 && d.ReadyReplicas >= d.Replicas {
					deployReady++
				}
			}
			return marshal(map[string]any{
				"cluster":     clusterName,
				"namespace":   in.Namespace,
				"nodes":       map[string]any{"total": len(summary.Nodes), "ready": nodesReady, "items": nodes},
				"pods":        map[string]any{"total": len(summary.Pods), "running": podsRunning},
				"deployments": map[string]any{"total": len(summary.Deployments), "ready": deployReady},
				"namespaces":  len(summary.Namespaces),
				"warnings":    summary.Warnings,
				"generatedAt": summary.GeneratedAt,
			})
		},
	}

	tools["list_docker_environments"] = tool{
		Name:        "list_docker_environments",
		Description: "查询纳管的 Docker 环境（名称、IP、连接状态、Docker 版本、描述）。",
		Parameters:  objectSchema(map[string]any{}),
		Run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			envs, err := s.docker.List(ctx)
			if err != nil {
				return "", fmt.Errorf("读取 Docker 环境失败: %w", err)
			}
			items := make([]map[string]any, 0, len(envs))
			for _, env := range envs {
				items = append(items, map[string]any{
					"name": env.Name, "ip": env.IPAddress, "status": env.Status,
					"dockerVersion": env.DockerVersion, "description": env.Description,
					"lastError": env.LastError,
				})
			}
			return marshal(map[string]any{"count": len(items), "items": items})
		},
	}

	tools["docker_containers"] = tool{
		Name:        "docker_containers",
		Description: "查询 Docker 环境里的容器（名称、镜像、状态、端口）。用户问「容器挂了几个」「某环境跑着哪些容器」时使用。",
		Parameters: objectSchema(map[string]any{
			"environment": stringSchema("Docker 环境名称，留空则查询全部（最多 3 个环境）"),
			"state":       stringSchema("状态过滤，例如 running / exited"),
			"limit":       integerSchema("最多返回多少个容器，默认 30，最大 100"),
		}),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Environment string `json:"environment"`
				State       string `json:"state"`
				Limit       int    `json:"limit"`
			}
			decodeArgs(args, &in)
			limit := clamp(in.Limit, 30, 100)

			envs, err := s.docker.List(ctx)
			if err != nil {
				return "", fmt.Errorf("读取 Docker 环境失败: %w", err)
			}
			selected := make([]docker.HostView, 0, 3)
			for _, env := range envs {
				if in.Environment != "" && !strings.EqualFold(env.Name, in.Environment) && env.ID != in.Environment {
					continue
				}
				selected = append(selected, env)
				if len(selected) >= 3 {
					break
				}
			}
			if len(selected) == 0 {
				return marshal(map[string]any{
					"error": "未找到匹配的 Docker 环境",
					"hint":  "可调用 list_docker_environments 查看已纳管环境",
				})
			}

			containers := make([]map[string]any, 0, limit)
			failures := make([]map[string]any, 0)
			for _, env := range selected {
				if len(containers) >= limit {
					break
				}
				rows, listErr := s.docker.Containers(ctx, env.ID)
				if listErr != nil {
					failures = append(failures, map[string]any{"environment": env.Name, "error": listErr.Error()})
					continue
				}
				for _, row := range rows {
					if in.State != "" && !strings.EqualFold(row.State, in.State) {
						continue
					}
					if len(containers) >= limit {
						break
					}
					containers = append(containers, map[string]any{
						"environment": env.Name, "name": row.Name, "image": row.Image,
						"state": row.State, "status": row.Status, "ports": row.Ports,
					})
				}
			}
			return marshal(map[string]any{
				"count":    len(containers),
				"items":    containers,
				"failures": failures,
			})
		},
	}

	// ── 写工具：只生成待确认提案，不直接执行 ──────────────────

	tools["prepare_release"] = tool{
		Name:        "prepare_release",
		Description: "生成「提交发布单」提案（虚拟机部署的服务）。只生成待确认提案，用户点击确认后才会真正提交并进入审批。必须先用 list_services 拿到 serviceId 和环境名。",
		Parameters: objectSchema(map[string]any{
			"serviceId": stringSchema("服务 ID（来自 list_services）"),
			"env":       stringSchema("环境名，必须是该服务已配置的环境目标（如 dev / qas / prd）"),
			"version":   stringSchema("版本号，形如 v1.4.2；留空由平台按提交时间自动生成"),
			"branch":    stringSchema("代码分支，留空用服务默认分支"),
		}, "serviceId", "env"),
		Run: s.prepareRelease,
	}

	tools["prepare_quick_release"] = tool{
		Name:        "prepare_quick_release",
		Description: "生成「快速发布」提案：沿用该服务在该环境最近一次成功/终态的发布配置，只换版本。只生成待确认提案，用户确认后才会提交。",
		Parameters: objectSchema(map[string]any{
			"serviceId": stringSchema("服务 ID（来自 list_services）"),
			"env":       stringSchema("环境名（如 dev / qas / prd）"),
			"version":   stringSchema("版本号，留空沿用上次版本"),
		}, "serviceId", "env"),
		Run: s.prepareQuickRelease,
	}

	tools["prepare_rollback"] = tool{
		Name:        "prepare_rollback",
		Description: "生成「回滚」提案：把服务回滚到指定历史版本。只生成待确认提案；确认后立即下发执行（不走审批），必须向用户强调这一点。releaseId 来自 list_recent_releases。",
		Parameters: objectSchema(map[string]any{
			"releaseId": stringSchema("作为回滚基线的成功发布单 ID（来自 list_recent_releases）"),
			"version":   stringSchema("回滚目标版本号，留空表示回滚到该发布单的版本"),
		}, "releaseId"),
		Run: s.prepareRollback,
	}

	tools["prepare_cancel"] = tool{
		Name:        "prepare_cancel",
		Description: "生成「取消发布单」提案。只生成待确认提案，用户确认后才会取消。releaseId 来自 list_recent_releases。",
		Parameters: objectSchema(map[string]any{
			"releaseId": stringSchema("要取消的发布单 ID"),
		}, "releaseId"),
		Run: s.prepareCancel,
	}

	tools["prepare_retry"] = tool{
		Name:        "prepare_retry",
		Description: "生成「重试发布单」提案（仅失败或已取消的发布单）。只生成待确认提案，用户确认后才会重新执行。",
		Parameters: objectSchema(map[string]any{
			"releaseId": stringSchema("要重试的发布单 ID"),
		}, "releaseId"),
		Run: s.prepareRetry,
	}

	return tools
}

// ── JSON Schema 小工具 ──────────────────────────────────────

func objectSchema(properties map[string]any, required ...string) map[string]any {
	schema := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func stringSchema(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func integerSchema(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func decodeArgs(raw json.RawMessage, dst any) {
	if len(raw) == 0 {
		return
	}
	_ = json.Unmarshal(raw, dst)
}

func marshal(value any) (string, error) {
	buf, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return string(buf), nil
}

func clamp(value, fallback, max int) int {
	if value <= 0 {
		return fallback
	}
	if value > max {
		return max
	}
	return value
}

func round1(value float64) float64 {
	return float64(int(value*10+0.5)) / 10
}

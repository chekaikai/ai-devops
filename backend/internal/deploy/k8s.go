package deploy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/modules/k8s"
)

// KubeClient 是 K8s 部署器需要的最小能力，*k8s.Client 天然实现。
// 用接口而不是具体类型，是为了让发布编排不依赖 K8s REST 的实现细节。
type KubeClient interface {
	SetImage(ctx context.Context, kind, namespace, deployment, container, image string) (created bool, err error)
	ApplyManifest(ctx context.Context, namespace, manifest, image, container string) (created bool, err error)
	RolloutStatus(ctx context.Context, kind, namespace, deployment, container string) (k8s.RolloutStatus, error)
	// DiagnoseWorkload 返回 Pod 未就绪的直接原因，用于把排障信息写进发布日志。
	DiagnoseWorkload(ctx context.Context, kind, namespace, name string) (k8s.WorkloadDiagnosis, error)
	// ScaleWorkload 修改工作负载的期望副本数：服务被缩到 0 后，发布要能重新拉起。
	ScaleWorkload(ctx context.Context, kind, namespace, name string, replicas int) error
}

// ClusterResolver 按集群 ID 返回客户端与集群名。凭据解密发生在 k8s.Service 内。
type ClusterResolver func(ctx context.Context, clusterID string) (KubeClient, string, error)

type K8sDeployer struct {
	resolve ClusterResolver
}

func NewK8sDeployer(resolve ClusterResolver) *K8sDeployer {
	return &K8sDeployer{resolve: resolve}
}

func (d *K8sDeployer) Type() string { return TypeK8s }

// Apply 把 Deployment 的容器镜像更新到本次版本，等价于
// kubectl set image deployment/<name> <container>=<image>。
func (d *K8sDeployer) Apply(ctx context.Context, req Request, log func(string)) error {
	t := req.Target
	container := t.Container
	if container == "" {
		container = "<首个容器>"
	}
	log(dryPrefix(req) + fmt.Sprintf("K8s 目标：%s %s/%s container=%s",
		t.WorkloadKindOrDefault(), t.Namespace, t.Deployment, container))
	log(dryPrefix(req) + "目标镜像：" + req.Image)

	if req.DryRun {
		if strings.TrimSpace(t.Manifest) != "" {
			log("[预演] 工作负载不存在时将按表单 YAML 创建 " + t.WorkloadKindOrDefault())
		}
		log("[预演] 将 PATCH spec.template.spec.containers[].image，触发滚动更新")
		log("[预演] 未调用 K8s API，集群工作负载保持原样")
		return nil
	}
	if d.resolve == nil {
		return fmt.Errorf("K8s 集群解析器未配置，无法真实发布")
	}
	client, clusterName, err := d.resolve(ctx, t.ClusterID)
	if err != nil {
		return fmt.Errorf("连接集群 %s 失败：%w", t.ClusterID, err)
	}
	log(fmt.Sprintf("已连接集群 %s，提交工作负载更新", clusterName))
	kind := t.WorkloadKindOrDefault()
	// Existing Deployments use the same guarded revision update as the
	// rolling/canary plugins, including quick rollback and re-deployment.
	if revision, ok := client.(interface {
		PatchDeploymentRevision(context.Context, string, string, k8s.RolloutStatus, string, int) (int, error)
	}); ok && kind == WorkloadDeployment && strings.TrimSpace(t.Manifest) == "" {
		before, readErr := client.RolloutStatus(ctx, kind, t.Namespace, t.Deployment, t.Container)
		if readErr == nil {
			generation, patchErr := revision.PatchDeploymentRevision(ctx, t.Namespace, t.Deployment, before, req.Image, max(1, before.SpecReplicas))
			if patchErr != nil {
				return patchErr
			}
			log(fmt.Sprintf("已更新 Deployment 修订 %d，等待控制器收敛", generation))
			return nil
		}
		if !errors.Is(readErr, k8s.ErrWorkloadMissing) {
			return readErr
		}
	}
	var created bool
	if strings.TrimSpace(t.Manifest) != "" {
		log(fmt.Sprintf("按发布表单中的 YAML 创建 %s %s/%s（Service 等附加资源一并下发）", kind, t.Namespace, t.Deployment))
		created, err = client.ApplyManifest(ctx, t.Namespace, t.Manifest, req.Image, t.Container)
	} else {
		created, err = client.SetImage(ctx, kind, t.Namespace, t.Deployment, t.Container, req.Image)
	}
	if err != nil {
		return fmt.Errorf("更新 %s 镜像失败：%w", kind, err)
	}
	if created {
		log(fmt.Sprintf("%s %s/%s 不存在，已按本次配置创建，等待控制器拉起 Pod", kind, t.Namespace, t.Deployment))
	} else {
		log(fmt.Sprintf("镜像已更新为 %s，等待控制器收敛", req.Image))
		// 服务此前可能被人为缩到 0 副本（相当于「关闭」）。发布语义是让它跑起来，
		// 这里自动把期望副本数拉回 1，避免「发布成功但服务仍然是停的」。
		if st, statusErr := client.RolloutStatus(ctx, kind, t.Namespace, t.Deployment, t.Container); statusErr == nil && st.SpecReplicas == 0 {
			if scaleErr := client.ScaleWorkload(ctx, kind, t.Namespace, t.Deployment, 1); scaleErr != nil {
				return fmt.Errorf("服务当前副本数为 0，重新拉起失败：%w", scaleErr)
			}
			log(fmt.Sprintf("%s %s/%s 当前副本数为 0（已停止），已重新拉起为 1 副本", kind, t.Namespace, t.Deployment))
		}
	}
	return nil
}

// Rollout 轮询 Deployment 状态，直到所有副本都更新、就绪且可用。
// 这是 kubectl rollout status 的等价实现，超时就明确失败而不是假装成功。
func (d *K8sDeployer) Rollout(ctx context.Context, req Request, log func(string)) error {
	if req.DryRun {
		log("[预演] 将轮询 observedGeneration / updatedReplicas / readyReplicas 直到全部达标")
		log("[预演] 不会读取集群状态，也不等待真实 Pod 就绪")
		return nil
	}
	client, _, err := d.resolve(ctx, req.Target.ClusterID)
	if err != nil {
		return fmt.Errorf("连接集群失败：%w", err)
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	started := time.Now()
	deadline := started.Add(timeout)
	kind := req.Target.WorkloadKindOrDefault()
	// 状态数字不变时每 15 秒记一次即可，避免日志刷屏；
	// 真正的失败原因由 diagnose 单独输出。
	lastSnapshot, lastStatusLog := "", time.Time{}
	lastDiagSignature, lastDiagAt := "", time.Time{}
	// 终端类异常（崩溃循环、镜像拉不下来）持续 30 秒就快速失败，
	// 不再为了等一个显然起不来的 Pod 空耗完整的 3 分钟超时。
	issueSince := make(map[string]time.Time)
	var latest k8s.WorkloadDiagnosis
	for {
		st, err := client.RolloutStatus(ctx, kind, req.Target.Namespace, req.Target.Deployment, req.Target.Container)
		if err != nil {
			return fmt.Errorf("读取 %s 状态失败：%w", kind, err)
		}
		snapshot := fmt.Sprintf("%d/%d/%d/%d/%d/%d",
			st.Replicas, st.UpdatedReplicas, st.ReadyReplicas, st.AvailableReplicas,
			st.ObservedGeneration, st.Generation)
		if snapshot != lastSnapshot || time.Since(lastStatusLog) >= 15*time.Second {
			log(fmt.Sprintf("rollout：期望 %d / 已更新 %d / 就绪 %d / 可用 %d（generation %d/%d）",
				st.Replicas, st.UpdatedReplicas, st.ReadyReplicas, st.AvailableReplicas,
				st.ObservedGeneration, st.Generation))
			lastSnapshot, lastStatusLog = snapshot, time.Now()
		}
		for _, cond := range st.Conditions {
			if strings.Contains(cond, "ProgressDeadlineExceeded") {
				diag := diagnose(ctx, client, kind, req.Target)
				return fmt.Errorf("%s 滚动更新失败：%s%s", kind, cond, diagnosisSuffix(diag))
			}
		}
		if st.Image != req.Image {
			return fmt.Errorf("目标镜像已变化或容器不存在，停止等待")
		}
		ready := rolloutReady(st)
		if ready {
			log("所有副本已更新并就绪，流量已切到新版本")
			return nil
		}
		// Pod 拉起失败时不能只重复「就绪 0/1」：读出容器 waiting 原因、
		// 集群 Warning 事件和崩溃前日志，让发布日志直接说明为什么起不来。
		if time.Since(started) >= 8*time.Second && time.Since(lastDiagAt) >= 15*time.Second {
			lastDiagAt = time.Now()
			if diag, derr := client.DiagnoseWorkload(ctx, kind, req.Target.Namespace, req.Target.Deployment); derr == nil {
				latest = diag
				if sig := diagnosisSignature(diag); sig != "" && sig != lastDiagSignature {
					lastDiagSignature = sig
					log("工作负载未就绪，检测到以下原因：")
					for _, issue := range diag.Issues {
						log("  · " + formatPodIssue(issue))
					}
					for _, event := range diag.Events {
						log("  · 集群事件：" + event)
					}
					for _, issue := range diag.Issues {
						if len(issue.Logs) == 0 {
							continue
						}
						log(fmt.Sprintf("  · %s 最近日志：", issue.Container))
						for _, line := range issue.Logs {
							log("      " + line)
						}
					}
				}
				// 同一终端异常持续 30 秒：直接失败并把原因写进发布单。
				present := make(map[string]bool)
				for _, issue := range diag.Issues {
					if !terminalIssue(issue) {
						continue
					}
					key := issue.Pod + "/" + issue.Container + "/" + issue.Reason
					present[key] = true
					if _, ok := issueSince[key]; !ok {
						issueSince[key] = time.Now()
					}
					if time.Since(issueSince[key]) >= 30*time.Second {
						log(fmt.Sprintf("异常已持续 30 秒，判定 Pod 无法启动：%s", formatPodIssue(issue)))
						return fmt.Errorf("%s 无法启动：%s%s", kind, formatPodIssue(issue), eventsSuffix(diag))
					}
				}
				for key := range issueSince {
					if !present[key] {
						delete(issueSince, key)
					}
				}
			}
		}
		if time.Now().After(deadline) {
			diag := latest
			if diag.Empty() {
				diag = diagnose(ctx, client, kind, req.Target)
			}
			return fmt.Errorf("等待滚动更新超时（%s），当前就绪 %d/%d%s",
				timeout, st.ReadyReplicas, st.Replicas, diagnosisSuffix(diag))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func diagnose(ctx context.Context, client KubeClient, kind string, target Target) k8s.WorkloadDiagnosis {
	diag, err := client.DiagnoseWorkload(ctx, kind, target.Namespace, target.Deployment)
	if err != nil {
		return k8s.WorkloadDiagnosis{}
	}
	return diag
}

func diagnosisSignature(diag k8s.WorkloadDiagnosis) string {
	if diag.Empty() {
		return ""
	}
	// 只取稳定字段：back-off 时长、重启次数、事件计数都会变化，
	// 放进签名会让同一原因每轮都重复打印一遍。
	parts := make([]string, 0, len(diag.Issues)+len(diag.Events))
	for _, issue := range diag.Issues {
		parts = append(parts, fmt.Sprintf("%s/%s=%s/%s/%d",
			issue.Pod, issue.Container, issue.Reason, issue.LastReason, issue.ExitCode))
	}
	for _, event := range diag.Events {
		if idx := strings.Index(event, "："); idx > 0 {
			event = event[:idx]
		}
		parts = append(parts, event)
	}
	return strings.Join(parts, "|")
}

func terminalIssue(issue k8s.PodIssue) bool {
	switch issue.Reason {
	case "CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull", "InvalidImageName",
		"CreateContainerConfigError", "RunContainerError", "ContainerCannotRun", "OOMKilled":
		return true
	case "Error":
		return issue.Restarts > 0
	}
	return false
}

func formatPodIssue(issue k8s.PodIssue) string {
	target := issue.Pod
	if issue.Container != "" {
		target += " / " + issue.Container
	}
	reason := issue.Reason
	if reason == "" {
		reason = "未就绪"
	}
	out := strings.TrimSpace(target) + "：" + reason
	if issue.Message != "" {
		out += "（" + issue.Message + "）"
	}
	details := make([]string, 0, 3)
	if issue.Restarts > 0 {
		details = append(details, fmt.Sprintf("已重启 %d 次", issue.Restarts))
	}
	if issue.LastReason != "" && issue.LastReason != issue.Reason {
		details = append(details, "上次退出："+issue.LastReason)
	}
	if issue.ExitCode != 0 {
		details = append(details, fmt.Sprintf("退出码 %d", issue.ExitCode))
	}
	if len(details) > 0 {
		out += "；" + strings.Join(details, "，")
	}
	return out
}

func diagnosisSuffix(diag k8s.WorkloadDiagnosis) string {
	if diag.Empty() {
		return "；未读取到具体 Pod 异常，可在 K8s 集群页查看 Pod 事件与日志"
	}
	parts := make([]string, 0, 3)
	for i, issue := range diag.Issues {
		if i >= 3 {
			break
		}
		parts = append(parts, formatPodIssue(issue))
	}
	suffix := "；" + strings.Join(parts, "；")
	if len(diag.Events) > 0 {
		suffix += "；事件：" + diag.Events[0]
	}
	return suffix
}

func eventsSuffix(diag k8s.WorkloadDiagnosis) string {
	if len(diag.Events) == 0 {
		return ""
	}
	return "；集群事件：" + diag.Events[0]
}

// Verify 确认运行中的镜像确实是本次版本，并按需探测健康地址。
func (d *K8sDeployer) Verify(ctx context.Context, req Request, log func(string)) error {
	health := req.Target.HealthURL
	if health == "" {
		health = req.HealthURL
	}
	if req.DryRun {
		log("[预演] 将校验运行中镜像 == " + req.Image)
		if health != "" {
			log("[预演] 将探测健康地址 " + health)
		} else {
			log("[预演] 未配置健康地址，将以 Deployment 就绪状态为判定")
		}
		log("[预演] 健康检查未真实发起")
		return nil
	}
	client, _, err := d.resolve(ctx, req.Target.ClusterID)
	if err != nil {
		return fmt.Errorf("连接集群失败：%w", err)
	}
	st, err := client.RolloutStatus(ctx, req.Target.WorkloadKindOrDefault(), req.Target.Namespace, req.Target.Deployment, req.Target.Container)
	if err != nil {
		return fmt.Errorf("读取运行状态失败：%w", err)
	}
	if !rolloutReady(st) {
		return fmt.Errorf("工作负载尚未完成更新，拒绝放行")
	}
	if st.Image != req.Image {
		return fmt.Errorf("运行中镜像为 %s，与期望 %s 不一致", st.Image, req.Image)
	}
	log(fmt.Sprintf("运行镜像确认：%s", st.Image))

	if health == "" {
		log("服务未配置健康地址，以 Deployment 就绪状态为准")
		return nil
	}
	httpClient := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for round := 1; round <= 3; round++ {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, health, nil)
		if err != nil {
			return fmt.Errorf("构造健康检查请求失败：%w", err)
		}
		resp, err := httpClient.Do(httpReq)
		if err != nil {
			return fmt.Errorf("健康检查第 %d 次失败：%w", round, err)
		}
		_ = resp.Body.Close()
		log(fmt.Sprintf("健康探测 %d/3：HTTP %d", round, resp.StatusCode))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("健康检查返回 HTTP %d", resp.StatusCode)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	log("健康检查通过，实例全部就绪")
	return nil
}

// Ready/available include old replicas during a rolling update.
func rolloutReady(st k8s.RolloutStatus) bool {
	n := st.SpecReplicas
	return n > 0 && st.Generation > 0 && st.ObservedGeneration >= st.Generation &&
		st.ActualReplicas == n && st.UpdatedReplicas == n && st.ReadyReplicas == n && st.AvailableReplicas == n
}

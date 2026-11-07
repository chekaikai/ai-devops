package deploy

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/modules/k8s"
)

// KubeClient 是 K8s 部署器需要的最小能力，*k8s.Client 天然实现。
// 用接口而不是具体类型，是为了让发布编排不依赖 K8s REST 的实现细节。
type KubeClient interface {
	SetImage(ctx context.Context, namespace, deployment, container, image string) error
	RolloutStatus(ctx context.Context, namespace, deployment, container string) (k8s.RolloutStatus, error)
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
	log(dryPrefix(req) + fmt.Sprintf("K8s 目标：namespace=%s deployment=%s container=%s",
		t.Namespace, t.Deployment, container))
	log(dryPrefix(req) + "目标镜像：" + req.Image)

	if req.DryRun {
		log("[预演] 将 PATCH spec.template.spec.containers[].image，触发 Deployment 滚动更新")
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
	log(fmt.Sprintf("已连接集群 %s，提交镜像更新", clusterName))
	if err := client.SetImage(ctx, t.Namespace, t.Deployment, t.Container, req.Image); err != nil {
		return fmt.Errorf("更新 Deployment 镜像失败：%w", err)
	}
	log(fmt.Sprintf("镜像已更新为 %s，等待控制器收敛", req.Image))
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
	deadline := time.Now().Add(timeout)
	for {
		st, err := client.RolloutStatus(ctx, req.Target.Namespace, req.Target.Deployment, req.Target.Container)
		if err != nil {
			return fmt.Errorf("读取 Deployment 状态失败：%w", err)
		}
		log(fmt.Sprintf("rollout：期望 %d / 已更新 %d / 就绪 %d / 可用 %d（generation %d/%d）",
			st.Replicas, st.UpdatedReplicas, st.ReadyReplicas, st.AvailableReplicas,
			st.ObservedGeneration, st.Generation))
		for _, cond := range st.Conditions {
			if strings.Contains(cond, "ProgressDeadlineExceeded") {
				return fmt.Errorf("Deployment 滚动更新超时：%s", cond)
			}
		}
		ready := st.ObservedGeneration >= st.Generation &&
			st.UpdatedReplicas >= st.Replicas &&
			st.ReadyReplicas >= st.Replicas &&
			st.AvailableReplicas >= st.Replicas
		if ready {
			log("所有副本已更新并就绪，流量已切到新版本")
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待滚动更新超时（%s），当前就绪 %d/%d", timeout, st.ReadyReplicas, st.Replicas)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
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
	st, err := client.RolloutStatus(ctx, req.Target.Namespace, req.Target.Deployment, req.Target.Container)
	if err != nil {
		return fmt.Errorf("读取运行状态失败：%w", err)
	}
	if st.Image != "" && st.Image != req.Image {
		return fmt.Errorf("运行中镜像为 %s，与期望 %s 不一致", st.Image, req.Image)
	}
	log(fmt.Sprintf("运行镜像确认：%s", st.Image))

	if health == "" {
		log("服务未配置健康地址，以 Deployment 就绪状态为准")
		return nil
	}
	httpClient := &http.Client{Timeout: 5 * time.Second}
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
		log(fmt.Sprintf("健康探测 %d/3：GET %s → %d", round, health, resp.StatusCode))
		if resp.StatusCode < 200 || resp.StatusCode >= 400 {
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

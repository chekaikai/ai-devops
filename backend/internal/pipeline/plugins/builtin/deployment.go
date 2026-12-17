package builtin

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

type deployment struct {
	lock     deploy.TargetLocker
	strategy string
	resolve  func(context.Context, string) (*k8s.Client, string, error)
}

func RegisterDeployment(reg *plugins.Registry, resolve func(context.Context, string) (*k8s.Client, string, error), lockers ...deploy.TargetLocker) error {
	for _, strategy := range []string{"rolling", "blue-green", "canary"} {
		p := deployment{strategy: strategy, resolve: resolve}
		if len(lockers) > 0 {
			p.lock = lockers[0]
		}
		if err := reg.Register(p); err != nil {
			return err
		}
		if err := reg.Describe(p.Name(), p.Version(), "部署镜像并等待工作负载就绪", "Kubernetes"); err != nil {
			return err
		}
	}
	return nil
}
func (p deployment) Name() string  { return "deploy-" + p.strategy }
func (deployment) Version() string { return "v1" }
func (p deployment) Execute(ctx context.Context, input map[string]any) (map[string]any, error) {
	return p.ExecuteStream(ctx, input, func(string) {})
}
func (p deployment) ExecuteStream(ctx context.Context, input map[string]any, log func(string)) (map[string]any, error) {
	value := func(key string) string { v, _ := input[key].(string); return strings.TrimSpace(v) }
	target := deploy.Target{Type: deploy.TypeK8s, ClusterID: value("clusterId"), Namespace: value("namespace"), Deployment: value("deployment"), Container: value("container"), HealthURL: value("healthUrl")}
	if err := target.Validate(); err != nil {
		return nil, err
	}
	image := value("image")
	if err := deploy.ValidateImageReference(image); err != nil {
		return nil, err
	}
	client, cluster, err := p.resolve(ctx, target.ClusterID)
	if err != nil {
		return nil, err
	}
	if p.lock != nil {
		keys := []string{deploy.WorkloadKey(cluster, target)}
		if p.strategy == "blue-green" {
			keys = append(keys, "service/"+strings.ToLower(cluster)+"/"+target.Namespace+"/"+value("service"))
		}
		unlock, lockErr := p.lock(ctx, keys...)
		if lockErr != nil {
			return nil, lockErr
		}
		defer unlock()
	}
	replicaCount := 0
	if p.strategy == "canary" {
		replicas, ok := input["replicas"].(float64)
		if input["replicas"] == nil {
			replicas, ok = 1, true
		}
		if !ok || replicas < 1 || replicas > 100 || replicas != float64(int(replicas)) {
			return nil, fmt.Errorf("replicas 必须是 1–100 的整数")
		}
		replicaCount = int(replicas)
	}
	var expected, next map[string]string
	var service, deploymentUID string
	if p.strategy == "blue-green" {
		expected, err = selector(input["currentSelector"])
		if err != nil {
			return nil, err
		}
		next, err = selector(input["nextSelector"])
		if err != nil {
			return nil, err
		}
		service = value("service")
		if service == "" {
			return nil, fmt.Errorf("需要 service")
		}
		if maps.Equal(expected, next) {
			return nil, fmt.Errorf("蓝绿切换需要不同的 selector")
		}
		before := k8s.ResourceKind{Version: "v1", Segment: "services", Kind: "Service", Namespaced: true}
		current, err := client.GetResource(ctx, before, target.Namespace, service)
		if err != nil {
			return nil, err
		}
		currentSpec, _ := current["spec"].(map[string]any)
		currentSelector, err := selector(currentSpec["selector"])
		if err != nil || !maps.Equal(currentSelector, expected) {
			return nil, fmt.Errorf("当前 Service selector 与 currentSelector 不符")
		}
		if _, err := client.ListResources(ctx, endpointSliceKind, target.Namespace, "kubernetes.io/service-name="+service); err != nil {
			return nil, err
		}

		kind := k8s.ResourceKind{Group: "apps", Version: "v1", Segment: "deployments", Kind: "Deployment", Namespaced: true}
		workload, err := client.GetResource(ctx, kind, target.Namespace, target.Deployment)
		if err != nil {
			return nil, err
		}
		identity, _ := workload["metadata"].(map[string]any)
		deploymentUID, _ = identity["uid"].(string)
		if deploymentUID == "" {
			return nil, fmt.Errorf("目标 Deployment 缺少 UID")
		}

		spec, _ := workload["spec"].(map[string]any)
		template, _ := spec["template"].(map[string]any)
		metadata, _ := template["metadata"].(map[string]any)
		labels, _ := metadata["labels"].(map[string]any)
		if !labelsMatch(labels, next) {
			return nil, fmt.Errorf("目标 Deployment 的 Pod 标签不匹配 nextSelector")
		}
		if labelsMatch(labels, expected) {
			return nil, fmt.Errorf("候选 Deployment 已匹配当前 Service selector")
		}

	}
	if target.HealthURL != "" {
		u, e := url.Parse(target.HealthURL)
		if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("健康检查需要不含凭据、查询参数和片段的 HTTP(S) 地址")
		}
	}
	adapter := deploy.NewK8sDeployer(func(context.Context, string) (deploy.KubeClient, string, error) { return client, cluster, nil })
	req := deploy.Request{Target: target, Image: image}
	read := func(c context.Context) (k8s.RolloutStatus, error) {
		return client.RolloutStatus(c, "Deployment", target.Namespace, target.Deployment, target.Container)
	}
	before, err := read(ctx)
	first := errors.Is(err, k8s.ErrWorkloadMissing)
	if err != nil && !first {
		return nil, err
	}
	if deploymentUID != "" && deploymentUID != before.UID {
		return nil, fmt.Errorf("蓝绿目标已变化")
	}
	if expectedUID := value("expectedUID"); expectedUID != "" {
		if first || before.UID != expectedUID || before.Image != value("expectedImage") || strconv.Itoa(before.Generation) != value("expectedGeneration") {
			return nil, fmt.Errorf("部署已变化，拒绝覆盖其他版本")
		}
	}
	replicas := max(1, before.SpecReplicas)
	if replicaCount > 0 {
		replicas = replicaCount
	}
	if raw := value("restoreReplicas"); raw != "" {
		n, e := strconv.Atoi(raw)
		if e != nil || n < 0 || value("expectedUID") == "" {
			return nil, fmt.Errorf("无效的回滚副本数")
		}
		replicas = n
	}
	log(fmt.Sprintf("部署 %s / %s / %s，目标副本 %d，镜像 %s", cluster, target.Namespace, target.Deployment, replicas, image))
	var generation int
	if first {
		if replicaCount > 0 {
			return nil, fmt.Errorf("金丝雀发布需要预先创建独立的候选 Deployment")
		}
		if err = adapter.Apply(ctx, req, log); err != nil {
			return nil, err
		}
		log("首次部署没有可回滚的历史版本")
	} else {
		generation, err = client.PatchDeploymentRevision(ctx, target.Namespace, target.Deployment, before, image, replicas)
		if err != nil {
			return nil, err
		}
	}
	verify := func(c context.Context, r deploy.Request, n int) error {
		if n == 0 {
			for {
				st, e := read(c)
				if e != nil {
					return e
				}
				if st.Image != r.Image || st.SpecReplicas != 0 {
					return fmt.Errorf("回滚目标已变化")
				}
				if st.ObservedGeneration >= st.Generation && st.ActualReplicas == 0 {
					return nil
				}
				select {
				case <-c.Done():
					return c.Err()
				case <-time.After(time.Second):
				}
			}
		}
		if e := adapter.Rollout(c, r, log); e != nil {
			return e
		}
		return adapter.Verify(c, r, log)
	}
	fail := func(cause error) error {
		if first || !parseBool(input["autoRollback"]) || service != "" || (before.Image == image && before.SpecReplicas == replicas) {
			return cause
		}
		rb, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		current, e := read(rb)
		if e != nil {
			return errors.Join(cause, e)
		}
		if current.UID != before.UID || current.Generation != generation || current.Image != image {
			return fmt.Errorf("%w；目标已变更，跳过自动回滚", cause)
		}
		log("恢复上一镜像和副本数：" + before.Image)
		if _, e = client.PatchDeploymentRevision(rb, target.Namespace, target.Deployment, current, before.Image, before.SpecReplicas); e == nil {
			e = verify(rb, deploy.Request{Target: target, Image: before.Image}, before.SpecReplicas)
		}
		if e != nil {
			return fmt.Errorf("%w；自动回滚验证失败：%v", cause, e)
		}
		return fmt.Errorf("%w；已回滚到 %s，副本 %d", cause, before.Image, before.SpecReplicas)
	}
	// A blue/green service URL only reaches the new revision after the selector switch.
	if service != "" {
		req.Target.HealthURL = ""
	}
	if err = verify(ctx, req, replicas); err != nil {
		return nil, fail(err)
	}
	after, err := read(ctx)
	if err != nil {
		return nil, fail(err)
	}
	if after.Image != image || after.SpecReplicas != replicas || (!first && (after.UID != before.UID || generation != after.Generation)) {
		return nil, fmt.Errorf("部署验证期间修订已变化")
	}
	if service != "" {
		if err = switchBlueGreen(ctx, client, target.Namespace, service, deploymentUID, expected, next, log); err != nil {
			return nil, err
		}
		if target.HealthURL != "" {
			req.Target = target
			if err = adapter.Verify(ctx, req, log); err != nil {
				rb, stop := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
				defer stop()
				if e := client.SwitchServiceSelector(rb, target.Namespace, service, next, expected); e != nil {
					return nil, errors.Join(err, e)
				}
				return nil, fmt.Errorf("%w；已恢复原 Service selector", err)
			}
		}
	}
	return map[string]any{"image": image, "previousImage": before.Image, "previousReplicas": before.SpecReplicas, "clusterId": target.ClusterID, "namespace": target.Namespace, "deployment": target.Deployment, "container": target.Container, "uid": after.UID, "generation": strconv.Itoa(after.Generation), "strategy": p.strategy, "healthUrl": target.HealthURL}, nil
}

func parseBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		s := strings.ToLower(strings.TrimSpace(b))
		return s == "true" || s == "1" || s == "yes"
	default:
		return false
	}
}
func selector(input any) (map[string]string, error) {
	raw, ok := input.(map[string]any)
	if !ok || len(raw) == 0 {
		return nil, fmt.Errorf("需要非空 Service selector")
	}
	labels := make(map[string]string, len(raw))
	for key, v := range raw {
		value, ok := v.(string)
		if !ok || key == "" {
			return nil, fmt.Errorf("无效的 Service selector")
		}
		labels[key] = value
	}
	return labels, nil
}

package k8s

import (
	"context"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// 图形化编辑工作负载：界面上只暴露最常用的字段（副本数、镜像、环境变量、端口、
// 资源配额、启动命令），其余字段原样保留。
//
// 为什么不直接让前端拼 YAML：前端没有 YAML 库，而且整份对象回传容易把
// resourceVersion / 默认字段改坏。这里只在服务端读出实时对象后做局部修改，
// 再走和「YAML 编辑」完全相同的 PUT 路径，行为保持一致。

// WorkloadForm 是图形化编辑提交的字段集合。
// 指针字段表示「不修改」；显式传空值表示清空（如把镜像拉取策略恢复成默认）。
type WorkloadForm struct {
	Replicas   *int                `json:"replicas"`
	Schedule   *string             `json:"schedule"` // 仅 CronJob
	Suspend    *bool               `json:"suspend"`  // 仅 CronJob
	Containers []WorkloadContainer `json:"containers"`
}

type WorkloadContainer struct {
	Name            string             `json:"name"`
	Image           string             `json:"image"`
	ImagePullPolicy *string            `json:"imagePullPolicy"`
	Ports           *[]WorkloadPort    `json:"ports"`
	Env             *[]WorkloadEnv     `json:"env"`
	Resources       *WorkloadResources `json:"resources"`
	Command         *[]string          `json:"command"`
	Args            *[]string          `json:"args"`
}

type WorkloadPort struct {
	Name          string `json:"name"`
	ContainerPort int    `json:"containerPort"`
	Protocol      string `json:"protocol"`
}

// WorkloadEnv 支持两种来源：直接写值，或引用 ConfigMap / Secret（valueFrom）。
// 引用类的条目界面上只读展示，保存时原样回传，不会被覆盖掉。
type WorkloadEnv struct {
	Name      string         `json:"name"`
	Value     string         `json:"value"`
	ValueFrom map[string]any `json:"valueFrom"`
}

type WorkloadResources struct {
	Requests map[string]string `json:"requests"`
	Limits   map[string]string `json:"limits"`
}

// workloadEditableKinds 是支持图形化编辑的资源类型：都必须带 Pod 模板。
var workloadEditableKinds = map[string]bool{
	"pods":                   true,
	"deployments":            true,
	"statefulsets":           true,
	"daemonsets":             true,
	"replicasets":            true,
	"replicationcontrollers": true,
	"jobs":                   true,
	"cronjobs":               true,
}

// WorkloadEditable 判断某资源类型能不能用图形化表单编辑。
func WorkloadEditable(key string) bool { return workloadEditableKinds[key] }

// UpdateWorkloadForm 按图形化表单更新工作负载。
//
// 读实时对象 → 局部修改 → 序列化成 YAML → 复用 UpdateResourceYAML 的 PUT 逻辑，
// 因此乐观锁（resourceVersion）与 409 冲突提示和 YAML 编辑完全一致。
func (c *Client) UpdateWorkloadForm(ctx context.Context, kind ResourceKind, namespace, name string, form WorkloadForm) error {
	if !WorkloadEditable(kind.Key) {
		return fmt.Errorf("%s 不支持图形化编辑，请使用 YAML 编辑", kind.Kind)
	}
	obj, err := c.GetResource(ctx, kind, namespace, name)
	if err != nil {
		return err
	}
	if err := applyWorkloadForm(obj, kind, form); err != nil {
		return err
	}
	manifest, err := yaml.Marshal(obj)
	if err != nil {
		return fmt.Errorf("序列化 %s 失败: %w", kind.Kind, err)
	}
	return c.UpdateResourceYAML(ctx, kind, namespace, name, string(manifest))
}

func applyWorkloadForm(obj map[string]any, kind ResourceKind, form WorkloadForm) error {
	spec, ok := obj["spec"].(map[string]any)
	if !ok {
		return fmt.Errorf("%s 缺少 spec 字段", kind.Kind)
	}

	if form.Replicas != nil {
		switch kind.Key {
		case "deployments", "statefulsets", "replicasets", "replicationcontrollers":
			spec["replicas"] = *form.Replicas
		}
	}
	if kind.Key == "cronjobs" {
		if form.Schedule != nil {
			schedule := strings.TrimSpace(*form.Schedule)
			if schedule == "" {
				return fmt.Errorf("CronJob 的调度表达式不能为空")
			}
			spec["schedule"] = schedule
		}
		if form.Suspend != nil {
			spec["suspend"] = *form.Suspend
		}
	}

	podSpec, err := workloadPodSpec(obj, kind.Key)
	if err != nil {
		return err
	}
	if len(form.Containers) == 0 {
		// 只改副本数 / 调度时不动容器定义。
		return nil
	}
	containers, _ := podSpec["containers"].([]any)
	if len(containers) == 0 {
		return fmt.Errorf("%s 没有可编辑的容器", kind.Kind)
	}
	for _, change := range form.Containers {
		target := findContainer(containers, change.Name)
		if target == nil {
			return fmt.Errorf("容器 %q 不存在（可能已被其他人修改，请刷新后重试）", change.Name)
		}
		if err := applyContainerForm(target, change); err != nil {
			return err
		}
	}
	return nil
}

// workloadPodSpec 定位到真正的 Pod spec：
// CronJob 多两层（jobTemplate → template），Pod 直接就是 spec，其余走 spec.template.spec。
func workloadPodSpec(obj map[string]any, kindKey string) (map[string]any, error) {
	switch kindKey {
	case "pods":
		spec, ok := obj["spec"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("pod 缺少 spec 字段")
		}
		return spec, nil
	case "cronjobs":
		spec := digMap(obj, "spec", "jobTemplate", "spec", "template", "spec")
		if len(spec) == 0 {
			return nil, fmt.Errorf("CronJob 缺少 pod 模板")
		}
		return spec, nil
	default:
		spec := digMap(obj, "spec", "template", "spec")
		if len(spec) == 0 {
			return nil, fmt.Errorf("资源缺少 pod 模板（spec.template.spec）")
		}
		return spec, nil
	}
}

func findContainer(containers []any, name string) map[string]any {
	for _, item := range containers {
		container, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if scalarString(container["name"]) == name {
			return container
		}
	}
	return nil
}

func applyContainerForm(container map[string]any, in WorkloadContainer) error {
	if image := strings.TrimSpace(in.Image); image != "" {
		container["image"] = image
	}
	if in.ImagePullPolicy != nil {
		policy := strings.TrimSpace(*in.ImagePullPolicy)
		if policy == "" {
			delete(container, "imagePullPolicy")
		} else {
			container["imagePullPolicy"] = policy
		}
	}
	if in.Ports != nil {
		ports := make([]any, 0, len(*in.Ports))
		for _, p := range *in.Ports {
			if p.ContainerPort <= 0 {
				return fmt.Errorf("容器 %s 的端口必须是正整数", in.Name)
			}
			item := map[string]any{"containerPort": p.ContainerPort}
			if name := strings.TrimSpace(p.Name); name != "" {
				item["name"] = name
			}
			protocol := strings.TrimSpace(p.Protocol)
			if protocol == "" {
				protocol = "TCP"
			}
			item["protocol"] = protocol
			ports = append(ports, item)
		}
		if len(ports) == 0 {
			delete(container, "ports")
		} else {
			container["ports"] = ports
		}
	}
	if in.Env != nil {
		envs := make([]any, 0, len(*in.Env))
		for _, e := range *in.Env {
			name := strings.TrimSpace(e.Name)
			if name == "" {
				continue
			}
			item := map[string]any{"name": name}
			if len(e.ValueFrom) > 0 {
				// ConfigMap / Secret 引用原样保留。
				item["valueFrom"] = e.ValueFrom
			} else {
				item["value"] = e.Value
			}
			envs = append(envs, item)
		}
		if len(envs) == 0 {
			delete(container, "env")
		} else {
			container["env"] = envs
		}
	}
	if in.Resources != nil {
		requests := cleanQuantityMap(in.Resources.Requests)
		limits := cleanQuantityMap(in.Resources.Limits)
		if len(requests) == 0 && len(limits) == 0 {
			delete(container, "resources")
		} else {
			res := map[string]any{}
			if len(requests) > 0 {
				res["requests"] = requests
			}
			if len(limits) > 0 {
				res["limits"] = limits
			}
			container["resources"] = res
		}
	}
	if in.Command != nil {
		if cmd := cleanStringList(*in.Command); len(cmd) > 0 {
			container["command"] = cmd
		} else {
			delete(container, "command")
		}
	}
	if in.Args != nil {
		if args := cleanStringList(*in.Args); len(args) > 0 {
			container["args"] = args
		} else {
			delete(container, "args")
		}
	}
	return nil
}

func cleanQuantityMap(in map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		key := strings.TrimSpace(k)
		value := strings.TrimSpace(v)
		if key != "" && value != "" {
			out[key] = value
		}
	}
	return out
}

func cleanStringList(in []string) []any {
	out := make([]any, 0, len(in))
	for _, s := range in {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

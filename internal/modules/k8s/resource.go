package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ErrResourceNotFound 区分「资源确实不存在」与「上游调用失败」，
// 让 service 层能返回 404 而不是笼统的 502。
var ErrResourceNotFound = errors.New("资源不存在")

// ResourceKind 描述一种可以在界面上浏览的 K8s 资源类型。
//
// 用「API 组 + 版本 + 复数资源名」而不是固定接口来表达资源，
// 这样内置资源、CRD 自定义资源、以及以后新增的 API 组都能走同一套读写逻辑，
// 不需要为 Service / Ingress / ConfigMap 各写一遍 CRUD。
type ResourceKind struct {
	// Key 是前端与 API 路由使用的稳定标识；内置资源直接用复数名（deployments），
	// 自定义资源用 crd.<group>.<plural>，避免不同 CRD 之间撞名。
	Key        string `json:"key"`
	APIVersion string `json:"apiVersion"`
	Group      string `json:"group"`
	Version    string `json:"version"`
	Segment    string `json:"segment"`
	Kind       string `json:"kind"`
	Namespaced bool   `json:"namespaced"`
	Category   string `json:"category"`
	Custom     bool   `json:"custom"`
}

// builtinResourceKinds 覆盖 kubectl get 最常用的全部资源。
// 顺序即界面上的展示顺序；分组由 Category 决定：
// 常用资源留在各自领域分组里，不常用的统一收进「更多资源」。
var builtinResourceKinds = []ResourceKind{
	// 工作负载（常用）
	{Key: "pods", APIVersion: "v1", Version: "v1", Segment: "pods", Kind: "Pod", Namespaced: true, Category: "workload"},
	{Key: "deployments", APIVersion: "apps/v1", Group: "apps", Version: "v1", Segment: "deployments", Kind: "Deployment", Namespaced: true, Category: "workload"},
	{Key: "statefulsets", APIVersion: "apps/v1", Group: "apps", Version: "v1", Segment: "statefulsets", Kind: "StatefulSet", Namespaced: true, Category: "workload"},
	{Key: "daemonsets", APIVersion: "apps/v1", Group: "apps", Version: "v1", Segment: "daemonsets", Kind: "DaemonSet", Namespaced: true, Category: "workload"},

	// 网络（常用）
	{Key: "services", APIVersion: "v1", Version: "v1", Segment: "services", Kind: "Service", Namespaced: true, Category: "network"},
	{Key: "ingresses", APIVersion: "networking.k8s.io/v1", Group: "networking.k8s.io", Version: "v1", Segment: "ingresses", Kind: "Ingress", Namespaced: true, Category: "network"},
	{Key: "endpoints", APIVersion: "v1", Version: "v1", Segment: "endpoints", Kind: "Endpoints", Namespaced: true, Category: "network"},
	{Key: "endpointslices", APIVersion: "discovery.k8s.io/v1", Group: "discovery.k8s.io", Version: "v1", Segment: "endpointslices", Kind: "EndpointSlice", Namespaced: true, Category: "network"},
	{Key: "networkpolicies", APIVersion: "networking.k8s.io/v1", Group: "networking.k8s.io", Version: "v1", Segment: "networkpolicies", Kind: "NetworkPolicy", Namespaced: true, Category: "network"},

	// 配置（常用）
	{Key: "configmaps", APIVersion: "v1", Version: "v1", Segment: "configmaps", Kind: "ConfigMap", Namespaced: true, Category: "config"},
	{Key: "secrets", APIVersion: "v1", Version: "v1", Segment: "secrets", Kind: "Secret", Namespaced: true, Category: "config"},
	{Key: "resourcequotas", APIVersion: "v1", Version: "v1", Segment: "resourcequotas", Kind: "ResourceQuota", Namespaced: true, Category: "config"},
	{Key: "limitranges", APIVersion: "v1", Version: "v1", Segment: "limitranges", Kind: "LimitRange", Namespaced: true, Category: "config"},

	// 存储（常用）
	{Key: "persistentvolumeclaims", APIVersion: "v1", Version: "v1", Segment: "persistentvolumeclaims", Kind: "PersistentVolumeClaim", Namespaced: true, Category: "storage"},
	{Key: "persistentvolumes", APIVersion: "v1", Version: "v1", Segment: "persistentvolumes", Kind: "PersistentVolume", Category: "storage"},
	{Key: "storageclasses", APIVersion: "storage.k8s.io/v1", Group: "storage.k8s.io", Version: "v1", Segment: "storageclasses", Kind: "StorageClass", Category: "storage"},

	// 访问控制（常用）
	{Key: "serviceaccounts", APIVersion: "v1", Version: "v1", Segment: "serviceaccounts", Kind: "ServiceAccount", Namespaced: true, Category: "access"},
	{Key: "roles", APIVersion: "rbac.authorization.k8s.io/v1", Group: "rbac.authorization.k8s.io", Version: "v1", Segment: "roles", Kind: "Role", Namespaced: true, Category: "access"},
	{Key: "rolebindings", APIVersion: "rbac.authorization.k8s.io/v1", Group: "rbac.authorization.k8s.io", Version: "v1", Segment: "rolebindings", Kind: "RoleBinding", Namespaced: true, Category: "access"},
	{Key: "clusterroles", APIVersion: "rbac.authorization.k8s.io/v1", Group: "rbac.authorization.k8s.io", Version: "v1", Segment: "clusterroles", Kind: "ClusterRole", Category: "access"},
	{Key: "clusterrolebindings", APIVersion: "rbac.authorization.k8s.io/v1", Group: "rbac.authorization.k8s.io", Version: "v1", Segment: "clusterrolebindings", Kind: "ClusterRoleBinding", Category: "access"},

	// 集群（常用）
	{Key: "namespaces", APIVersion: "v1", Version: "v1", Segment: "namespaces", Kind: "Namespace", Category: "cluster"},
	{Key: "nodes", APIVersion: "v1", Version: "v1", Segment: "nodes", Kind: "Node", Category: "cluster"},
	{Key: "events", APIVersion: "v1", Version: "v1", Segment: "events", Kind: "Event", Namespaced: true, Category: "cluster"},
	{Key: "customresourcedefinitions", APIVersion: "apiextensions.k8s.io/v1", Group: "apiextensions.k8s.io", Version: "v1", Segment: "customresourcedefinitions", Kind: "CustomResourceDefinition", Category: "cluster"},

	// 更多资源（不常用，收在最后）
	{Key: "jobs", APIVersion: "batch/v1", Group: "batch", Version: "v1", Segment: "jobs", Kind: "Job", Namespaced: true, Category: "more"},
	{Key: "cronjobs", APIVersion: "batch/v1", Group: "batch", Version: "v1", Segment: "cronjobs", Kind: "CronJob", Namespaced: true, Category: "more"},
	{Key: "replicasets", APIVersion: "apps/v1", Group: "apps", Version: "v1", Segment: "replicasets", Kind: "ReplicaSet", Namespaced: true, Category: "more"},
	{Key: "horizontalpodautoscalers", APIVersion: "autoscaling/v2", Group: "autoscaling", Version: "v2", Segment: "horizontalpodautoscalers", Kind: "HorizontalPodAutoscaler", Namespaced: true, Category: "more"},
	{Key: "poddisruptionbudgets", APIVersion: "policy/v1", Group: "policy", Version: "v1", Segment: "poddisruptionbudgets", Kind: "PodDisruptionBudget", Namespaced: true, Category: "more"},
	{Key: "replicationcontrollers", APIVersion: "v1", Version: "v1", Segment: "replicationcontrollers", Kind: "ReplicationController", Namespaced: true, Category: "more"},
	{Key: "podtemplates", APIVersion: "v1", Version: "v1", Segment: "podtemplates", Kind: "PodTemplate", Namespaced: true, Category: "more"},
	{Key: "controllerrevisions", APIVersion: "apps/v1", Group: "apps", Version: "v1", Segment: "controllerrevisions", Kind: "ControllerRevision", Namespaced: true, Category: "more"},
	{Key: "ingressclasses", APIVersion: "networking.k8s.io/v1", Group: "networking.k8s.io", Version: "v1", Segment: "ingressclasses", Kind: "IngressClass", Category: "more"},
	{Key: "csidrivers", APIVersion: "storage.k8s.io/v1", Group: "storage.k8s.io", Version: "v1", Segment: "csidrivers", Kind: "CSIDriver", Category: "more"},
	{Key: "csinodes", APIVersion: "storage.k8s.io/v1", Group: "storage.k8s.io", Version: "v1", Segment: "csinodes", Kind: "CSINode", Category: "more"},
	{Key: "csistoragecapacities", APIVersion: "storage.k8s.io/v1", Group: "storage.k8s.io", Version: "v1", Segment: "csistoragecapacities", Kind: "CSIStorageCapacity", Namespaced: true, Category: "more"},
	{Key: "volumeattachments", APIVersion: "storage.k8s.io/v1", Group: "storage.k8s.io", Version: "v1", Segment: "volumeattachments", Kind: "VolumeAttachment", Category: "more"},
	{Key: "apiservices", APIVersion: "apiregistration.k8s.io/v1", Group: "apiregistration.k8s.io", Version: "v1", Segment: "apiservices", Kind: "APIService", Category: "more"},
	{Key: "leases", APIVersion: "coordination.k8s.io/v1", Group: "coordination.k8s.io", Version: "v1", Segment: "leases", Kind: "Lease", Namespaced: true, Category: "more"},
	{Key: "priorityclasses", APIVersion: "scheduling.k8s.io/v1", Group: "scheduling.k8s.io", Version: "v1", Segment: "priorityclasses", Kind: "PriorityClass", Category: "more"},
	{Key: "runtimeclasses", APIVersion: "node.k8s.io/v1", Group: "node.k8s.io", Version: "v1", Segment: "runtimeclasses", Kind: "RuntimeClass", Category: "more"},
	{Key: "mutatingwebhookconfigurations", APIVersion: "admissionregistration.k8s.io/v1", Group: "admissionregistration.k8s.io", Version: "v1", Segment: "mutatingwebhookconfigurations", Kind: "MutatingWebhookConfiguration", Category: "more"},
	{Key: "validatingwebhookconfigurations", APIVersion: "admissionregistration.k8s.io/v1", Group: "admissionregistration.k8s.io", Version: "v1", Segment: "validatingwebhookconfigurations", Kind: "ValidatingWebhookConfiguration", Category: "more"},
	{Key: "certificatesigningrequests", APIVersion: "certificates.k8s.io/v1", Group: "certificates.k8s.io", Version: "v1", Segment: "certificatesigningrequests", Kind: "CertificateSigningRequest", Category: "more"},
}

func builtinKind(key string) (ResourceKind, bool) {
	for _, k := range builtinResourceKinds {
		if k.Key == key {
			return k, true
		}
	}
	return ResourceKind{}, false
}

func apiPrefix(group, version string) string {
	if group == "" {
		return "/api/" + version
	}
	return "/apis/" + group + "/" + version
}

func (k ResourceKind) collectionPath(namespace string) string {
	prefix := apiPrefix(k.Group, k.Version)
	if k.Namespaced && namespace != "" && namespace != "_all" {
		return prefix + "/namespaces/" + url.PathEscape(namespace) + "/" + k.Segment
	}
	return prefix + "/" + k.Segment
}

func (k ResourceKind) objectPath(namespace, name string) string {
	prefix := apiPrefix(k.Group, k.Version)
	if k.Namespaced && namespace != "" {
		return prefix + "/namespaces/" + url.PathEscape(namespace) + "/" + k.Segment + "/" + url.PathEscape(name)
	}
	return prefix + "/" + k.Segment + "/" + url.PathEscape(name)
}

func (k ResourceKind) emptyStatus() string {
	if k.Namespaced {
		return "命名空间"
	}
	return "集群级"
}

// CRDResourceKinds 通过 CRD 列表发现集群里安装的自定义资源。
// 每个 CRD 只取一个版本：优先 storage=true 的已服务版本，否则取第一个 served 版本。
func (c *Client) CRDResourceKinds(ctx context.Context) ([]ResourceKind, error) {
	resp, err := c.http.Get(ctx, "/apis/apiextensions.k8s.io/v1/customresourcedefinitions")
	if err != nil {
		return nil, err
	}
	if resp.Status == 403 {
		return nil, fmt.Errorf("RBAC 权限不足：当前身份不能读取 CustomResourceDefinition")
	}
	if resp.Status == 404 {
		return nil, fmt.Errorf("当前集群不支持 apiextensions.k8s.io/v1（K8s 版本过低）")
	}
	if err := resp.EnsureOK("读取 CRD 列表"); err != nil {
		return nil, err
	}
	var payload struct {
		Items []struct {
			Spec struct {
				Group string `json:"group"`
				Names struct {
					Kind   string `json:"kind"`
					Plural string `json:"plural"`
				} `json:"names"`
				Scope    string `json:"scope"`
				Versions []struct {
					Name    string `json:"name"`
					Served  bool   `json:"served"`
					Storage bool   `json:"storage"`
				} `json:"versions"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	out := make([]ResourceKind, 0, len(payload.Items))
	for _, item := range payload.Items {
		spec := item.Spec
		if spec.Group == "" || spec.Names.Plural == "" || spec.Names.Kind == "" {
			continue
		}
		version := ""
		for _, v := range spec.Versions {
			if v.Served && v.Storage {
				version = v.Name
				break
			}
		}
		if version == "" {
			for _, v := range spec.Versions {
				if v.Served {
					version = v.Name
					break
				}
			}
		}
		if version == "" {
			continue
		}
		out = append(out, ResourceKind{
			Key:        "crd." + spec.Group + "." + spec.Names.Plural,
			APIVersion: spec.Group + "/" + version,
			Group:      spec.Group,
			Version:    version,
			Segment:    spec.Names.Plural,
			Kind:       spec.Names.Kind,
			Namespaced: spec.Scope == "Namespaced",
			Category:   "custom",
			Custom:     true,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out, nil
}

// ResourceColumn 是资源列表里除「名称/命名空间/状态/年龄」之外的类型专属列。
type ResourceColumn struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// ResourceItem 是列表页的一行：固定字段 + 类型专属 values。
// 只返回摘要而不是完整对象，避免一次性把几百个 Pod 的 spec 全塞进浏览器。
type ResourceItem struct {
	Name       string            `json:"name"`
	Namespace  string            `json:"namespace"`
	Status     string            `json:"status"`
	StatusType string            `json:"statusType"`
	Age        string            `json:"age"`
	CreatedAt  string            `json:"createdAt"`
	Values     map[string]string `json:"values"`
	Labels     map[string]string `json:"labels,omitempty"`
	Warning    bool              `json:"warning"`
}

type ResourceList struct {
	Kind     ResourceKind     `json:"kind"`
	Columns  []ResourceColumn `json:"columns"`
	Items    []ResourceItem   `json:"items"`
	Warnings []string         `json:"warnings"`
}

// ListResources 读取资源集合。namespace 为空/_all 时跨命名空间读取（集群级资源忽略该参数）。
func (c *Client) ListResources(ctx context.Context, kind ResourceKind, namespace, labelSelector string) ([]map[string]any, error) {
	path := kind.collectionPath(namespace)
	if strings.TrimSpace(labelSelector) != "" {
		path += "?labelSelector=" + url.QueryEscape(labelSelector)
	}
	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	switch resp.Status {
	case 403:
		return nil, fmt.Errorf("RBAC 权限不足：当前身份不能读取 %s", kind.Kind)
	case 404:
		return nil, fmt.Errorf("当前集群不支持 %s（%s）", kind.Kind, kind.APIVersion)
	}
	if err := resp.EnsureOK("读取 " + kind.Kind + " 列表"); err != nil {
		return nil, err
	}
	var payload struct {
		Items []map[string]any `json:"items"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	return payload.Items, nil
}

// GetResource 返回单个资源的原始对象（去掉 managedFields）。
func (c *Client) GetResource(ctx context.Context, kind ResourceKind, namespace, name string) (map[string]any, error) {
	resp, err := c.http.Get(ctx, kind.objectPath(namespace, name))
	if err != nil {
		return nil, err
	}
	if resp.Status == 404 {
		return nil, fmt.Errorf("%w：%s %s", ErrResourceNotFound, kind.Kind, qualifiedName(namespace, name))
	}
	if resp.Status == 403 {
		return nil, fmt.Errorf("RBAC 权限不足：当前身份不能读取 %s", kind.Kind)
	}
	if err := resp.EnsureOK("读取 " + kind.Kind); err != nil {
		return nil, err
	}
	var obj map[string]any
	if err := resp.JSON(&obj); err != nil {
		return nil, err
	}
	stripManagedFields(obj)
	return obj, nil
}

// ResourceYAML 把资源对象序列化成 YAML，供界面查看/编辑。
func (c *Client) ResourceYAML(ctx context.Context, kind ResourceKind, namespace, name string) (string, error) {
	obj, err := c.GetResource(ctx, kind, namespace, name)
	if err != nil {
		return "", err
	}
	out, err := yaml.Marshal(obj)
	if err != nil {
		return "", fmt.Errorf("序列化 YAML 失败: %w", err)
	}
	return string(out), nil
}

// CreateResourceYAML 用用户编辑的 YAML 创建资源。
// apiVersion / kind 强制按当前资源类型校正，避免贴错对象写到别的集合里。
func (c *Client) CreateResourceYAML(ctx context.Context, kind ResourceKind, namespace, manifest string) (string, error) {
	obj, err := decodeManifest(manifest)
	if err != nil {
		return "", err
	}
	ns, err := normalizeManifest(obj, kind, namespace)
	if err != nil {
		return "", err
	}
	name := objName(obj)
	if meta, ok := obj["metadata"].(map[string]any); ok {
		delete(meta, "resourceVersion")
		delete(meta, "uid")
		delete(meta, "creationTimestamp")
		delete(meta, "generation")
		delete(meta, "managedFields")
	}
	delete(obj, "status")
	resp, err := c.http.PostJSON(ctx, kind.collectionPath(ns), obj)
	if err != nil {
		return "", err
	}
	if resp.Status == 409 {
		return "", fmt.Errorf("%s %s 已存在", kind.Kind, qualifiedName(ns, name))
	}
	if resp.Status == 403 {
		return "", fmt.Errorf("RBAC 权限不足：当前身份不能创建 %s", kind.Kind)
	}
	if err := resp.EnsureOK("创建 " + kind.Kind); err != nil {
		return "", err
	}
	return name, nil
}

// UpdateResourceYAML 用 PUT 覆盖资源。YAML 里没有 resourceVersion 时先读一次旧对象补上，
// 这样从「查看 YAML」复制出来、手改过的内容也能直接保存，不必要求用户理解乐观锁。
func (c *Client) UpdateResourceYAML(ctx context.Context, kind ResourceKind, namespace, name, manifest string) error {
	obj, err := decodeManifest(manifest)
	if err != nil {
		return err
	}
	ns, err := normalizeManifest(obj, kind, namespace)
	if err != nil {
		return err
	}
	if got := objName(obj); got != name {
		return fmt.Errorf("YAML 里的 metadata.name 是 %q，与要更新的 %q 不一致", got, name)
	}
	meta, _ := obj["metadata"].(map[string]any)
	if meta == nil {
		return fmt.Errorf("YAML 缺少 metadata")
	}
	if strings.TrimSpace(objStr(meta, "resourceVersion")) == "" {
		existing, err := c.GetResource(ctx, kind, ns, name)
		if err != nil {
			return err
		}
		if rv := objStr(existing, "metadata", "resourceVersion"); rv != "" {
			meta["resourceVersion"] = rv
		}
	}
	resp, err := c.http.Do(ctx, http.MethodPut, kind.objectPath(ns, name), obj)
	if err != nil {
		return err
	}
	if resp.Status == 409 {
		return fmt.Errorf("%s 已被其他人修改，请刷新 YAML 后重试", kind.Kind)
	}
	if resp.Status == 403 {
		return fmt.Errorf("RBAC 权限不足：当前身份不能更新 %s", kind.Kind)
	}
	return resp.EnsureOK("更新 " + kind.Kind)
}

func decodeManifest(manifest string) (map[string]any, error) {
	var obj map[string]any
	if err := yaml.Unmarshal([]byte(manifest), &obj); err != nil {
		return nil, fmt.Errorf("YAML 解析失败：%w", err)
	}
	if len(obj) == 0 {
		return nil, fmt.Errorf("YAML 内容为空")
	}
	return obj, nil
}

func normalizeManifest(obj map[string]any, kind ResourceKind, namespace string) (string, error) {
	obj["apiVersion"] = kind.APIVersion
	obj["kind"] = kind.Kind
	meta, ok := obj["metadata"].(map[string]any)
	if !ok {
		return "", fmt.Errorf("YAML 缺少 metadata")
	}
	name := strings.TrimSpace(objStr(meta, "name"))
	if name == "" {
		return "", fmt.Errorf("YAML 缺少 metadata.name")
	}
	if !kind.Namespaced {
		delete(meta, "namespace")
		return "", nil
	}
	// 显式传入的 namespace（界面下拉框）优先于 YAML 里的值；
	// 都没给时回落到 default，行为与 kubectl -n 一致。
	ns := strings.TrimSpace(namespace)
	if ns == "" || ns == "_all" {
		ns = strings.TrimSpace(objStr(meta, "namespace"))
	}
	if ns == "" {
		ns = "default"
	}
	meta["namespace"] = ns
	return ns, nil
}

func stripManagedFields(obj map[string]any) {
	if meta, ok := obj["metadata"].(map[string]any); ok {
		delete(meta, "managedFields")
	}
}

// DeleteResource 删除任意资源。Pod 被控制器管理的会被立即重建，这与 kubectl delete 一致。
func (c *Client) DeleteResource(ctx context.Context, kind ResourceKind, namespace, name string) error {
	path := kind.objectPath(namespace, name) + "?propagationPolicy=Background"
	resp, err := c.http.Do(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	if resp.Status == 404 {
		return nil
	}
	if resp.Status == 403 {
		return fmt.Errorf("RBAC 权限不足：当前身份不能删除 %s", kind.Kind)
	}
	return resp.EnsureOK("删除 " + kind.Kind)
}

// ScaleResource 修改工作负载副本数（Deployment / StatefulSet / ReplicaSet / RC）。
func (c *Client) ScaleResource(ctx context.Context, kind ResourceKind, namespace, name string, replicas int) error {
	if replicas < 0 || replicas > 200 {
		return fmt.Errorf("副本数必须在 0-200 之间")
	}
	body := map[string]any{"spec": map[string]any{"replicas": replicas}}
	resp, err := c.http.DoWithContentType(ctx, "PATCH", kind.objectPath(namespace, name), body, "application/merge-patch+json")
	if err != nil {
		return err
	}
	if resp.Status == 403 {
		return fmt.Errorf("RBAC 权限不足：当前身份不能修改 %s 的副本数", kind.Kind)
	}
	return resp.EnsureOK("调整副本数")
}

// RestartResource 通过改 Pod 模板的 annotation 触发滚动重启。
func (c *Client) RestartResource(ctx context.Context, kind ResourceKind, namespace, name string) error {
	body := map[string]any{
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{
					"annotations": map[string]string{
						"devops.pcxx/restartedAt": time.Now().UTC().Format(time.RFC3339),
					},
				},
			},
		},
	}
	resp, err := c.http.DoWithContentType(ctx, "PATCH", kind.objectPath(namespace, name), body, "application/strategic-merge-patch+json")
	if err != nil {
		return err
	}
	if resp.Status == 403 {
		return fmt.Errorf("RBAC 权限不足：当前身份不能重启 %s", kind.Kind)
	}
	return resp.EnsureOK("触发滚动重启")
}

// ObjectEvents 读取与某个对象相关的事件（按 involvedObject 过滤）。
func (c *Client) ObjectEvents(ctx context.Context, kind ResourceKind, namespace, name string) ([]EventView, error) {
	fieldSelector := "involvedObject.name=" + name + ",involvedObject.kind=" + kind.Kind
	path := "/api/v1/events"
	if kind.Namespaced && namespace != "" {
		path = "/api/v1/namespaces/" + url.PathEscape(namespace) + "/events"
	}
	path += "?fieldSelector=" + url.QueryEscape(fieldSelector)
	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("读取对象事件"); err != nil {
		return nil, err
	}
	var payload struct {
		Items []struct {
			Metadata struct {
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			InvolvedObject struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"involvedObject"`
			Type          string `json:"type"`
			Reason        string `json:"reason"`
			Message       string `json:"message"`
			Count         int    `json:"count"`
			LastTimestamp string `json:"lastTimestamp"`
			EventTime     string `json:"eventTime"`
		} `json:"items"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	out := make([]EventView, 0, len(payload.Items))
	for _, e := range payload.Items {
		seen := e.LastTimestamp
		if seen == "" {
			seen = e.EventTime
		}
		out = append(out, EventView{
			Namespace: e.Metadata.Namespace, Kind: e.InvolvedObject.Kind, Name: e.InvolvedObject.Name,
			Type: e.Type, Reason: e.Reason, Message: e.Message, Count: e.Count, LastSeen: seen,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastSeen > out[j].LastSeen })
	return out, nil
}

// ── 列表摘要 ─────────────────────────────────────────────────────

func qualifiedName(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "/" + name
}

func objName(obj map[string]any) string {
	return objStr(obj, "metadata", "name")
}

func objNamespace(obj map[string]any) string {
	return objStr(obj, "metadata", "namespace")
}

func objCreatedAt(obj map[string]any) string {
	return objStr(obj, "metadata", "creationTimestamp")
}

func objLabels(obj map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range digMap(obj, "metadata", "labels") {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

// summarize 把完整对象压成一行摘要 + 类型专属列。
func summarize(kind ResourceKind, obj map[string]any) ResourceItem {
	status, values, warning := summarizeObject(kind, obj)
	age := ""
	created := objCreatedAt(obj)
	if t, err := time.Parse(time.RFC3339, created); err == nil {
		age = humanAge(time.Since(t))
	}
	if status == "" {
		status = "Active"
	}
	return ResourceItem{
		Name: objName(obj), Namespace: objNamespace(obj), Status: status,
		StatusType: tagType(status), Age: age, CreatedAt: created,
		Values: values, Labels: objLabels(obj), Warning: warning,
	}
}

func summarizeObject(kind ResourceKind, obj map[string]any) (string, map[string]string, bool) {
	v := map[string]string{}
	set := func(key, value string) {
		if strings.TrimSpace(value) != "" {
			v[key] = value
		}
	}
	switch kind.Key {
	case "pods":
		phase := objStr(obj, "status", "phase")
		reason := podWaitingReason(obj)
		status := phase
		if reason != "" {
			status = reason
		}
		if objStr(obj, "metadata", "deletionTimestamp") != "" {
			status = "Terminating"
		}
		ready, total, restarts := 0, 0, 0
		for _, raw := range digSlice(obj, "status", "containerStatuses") {
			cs, _ := raw.(map[string]any)
			if cs == nil {
				continue
			}
			total++
			if b, _ := cs["ready"].(bool); b {
				ready++
			}
			restarts += objInt(cs, "restartCount")
		}
		set("ready", fmt.Sprintf("%d/%d", ready, total))
		set("restarts", strconv.Itoa(restarts))
		set("node", objStr(obj, "spec", "nodeName"))
		set("ip", objStr(obj, "status", "podIP"))
		// 容器名不进表格列，但日志/终端入口需要它，随摘要一起返回省一次对象读取。
		names := make([]string, 0)
		for _, raw := range digSlice(obj, "spec", "containers") {
			container, _ := raw.(map[string]any)
			if name := objStr(container, "name"); name != "" {
				names = append(names, name)
			}
		}
		set("containers", strings.Join(names, ","))
		// Phase=Running 但容器未就绪（CrashLoopBackOff / 探针失败）同样是异常。
		warning := (phase != "Running" && phase != "Succeeded") || reason != "" || (total > 0 && ready < total)
		return status, v, warning

	case "deployments":
		desired := objInt(obj, "spec", "replicas")
		if _, ok := digAny(obj, "spec", "replicas"); !ok {
			desired = 1
		}
		ready := objInt(obj, "status", "readyReplicas")
		updated := objInt(obj, "status", "updatedReplicas")
		set("ready", fmt.Sprintf("%d/%d", ready, desired))
		set("replicas", strconv.Itoa(desired))
		set("updated", strconv.Itoa(updated))
		set("image", firstImage(obj))
		status, warning := workloadStatus(desired, ready)
		return status, v, warning

	case "statefulsets":
		desired := objInt(obj, "spec", "replicas")
		if _, ok := digAny(obj, "spec", "replicas"); !ok {
			desired = 1
		}
		ready := objInt(obj, "status", "readyReplicas")
		set("ready", fmt.Sprintf("%d/%d", ready, desired))
		set("replicas", strconv.Itoa(desired))
		set("updated", strconv.Itoa(objInt(obj, "status", "updatedReplicas")))
		set("image", firstImage(obj))
		status, warning := workloadStatus(desired, ready)
		return status, v, warning

	case "daemonsets":
		desired := objInt(obj, "status", "desiredNumberScheduled")
		ready := objInt(obj, "status", "numberReady")
		set("ready", fmt.Sprintf("%d/%d", ready, desired))
		set("available", strconv.Itoa(objInt(obj, "status", "numberAvailable")))
		set("image", firstImage(obj))
		status, warning := workloadStatus(desired, ready)
		if desired == 0 {
			status, warning = "NoSchedule", false
		}
		return status, v, warning

	case "replicasets", "replicationcontrollers":
		desired := objInt(obj, "spec", "replicas")
		ready := objInt(obj, "status", "readyReplicas")
		if kind.Key == "replicationcontrollers" {
			ready = objInt(obj, "status", "readyReplicas")
		}
		set("ready", fmt.Sprintf("%d/%d", ready, desired))
		set("replicas", strconv.Itoa(desired))
		set("image", firstImage(obj))
		status, warning := workloadStatus(desired, ready)
		return status, v, warning

	case "jobs":
		succeeded := objInt(obj, "status", "succeeded")
		failed := objInt(obj, "status", "failed")
		active := objInt(obj, "status", "active")
		completions := objInt(obj, "spec", "completions")
		if completions == 0 {
			completions = 1
		}
		status := "Running"
		if objInt(obj, "spec", "suspend") == 1 {
			status = "Suspended"
		} else if failed > 0 {
			status = "Failed"
		} else if succeeded >= completions {
			status = "Complete"
		} else if active == 0 {
			status = "Pending"
		}
		set("completions", fmt.Sprintf("%d/%d", succeeded, completions))
		set("active", strconv.Itoa(active))
		if failed > 0 {
			set("failed", strconv.Itoa(failed))
		}
		set("duration", jobDuration(obj))
		return status, v, status == "Failed"

	case "cronjobs":
		status := "Idle"
		suspended := objBool(obj, "spec", "suspend")
		active := len(digSlice(obj, "status", "active"))
		switch {
		case suspended:
			status = "Suspended"
		case active > 0:
			status = "Active"
		}
		set("schedule", objStr(obj, "spec", "schedule"))
		set("suspend", boolLabel(suspended))
		set("lastSchedule", objStr(obj, "status", "lastScheduleTime"))
		return status, v, false

	case "services":
		svcType := objStr(obj, "spec", "type")
		status := "Active"
		if svcType == "LoadBalancer" && len(digSlice(obj, "status", "loadBalancer", "ingress")) == 0 {
			status = "Pending"
		}
		set("type", svcType)
		set("clusterIP", objStr(obj, "spec", "clusterIP"))
		set("externalIP", serviceExternalIP(obj))
		set("ports", servicePorts(obj))
		return status, v, false

	case "endpoints":
		count := 0
		for _, raw := range digSlice(obj, "subsets") {
			subset, _ := raw.(map[string]any)
			if subset == nil {
				continue
			}
			count += len(digSlice(subset, "addresses"))
		}
		status := "Active"
		if count == 0 {
			status = "Empty"
		}
		set("endpoints", strconv.Itoa(count))
		set("ports", endpointsPorts(obj))
		return status, v, false

	case "endpointslices":
		count := len(digSlice(obj, "endpoints"))
		set("endpoints", strconv.Itoa(count))
		set("addressType", objStr(obj, "addressType"))
		return "Active", v, false

	case "ingresses":
		hosts := ingressHosts(obj)
		set("hosts", hosts)
		set("class", objStr(obj, "spec", "ingressClassName"))
		set("address", ingressAddress(obj))
		set("paths", strconv.Itoa(ingressPathCount(obj)))
		status := "Active"
		if ingressAddress(obj) == "" {
			status = "Pending"
		}
		return status, v, false

	case "ingressclasses":
		set("controller", objStr(obj, "spec", "controller"))
		set("defaultClass", boolLabel(annotation(obj, "ingressclass.kubernetes.io/is-default-class") == "true"))
		return "Active", v, false

	case "networkpolicies":
		set("policyTypes", strings.Join(stringSlice(obj, "spec", "policyTypes"), ","))
		set("podSelector", selectorLabel(digMap(obj, "spec", "podSelector")))
		return "Active", v, false

	case "configmaps":
		keys := sortedKeys(digMap(obj, "data"))
		set("keys", strconv.Itoa(len(keys)))
		set("dataKeys", joinTruncated(keys, 6))
		return "Active", v, false

	case "secrets":
		keys := sortedKeys(digMap(obj, "data"))
		set("secretType", objStr(obj, "type"))
		set("keys", strconv.Itoa(len(keys)))
		return "Active", v, false

	case "serviceaccounts":
		set("secrets", strconv.Itoa(len(digSlice(obj, "secrets"))))
		set("imagePullSecrets", strconv.Itoa(len(digSlice(obj, "imagePullSecrets"))))
		return "Active", v, false

	case "roles", "clusterroles":
		rules := digSlice(obj, "rules")
		set("rules", strconv.Itoa(len(rules)))
		set("verbs", joinTruncated(roleVerbs(rules), 8))
		return "Active", v, false

	case "rolebindings", "clusterrolebindings":
		set("roleRef", objStr(obj, "roleRef", "kind")+" "+objStr(obj, "roleRef", "name"))
		set("subjects", subjectSummary(obj))
		return "Active", v, false

	case "persistentvolumeclaims":
		phase := objStr(obj, "status", "phase")
		set("capacity", objStr(obj, "status", "capacity", "storage"))
		set("accessModes", strings.Join(stringSlice(obj, "spec", "accessModes"), ","))
		set("storageClass", objStr(obj, "spec", "storageClassName"))
		set("volume", objStr(obj, "spec", "volumeName"))
		return phase, v, phase == "Pending" || phase == "Lost"

	case "persistentvolumes":
		phase := objStr(obj, "status", "phase")
		set("capacity", objStr(obj, "spec", "capacity", "storage"))
		set("accessModes", strings.Join(stringSlice(obj, "spec", "accessModes"), ","))
		set("reclaimPolicy", objStr(obj, "spec", "persistentVolumeReclaimPolicy"))
		set("storageClass", objStr(obj, "spec", "storageClassName"))
		claim := objStr(obj, "spec", "claimRef", "namespace") + "/" + objStr(obj, "spec", "claimRef", "name")
		set("claim", strings.Trim(claim, "/"))
		return phase, v, phase == "Failed" || phase == "Released"

	case "storageclasses":
		set("provisioner", objStr(obj, "provisioner"))
		set("reclaimPolicy", objStr(obj, "reclaimPolicy"))
		set("bindingMode", objStr(obj, "volumeBindingMode"))
		set("defaultClass", boolLabel(annotation(obj, "storageclass.kubernetes.io/is-default-class") == "true"))
		return "Active", v, false

	case "csidrivers":
		set("attachRequired", boolLabel(objBool(obj, "spec", "attachRequired")))
		set("podInfoOnMount", boolLabel(objBool(obj, "spec", "podInfoOnMount")))
		return "Active", v, false

	case "namespaces":
		return objStr(obj, "status", "phase"), v, false

	case "nodes":
		status := "NotReady"
		for _, raw := range digSlice(obj, "status", "conditions") {
			cond, _ := raw.(map[string]any)
			if objStr(cond, "type") == "Ready" && objStr(cond, "status") == "True" {
				status = "Ready"
			}
		}
		if objBool(obj, "spec", "unschedulable") {
			status += " / 已封锁"
		}
		set("roles", nodeRoles(obj))
		set("version", objStr(obj, "status", "nodeInfo", "kubeletVersion"))
		set("cpu", objStr(obj, "status", "capacity", "cpu"))
		set("memory", objStr(obj, "status", "capacity", "memory"))
		set("nodeIP", nodeInternalIP(obj))
		return status, v, status != "Ready"

	case "events":
		status := objStr(obj, "type")
		set("reason", objStr(obj, "reason"))
		set("object", objStr(obj, "involvedObject", "kind")+" "+objStr(obj, "involvedObject", "name"))
		set("message", objStr(obj, "message"))
		count := objInt(obj, "count")
		if count > 0 {
			set("count", strconv.Itoa(count))
		}
		return status, v, status == "Warning"

	case "horizontalpodautoscalers":
		set("targets", hpaTargets(obj))
		set("min", strconv.Itoa(objInt(obj, "spec", "minReplicas")))
		set("max", strconv.Itoa(objInt(obj, "spec", "maxReplicas")))
		set("current", strconv.Itoa(objInt(obj, "status", "currentReplicas")))
		return "Active", v, false

	case "poddisruptionbudgets":
		set("minAvailable", objStr(obj, "spec", "minAvailable"))
		set("maxUnavailable", objStr(obj, "spec", "maxUnavailable"))
		set("allowed", strconv.Itoa(objInt(obj, "status", "disruptionsAllowed")))
		set("healthy", fmt.Sprintf("%d/%d", objInt(obj, "status", "currentHealthy"), objInt(obj, "status", "desiredHealthy")))
		return "Active", v, false

	case "resourcequotas":
		hard := digMap(obj, "spec", "hard")
		set("hard", joinTruncated(mapKeys(hard), 6))
		set("used", joinTruncated(mapKeys(digMap(obj, "status", "used")), 6))
		return "Active", v, false

	case "limitranges":
		set("limits", strconv.Itoa(len(digSlice(obj, "spec", "limits"))))
		set("types", joinTruncated(limitRangeTypes(obj), 4))
		return "Active", v, false

	case "podtemplates":
		set("containers", strconv.Itoa(len(digSlice(obj, "template", "spec", "containers"))))
		return "Active", v, false

	case "controllerrevisions":
		set("revision", strconv.Itoa(objInt(obj, "revision")))
		return "Active", v, false

	case "csistoragecapacities":
		set("storageClass", objStr(obj, "storageClassName"))
		if capacity := objStr(obj, "capacity"); capacity != "" {
			set("capacity", capacity)
		}
		return "Active", v, false

	case "csinodes":
		set("drivers", strconv.Itoa(len(digSlice(obj, "spec", "drivers"))))
		return "Active", v, false

	case "volumeattachments":
		attached := objBool(obj, "spec", "attached")
		set("node", objStr(obj, "spec", "nodeName"))
		set("attached", boolLabel(attached))
		if attached {
			return "Attached", v, false
		}
		return "Detached", v, true

	case "leases":
		set("holder", objStr(obj, "spec", "holderIdentity"))
		return "Active", v, false

	case "priorityclasses":
		set("value", strconv.Itoa(objInt(obj, "value")))
		set("globalDefault", boolLabel(objBool(obj, "globalDefault")))
		return "Active", v, false

	case "runtimeclasses":
		set("handler", objStr(obj, "handler"))
		return "Active", v, false

	case "mutatingwebhookconfigurations", "validatingwebhookconfigurations":
		set("webhooks", strconv.Itoa(len(digSlice(obj, "webhooks"))))
		return "Active", v, false

	case "certificatesigningrequests":
		approved, denied := false, false
		for _, raw := range digSlice(obj, "status", "conditions") {
			cond, _ := raw.(map[string]any)
			if objStr(cond, "status") != "True" {
				continue
			}
			switch objStr(cond, "type") {
			case "Approved":
				approved = true
			case "Denied":
				denied = true
			}
		}
		set("signer", objStr(obj, "spec", "signerName"))
		switch {
		case denied:
			return "Denied", v, true
		case approved:
			return "Approved", v, false
		default:
			return "Pending", v, true
		}

	case "apiservices":
		set("service", objStr(obj, "spec", "service", "name"))
		set("version", objStr(obj, "spec", "version"))
		available := true
		for _, raw := range digSlice(obj, "status", "conditions") {
			cond, _ := raw.(map[string]any)
			if objStr(cond, "type") == "Available" {
				available = objStr(cond, "status") == "True"
			}
		}
		if available {
			return "Available", v, false
		}
		return "Unavailable", v, true

	case "customresourcedefinitions":
		versions := crdVersions(obj)
		set("group", objStr(obj, "spec", "group"))
		set("scope", objStr(obj, "spec", "scope"))
		set("versions", strings.Join(versions, ","))
		established := false
		for _, raw := range digSlice(obj, "status", "conditions") {
			cond, _ := raw.(map[string]any)
			if objStr(cond, "type") == "Established" && objStr(cond, "status") == "True" {
				established = true
			}
		}
		status := "NotEstablished"
		if established {
			status = "Established"
		}
		return status, v, !established

	default:
		// 自定义资源没有固定 schema：有 status.phase 就用它，否则看 Ready 条件。
		if phase := objStr(obj, "status", "phase"); phase != "" {
			return phase, v, false
		}
		for _, raw := range digSlice(obj, "status", "conditions") {
			cond, _ := raw.(map[string]any)
			switch objStr(cond, "type") {
			case "Ready", "Available", "Established":
				if objStr(cond, "status") == "True" {
					return "Ready", v, false
				}
				return "NotReady", v, true
			}
		}
		return "Active", v, false
	}
}

// columnsFor 返回某种资源的类型专属列；固定列（名称/命名空间/状态/年龄）由前端渲染。
func columnsFor(kind ResourceKind) []ResourceColumn {
	col := func(pairs ...string) []ResourceColumn {
		out := make([]ResourceColumn, 0, len(pairs)/2)
		for i := 0; i+1 < len(pairs); i += 2 {
			out = append(out, ResourceColumn{Key: pairs[i], Label: pairs[i+1]})
		}
		return out
	}
	switch kind.Key {
	case "pods":
		return col("ready", "就绪", "restarts", "重启", "node", "节点", "ip", "Pod IP")
	case "deployments", "statefulsets", "replicasets", "replicationcontrollers":
		return col("ready", "就绪", "image", "镜像")
	case "daemonsets":
		return col("ready", "就绪", "available", "可用", "image", "镜像")
	case "jobs":
		return col("completions", "完成", "active", "运行中", "duration", "耗时")
	case "cronjobs":
		return col("schedule", "调度", "suspend", "暂停", "lastSchedule", "上次调度")
	case "services":
		return col("type", "类型", "clusterIP", "Cluster IP", "ports", "端口", "externalIP", "外部 IP")
	case "endpoints":
		return col("endpoints", "地址数", "ports", "端口")
	case "endpointslices":
		return col("endpoints", "端点", "addressType", "地址类型")
	case "ingresses":
		return col("hosts", "域名", "class", "IngressClass", "address", "入口地址")
	case "ingressclasses":
		return col("controller", "控制器", "defaultClass", "默认")
	case "networkpolicies":
		return col("policyTypes", "策略类型", "podSelector", "Pod 选择器")
	case "configmaps":
		return col("keys", "键数量", "dataKeys", "键")
	case "secrets":
		return col("secretType", "类型", "keys", "键数量")
	case "serviceaccounts":
		return col("secrets", "Secrets", "imagePullSecrets", "拉取密钥")
	case "roles", "clusterroles":
		return col("rules", "规则数", "verbs", "动词")
	case "rolebindings", "clusterrolebindings":
		return col("roleRef", "角色", "subjects", "主体")
	case "persistentvolumeclaims":
		return col("capacity", "容量", "accessModes", "访问模式", "storageClass", "StorageClass")
	case "persistentvolumes":
		return col("capacity", "容量", "accessModes", "访问模式", "reclaimPolicy", "回收策略", "claim", "绑定")
	case "storageclasses":
		return col("provisioner", "Provisioner", "reclaimPolicy", "回收策略", "bindingMode", "绑定模式", "defaultClass", "默认")
	case "csidrivers":
		return col("attachRequired", "Attach", "podInfoOnMount", "PodInfo")
	case "csinodes":
		return col("drivers", "驱动数")
	case "csistoragecapacities":
		return col("storageClass", "StorageClass", "capacity", "容量")
	case "volumeattachments":
		return col("node", "节点", "attached", "已挂载")
	case "podtemplates":
		return col("containers", "容器数")
	case "controllerrevisions":
		return col("revision", "修订版本")
	case "nodes":
		return col("roles", "角色", "version", "版本", "cpu", "CPU", "memory", "内存", "nodeIP", "内网 IP")
	case "events":
		return col("reason", "原因", "object", "对象", "message", "消息", "count", "次数")
	case "horizontalpodautoscalers":
		return col("targets", "指标", "min", "最小", "max", "最大", "current", "当前")
	case "poddisruptionbudgets":
		return col("minAvailable", "最小可用", "maxUnavailable", "最大不可用", "allowed", "允许驱逐", "healthy", "健康")
	case "resourcequotas":
		return col("hard", "配额项", "used", "已用项")
	case "limitranges":
		return col("limits", "限制数", "types", "类型")
	case "customresourcedefinitions":
		return col("group", "API 组", "scope", "作用域", "versions", "版本")
	case "apiservices":
		return col("service", "服务", "version", "版本")
	case "leases":
		return col("holder", "持有者")
	case "priorityclasses":
		return col("value", "值", "globalDefault", "全局默认")
	case "runtimeclasses":
		return col("handler", "Handler")
	case "mutatingwebhookconfigurations", "validatingwebhookconfigurations":
		return col("webhooks", "Webhook 数")
	case "certificatesigningrequests":
		return col("signer", "签名者")
	}
	return nil
}

// ── 小工具 ───────────────────────────────────────────────────────

func humanAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	default:
		return fmt.Sprintf("%dy", int(d.Hours()/24/365))
	}
}

// tagType 把状态文案映射成 Element Plus 的 tag 类型。
func tagType(status string) string {
	s := strings.ToLower(status)
	switch {
	case s == "":
		return "info"
	case strings.Contains(s, "notready") || strings.Contains(s, "fail") || strings.Contains(s, "error") ||
		strings.Contains(s, "backoff") || strings.Contains(s, "crash") || strings.Contains(s, "lost") ||
		strings.Contains(s, "unavailable") || strings.Contains(s, "evicted") || strings.Contains(s, "notestablished") ||
		strings.Contains(s, "denied"):
		return "danger"
	case strings.Contains(s, "pending") || strings.Contains(s, "progress") || strings.Contains(s, "terminat") ||
		strings.Contains(s, "suspend") || strings.Contains(s, "unknown") || strings.Contains(s, "empty"):
		return "warning"
	case strings.Contains(s, "running") || strings.Contains(s, "ready") || strings.Contains(s, "active") ||
		strings.Contains(s, "complete") || strings.Contains(s, "succeeded") || s == "bound" ||
		s == "available" || s == "established" || s == "attached" || s == "approved":
		return "success"
	default:
		return "info"
	}
}

func workloadStatus(desired, ready int) (string, bool) {
	if desired == 0 {
		return "Stopped", false
	}
	if ready >= desired {
		return "Ready", false
	}
	if ready == 0 {
		return "Unavailable", true
	}
	return "Progressing", true
}

func podWaitingReason(obj map[string]any) string {
	statuses := append(digSlice(obj, "status", "initContainerStatuses"), digSlice(obj, "status", "containerStatuses")...)
	for _, raw := range statuses {
		cs, _ := raw.(map[string]any)
		if cs == nil {
			continue
		}
		if reason := objStr(cs, "state", "waiting", "reason"); reason != "" {
			return reason
		}
	}
	return ""
}

func firstImage(obj map[string]any) string {
	for _, raw := range digSlice(obj, "spec", "template", "spec", "containers") {
		ct, _ := raw.(map[string]any)
		if img := objStr(ct, "image"); img != "" {
			return img
		}
	}
	// Pod 没有 template，容器直接在 spec.containers。
	for _, raw := range digSlice(obj, "spec", "containers") {
		ct, _ := raw.(map[string]any)
		if img := objStr(ct, "image"); img != "" {
			return img
		}
	}
	return ""
}

func jobDuration(obj map[string]any) string {
	start := objStr(obj, "status", "startTime")
	end := objStr(obj, "status", "completionTime")
	if start == "" {
		return ""
	}
	startAt, err := time.Parse(time.RFC3339, start)
	if err != nil {
		return ""
	}
	endAt := time.Now()
	if end != "" {
		if parsed, err := time.Parse(time.RFC3339, end); err == nil {
			endAt = parsed
		}
	}
	return humanAge(endAt.Sub(startAt))
}

func serviceExternalIP(obj map[string]any) string {
	ips := stringSlice(obj, "spec", "externalIPs")
	for _, raw := range digSlice(obj, "status", "loadBalancer", "ingress") {
		lb, _ := raw.(map[string]any)
		if ip := objStr(lb, "ip"); ip != "" {
			ips = append(ips, ip)
		} else if host := objStr(lb, "hostname"); host != "" {
			ips = append(ips, host)
		}
	}
	return strings.Join(ips, ",")
}

func servicePorts(obj map[string]any) string {
	ports := make([]string, 0)
	for _, raw := range digSlice(obj, "spec", "ports") {
		port, _ := raw.(map[string]any)
		p := objStr(port, "port")
		if target := objStr(port, "targetPort"); target != "" {
			p += "→" + target
		}
		if proto := objStr(port, "protocol"); proto != "" && proto != "TCP" {
			p += "/" + proto
		}
		if nodePort := objStr(port, "nodePort"); nodePort != "" {
			p += "(node " + nodePort + ")"
		}
		ports = append(ports, p)
	}
	return strings.Join(ports, ", ")
}

func endpointsPorts(obj map[string]any) string {
	ports := make([]string, 0)
	for _, raw := range digSlice(obj, "subsets") {
		subset, _ := raw.(map[string]any)
		for _, rawPort := range digSlice(subset, "ports") {
			port, _ := rawPort.(map[string]any)
			p := objStr(port, "port")
			if name := objStr(port, "name"); name != "" {
				p = name + ":" + p
			}
			if p != "" {
				ports = append(ports, p)
			}
		}
	}
	return joinTruncated(uniqueStrings(ports), 4)
}

func ingressHosts(obj map[string]any) string {
	hosts := make([]string, 0)
	for _, raw := range digSlice(obj, "spec", "rules") {
		rule, _ := raw.(map[string]any)
		host := objStr(rule, "host")
		if host == "" {
			host = "*"
		}
		hosts = append(hosts, host)
	}
	return joinTruncated(uniqueStrings(hosts), 4)
}

func ingressAddress(obj map[string]any) string {
	out := make([]string, 0)
	for _, raw := range digSlice(obj, "status", "loadBalancer", "ingress") {
		lb, _ := raw.(map[string]any)
		if ip := objStr(lb, "ip"); ip != "" {
			out = append(out, ip)
		} else if host := objStr(lb, "hostname"); host != "" {
			out = append(out, host)
		}
	}
	return strings.Join(uniqueStrings(out), ",")
}

func ingressPathCount(obj map[string]any) int {
	count := 0
	for _, raw := range digSlice(obj, "spec", "rules") {
		rule, _ := raw.(map[string]any)
		for _, rawPath := range digSlice(rule, "http", "paths") {
			if rawPath != nil {
				count++
			}
		}
	}
	return count
}

func selectorLabel(selector map[string]any) string {
	labels, _ := selector["matchLabels"].(map[string]any)
	keys := make([]string, 0, len(labels))
	for k, v := range labels {
		keys = append(keys, k+"="+scalarString(v))
	}
	sort.Strings(keys)
	return joinTruncated(keys, 3)
}

func roleVerbs(rules []any) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	for _, raw := range rules {
		rule, _ := raw.(map[string]any)
		for _, verb := range digSlice(rule, "verbs") {
			if s, ok := verb.(string); ok && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	return out
}

func subjectSummary(obj map[string]any) string {
	out := make([]string, 0)
	for _, raw := range digSlice(obj, "subjects") {
		subject, _ := raw.(map[string]any)
		kind := objStr(subject, "kind")
		name := objStr(subject, "name")
		if ns := objStr(subject, "namespace"); ns != "" {
			name = ns + "/" + name
		}
		if kind != "" {
			out = append(out, kind+":"+name)
		}
	}
	return joinTruncated(out, 3)
}

func nodeRoles(obj map[string]any) string {
	roles := make([]string, 0)
	for k := range digMap(obj, "metadata", "labels") {
		if strings.HasPrefix(k, "node-role.kubernetes.io/") {
			role := strings.TrimPrefix(k, "node-role.kubernetes.io/")
			if role == "" {
				role = "control-plane"
			}
			roles = append(roles, role)
		}
	}
	if len(roles) == 0 {
		roles = append(roles, "worker")
	}
	sort.Strings(roles)
	return strings.Join(roles, ",")
}

func nodeInternalIP(obj map[string]any) string {
	for _, raw := range digSlice(obj, "status", "addresses") {
		addr, _ := raw.(map[string]any)
		if objStr(addr, "type") == "InternalIP" {
			return objStr(addr, "address")
		}
	}
	return ""
}

func hpaTargets(obj map[string]any) string {
	out := make([]string, 0)
	for _, raw := range digSlice(obj, "status", "currentMetrics") {
		metric, _ := raw.(map[string]any)
		if resource := digMap(metric, "resource"); resource != nil {
			name := objStr(resource, "name")
			current := objStr(resource, "current", "averageUtilization")
			if current != "" {
				out = append(out, name+" "+current+"%")
			}
		}
	}
	if len(out) == 0 {
		// 旧版 autoscaling/v1 只有 currentCPUUtilizationPercentage。
		if v := objStr(obj, "status", "currentCPUUtilizationPercentage"); v != "" {
			out = append(out, "cpu "+v+"%")
		}
	}
	return joinTruncated(out, 3)
}

func limitRangeTypes(obj map[string]any) []string {
	out := make([]string, 0)
	for _, raw := range digSlice(obj, "spec", "limits") {
		limit, _ := raw.(map[string]any)
		if t := objStr(limit, "type"); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func crdVersions(obj map[string]any) []string {
	out := make([]string, 0)
	for _, raw := range digSlice(obj, "spec", "versions") {
		version, _ := raw.(map[string]any)
		if name := objStr(version, "name"); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func annotation(obj map[string]any, key string) string {
	return objStr(obj, "metadata", "annotations", key)
}

func boolLabel(v bool) string {
	if v {
		return "是"
	}
	return "否"
}

func digAny(obj map[string]any, path ...string) (any, bool) {
	var cur any = obj
	for _, key := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[key]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func digMap(obj map[string]any, path ...string) map[string]any {
	v, _ := digAny(obj, path...)
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func digSlice(obj map[string]any, path ...string) []any {
	v, _ := digAny(obj, path...)
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

func objStr(obj map[string]any, path ...string) string {
	v, _ := digAny(obj, path...)
	return scalarString(v)
}

func scalarString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case map[string]any, []any:
		raw, err := json.Marshal(x)
		if err != nil {
			return ""
		}
		return string(raw)
	default:
		return fmt.Sprint(x)
	}
}

func objInt(obj map[string]any, path ...string) int {
	v, _ := digAny(obj, path...)
	switch x := v.(type) {
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}

func objBool(obj map[string]any, path ...string) bool {
	v, _ := digAny(obj, path...)
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true" || x == "1"
	case float64:
		return x != 0
	}
	return false
}

func stringSlice(obj map[string]any, path ...string) []string {
	out := make([]string, 0)
	for _, raw := range digSlice(obj, path...) {
		if s, ok := raw.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func mapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func joinTruncated(items []string, limit int) string {
	if len(items) <= limit {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:limit], ", ") + fmt.Sprintf(" 等 %d 项", len(items))
}

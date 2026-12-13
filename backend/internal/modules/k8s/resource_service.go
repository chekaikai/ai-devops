package k8s

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/identity"
)

// kindCacheEntry 缓存某个集群的 CRD 自定义资源类型。
// err 也一起缓存：RBAC 拒绝时没必要每次点页面都再撞一次 403。
type kindCacheEntry struct {
	kinds   []ResourceKind
	err     string
	expires time.Time
}

const kindCacheTTL = 60 * time.Second

// ResourceKinds 返回内置资源类型 + 集群里安装的 CRD 自定义资源类型。
// CRD 读取失败（权限不足/老版本集群）只作为 warning 返回，不影响内置资源浏览。
func (s *Service) ResourceKinds(ctx context.Context, id string) ([]ResourceKind, []string, error) {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	out := make([]ResourceKind, len(builtinResourceKinds))
	copy(out, builtinResourceKinds)
	warnings := make([]string, 0)
	custom, err := s.customKinds(ctx, client, id)
	if err != nil {
		warnings = append(warnings, "自定义资源："+err.Error())
	} else {
		out = append(out, custom...)
	}
	return out, warnings, nil
}

func (s *Service) customKinds(ctx context.Context, client *Client, clusterID string) ([]ResourceKind, error) {
	s.kindCacheMu.Lock()
	if entry, ok := s.kindCache[clusterID]; ok && time.Now().Before(entry.expires) {
		s.kindCacheMu.Unlock()
		if entry.err != "" {
			return nil, errors.New(entry.err)
		}
		return entry.kinds, nil
	}
	s.kindCacheMu.Unlock()

	kinds, err := client.CRDResourceKinds(ctx)
	entry := kindCacheEntry{kinds: kinds, expires: time.Now().Add(kindCacheTTL)}
	if err != nil {
		entry.kinds = nil
		entry.err = err.Error()
	}
	s.kindCacheMu.Lock()
	s.kindCache[clusterID] = entry
	s.kindCacheMu.Unlock()
	return kinds, err
}

func (s *Service) resolveKind(ctx context.Context, client *Client, clusterID, key string) (ResourceKind, error) {
	key = strings.TrimSpace(key)
	if kind, ok := builtinKind(key); ok {
		return kind, nil
	}
	custom, err := s.customKinds(ctx, client, clusterID)
	if err != nil {
		return ResourceKind{}, apperr.NotFound("资源类型 " + key)
	}
	for _, kind := range custom {
		if kind.Key == key {
			return kind, nil
		}
	}
	return ResourceKind{}, apperr.NotFound("资源类型 " + key)
}

// resourceNamespace 统一处理命名空间参数：
// 列表用空串表示「全部命名空间」，单对象操作回落到集群默认命名空间。
func resourceNamespace(kind ResourceKind, client *Client, namespace string) string {
	if !kind.Namespaced {
		return ""
	}
	ns := strings.TrimSpace(namespace)
	if ns == "" || ns == "_all" {
		return client.DefaultNamespace
	}
	return ns
}

func listNamespace(kind ResourceKind, namespace string) string {
	if !kind.Namespaced {
		return ""
	}
	ns := strings.TrimSpace(namespace)
	if ns == "_all" {
		return ""
	}
	return ns
}

// Resources 读取某类资源的列表，并把每个对象压成一行摘要。
func (s *Service) Resources(ctx context.Context, id, key, namespace, labelSelector string) (ResourceList, error) {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return ResourceList{}, err
	}
	kind, err := s.resolveKind(ctx, client, id, key)
	if err != nil {
		return ResourceList{}, err
	}
	objects, err := client.ListResources(ctx, kind, listNamespace(kind, namespace), labelSelector)
	if err != nil {
		return ResourceList{}, apperr.Upstream("读取 "+kind.Kind+" 列表失败", err)
	}
	out := ResourceList{
		Kind: kind, Columns: columnsFor(kind),
		Items: make([]ResourceItem, 0, len(objects)), Warnings: []string{},
	}
	if out.Columns == nil {
		out.Columns = []ResourceColumn{}
	}
	for _, obj := range objects {
		out.Items = append(out.Items, summarize(kind, obj))
	}
	sort.SliceStable(out.Items, func(i, j int) bool {
		a, b := out.Items[i], out.Items[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})
	return out, nil
}

func (s *Service) ResourceObject(ctx context.Context, id, key, namespace, name string) (map[string]any, error) {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return nil, err
	}
	kind, err := s.resolveKind(ctx, client, id, key)
	if err != nil {
		return nil, err
	}
	ns := resourceNamespace(kind, client, namespace)
	obj, err := client.GetResource(ctx, kind, ns, name)
	if err != nil {
		if errors.Is(err, ErrResourceNotFound) {
			return nil, apperr.NotFound(kind.Kind + " " + qualifiedName(ns, name))
		}
		return nil, apperr.Upstream("读取 "+kind.Kind+" 失败", err)
	}
	return obj, nil
}

func (s *Service) ResourceYAML(ctx context.Context, id, key, namespace, name string) (string, error) {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return "", err
	}
	kind, err := s.resolveKind(ctx, client, id, key)
	if err != nil {
		return "", err
	}
	ns := resourceNamespace(kind, client, namespace)
	out, err := client.ResourceYAML(ctx, kind, ns, name)
	if err != nil {
		if errors.Is(err, ErrResourceNotFound) {
			return "", apperr.NotFound(kind.Kind + " " + qualifiedName(ns, name))
		}
		return "", apperr.Upstream("读取 "+kind.Kind+" YAML 失败", err)
	}
	return out, nil
}

func (s *Service) CreateResource(ctx context.Context, id, key, namespace, manifest string, actor identity.User) (string, error) {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return "", err
	}
	kind, err := s.resolveKind(ctx, client, id, key)
	if err != nil {
		return "", err
	}
	name, err := client.CreateResourceYAML(ctx, kind, listNamespace(kind, namespace), manifest)
	if err != nil {
		return "", apperr.Upstream("创建 "+kind.Kind+" 失败", err)
	}
	s.record(ctx, actor, "k8s.resource.create", id,
		fmt.Sprintf("创建 %s %s（集群 %s）", kind.Kind, name, id))
	return name, nil
}

func (s *Service) UpdateResource(ctx context.Context, id, key, namespace, name, manifest string, actor identity.User) error {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return err
	}
	kind, err := s.resolveKind(ctx, client, id, key)
	if err != nil {
		return err
	}
	ns := resourceNamespace(kind, client, namespace)
	if err := client.UpdateResourceYAML(ctx, kind, ns, name, manifest); err != nil {
		if errors.Is(err, ErrResourceNotFound) {
			return apperr.NotFound(kind.Kind + " " + qualifiedName(ns, name))
		}
		return apperr.Upstream("更新 "+kind.Kind+" 失败", err)
	}
	s.record(ctx, actor, "k8s.resource.update", id,
		fmt.Sprintf("更新 %s %s（集群 %s）", kind.Kind, qualifiedName(ns, name), id))
	return nil
}

// UpdateWorkload 用图形化表单更新工作负载（副本数 / 镜像 / 环境变量 / 端口 / 资源配额）。
// 只允许带 Pod 模板的资源类型，其余类型仍走 YAML 编辑。
func (s *Service) UpdateWorkload(ctx context.Context, id, key, namespace, name string, form WorkloadForm, actor identity.User) error {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return err
	}
	kind, err := s.resolveKind(ctx, client, id, key)
	if err != nil {
		return err
	}
	ns := resourceNamespace(kind, client, namespace)
	if err := client.UpdateWorkloadForm(ctx, kind, ns, name, form); err != nil {
		if errors.Is(err, ErrResourceNotFound) {
			return apperr.NotFound(kind.Kind + " " + qualifiedName(ns, name))
		}
		return apperr.Upstream("更新 "+kind.Kind+" 失败", err)
	}
	s.record(ctx, actor, "k8s.resource.update", id,
		fmt.Sprintf("图形化更新 %s %s（集群 %s）", kind.Kind, qualifiedName(ns, name), id))
	return nil
}

// UpdateResourceForm 用图形化表单更新任意资源：前端只提交改动的字段，
// 其余配置由服务端从实时对象保留（见 resource_form.go）。
func (s *Service) UpdateResourceForm(ctx context.Context, id, key, namespace, name string, patch map[string]any, actor identity.User) error {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return err
	}
	kind, err := s.resolveKind(ctx, client, id, key)
	if err != nil {
		return err
	}
	ns := resourceNamespace(kind, client, namespace)
	if err := client.UpdateResourceForm(ctx, kind, ns, name, patch); err != nil {
		if errors.Is(err, ErrResourceNotFound) {
			return apperr.NotFound(kind.Kind + " " + qualifiedName(ns, name))
		}
		return apperr.Upstream("更新 "+kind.Kind+" 失败", err)
	}
	s.record(ctx, actor, "k8s.resource.update", id,
		fmt.Sprintf("图形化更新 %s %s（集群 %s）", kind.Kind, qualifiedName(ns, name), id))
	return nil
}

func (s *Service) DeleteResource(ctx context.Context, id, key, namespace, name string, actor identity.User) error {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return err
	}
	kind, err := s.resolveKind(ctx, client, id, key)
	if err != nil {
		return err
	}
	ns := resourceNamespace(kind, client, namespace)
	if err := client.DeleteResource(ctx, kind, ns, name); err != nil {
		return apperr.Upstream("删除 "+kind.Kind+" 失败", err)
	}
	s.record(ctx, actor, "k8s.resource.delete", id,
		fmt.Sprintf("删除 %s %s（集群 %s）", kind.Kind, qualifiedName(ns, name), id))
	return nil
}

func (s *Service) ScaleResource(ctx context.Context, id, key, namespace, name string, replicas int, actor identity.User) error {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return err
	}
	kind, err := s.resolveKind(ctx, client, id, key)
	if err != nil {
		return err
	}
	ns := resourceNamespace(kind, client, namespace)
	if err := client.ScaleResource(ctx, kind, ns, name, replicas); err != nil {
		return apperr.Upstream("扩缩容失败", err)
	}
	s.record(ctx, actor, "k8s.resource.scale", id,
		fmt.Sprintf("%s %s 副本数调整为 %d（集群 %s）", kind.Kind, qualifiedName(ns, name), replicas, id))
	return nil
}

func (s *Service) RestartResource(ctx context.Context, id, key, namespace, name string, actor identity.User) error {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return err
	}
	kind, err := s.resolveKind(ctx, client, id, key)
	if err != nil {
		return err
	}
	ns := resourceNamespace(kind, client, namespace)
	if err := client.RestartResource(ctx, kind, ns, name); err != nil {
		return apperr.Upstream("滚动重启失败", err)
	}
	s.record(ctx, actor, "k8s.resource.restart", id,
		fmt.Sprintf("%s %s 触发滚动重启（集群 %s）", kind.Kind, qualifiedName(ns, name), id))
	return nil
}

func (s *Service) ResourceEvents(ctx context.Context, id, key, namespace, name string) ([]EventView, error) {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return nil, err
	}
	kind, err := s.resolveKind(ctx, client, id, key)
	if err != nil {
		return nil, err
	}
	events, err := client.ObjectEvents(ctx, kind, resourceNamespace(kind, client, namespace), name)
	if err != nil {
		return nil, apperr.Upstream("读取对象事件失败", err)
	}
	if events == nil {
		events = []EventView{}
	}
	return events, nil
}

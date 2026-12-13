package k8s

import (
	"context"
	"fmt"

	"gopkg.in/yaml.v3"
)

// 通用图形化编辑：任意资源类型都走这一条路径。
//
// 前端只提交「改动的那些字段」，服务端读出实时对象做深合并，再复用
// 「YAML 编辑」的 PUT 逻辑。这样做的理由和 workload_form.go 一致：
//   1. 前端不需要 YAML 库，也不用拼完整对象；
//   2. 没在表单里出现的字段（探针、亲和性、卷挂载……）原样保留，
//      不会因为回传一份不完整的对象被集群判定为删除；
//   3. resourceVersion 取自实时对象，乐观锁行为和 YAML 编辑一致。
//
// 合并语义采用 JSON Merge Patch（RFC 7386）：
//   - 对象递归合并
//   - 数组和标量整体替换
//   - null 表示删除该字段

// resourceFormProtectedMeta 是不允许通过图形化编辑改动的 metadata 字段：
// name/namespace 改了就是另一个对象，resourceVersion 是乐观锁，
// 其余由集群维护，前端回传任何值都应该被忽略。
var resourceFormProtectedMeta = []string{
	"name", "namespace", "uid", "resourceVersion", "creationTimestamp",
	"generation", "managedFields", "selfLink", "deletionTimestamp",
	"deletionGracePeriodSeconds", "ownerReferences", "finalizers",
}

// UpdateResourceForm 按部分对象更新资源。
func (c *Client) UpdateResourceForm(ctx context.Context, kind ResourceKind, namespace, name string, patch map[string]any) error {
	obj, err := c.GetResource(ctx, kind, namespace, name)
	if err != nil {
		return err
	}
	if obj == nil {
		return fmt.Errorf("%s %s 不存在", kind.Kind, name)
	}
	if err := ApplyResourcePatch(obj, patch); err != nil {
		return err
	}

	manifest, err := yaml.Marshal(obj)
	if err != nil {
		return fmt.Errorf("序列化 %s 失败: %w", kind.Kind, err)
	}
	return c.UpdateResourceYAML(ctx, kind, namespace, name, string(manifest))
}

// ApplyResourcePatch 把图形化表单提交的改动合并进实时对象。
// 抽成纯函数便于单测：不依赖集群连接。
func ApplyResourcePatch(obj map[string]any, patch map[string]any) error {
	if len(patch) == 0 {
		return fmt.Errorf("没有需要更新的字段")
	}
	if _, ok := patch["apiVersion"]; ok {
		return fmt.Errorf("图形化编辑不支持修改 apiVersion，请改用 YAML 编辑")
	}
	if _, ok := patch["kind"]; ok {
		return fmt.Errorf("图形化编辑不支持修改 kind，请改用 YAML 编辑")
	}
	protected := snapshotProtectedMeta(obj)
	mergeResourcePatch(obj, patch)
	restoreProtectedMeta(obj, protected)
	return nil
}

// mergeResourcePatch 把 patch 按 RFC 7386 语义合并进 dst。
func mergeResourcePatch(dst, patch map[string]any) {
	for key, value := range patch {
		if value == nil {
			delete(dst, key)
			continue
		}
		patchMap, isMap := value.(map[string]any)
		if !isMap {
			// 数组、标量、以及非对象类型的值整体替换。
			dst[key] = value
			continue
		}
		dstMap, ok := dst[key].(map[string]any)
		if !ok {
			dstMap = make(map[string]any, len(patchMap))
			dst[key] = dstMap
		}
		mergeResourcePatch(dstMap, patchMap)
	}
}

func snapshotProtectedMeta(obj map[string]any) map[string]any {
	out := make(map[string]any, len(resourceFormProtectedMeta))
	meta, ok := obj["metadata"].(map[string]any)
	if !ok {
		return out
	}
	for _, field := range resourceFormProtectedMeta {
		if v, exists := meta[field]; exists {
			out[field] = v
		}
	}
	return out
}

// restoreProtectedMeta 把受保护字段还原成实时对象里的值。
// metadata 被前端写成非对象（例如 null）时重建，避免 PUT 因为缺 metadata 失败。
func restoreProtectedMeta(obj map[string]any, protected map[string]any) {
	meta, ok := obj["metadata"].(map[string]any)
	if !ok {
		meta = make(map[string]any, len(protected))
		obj["metadata"] = meta
	}
	for _, field := range resourceFormProtectedMeta {
		if v, exists := protected[field]; exists {
			meta[field] = v
			continue
		}
		delete(meta, field)
	}
}

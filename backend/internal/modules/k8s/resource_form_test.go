package k8s

import (
	"strings"
	"testing"
)

const serviceManifest = `
apiVersion: v1
kind: Service
metadata:
  name: rouyi-vue3
  namespace: test
  resourceVersion: "8801"
  uid: 4f2c8e0a-1111-2222-3333-444455556666
  labels:
    app: rouyi-vue3
spec:
  type: ClusterIP
  selector:
    app: rouyi-vue3
  ports:
    - name: http
      port: 80
      targetPort: 80
      protocol: TCP
`

func TestApplyResourcePatchKeepsUntouchedFields(t *testing.T) {
	obj := decode(t, serviceManifest)

	// 只改端口和加一个标签，未提到的 selector / resourceVersion 必须原样保留。
	patch := map[string]any{
		"metadata": map[string]any{
			"labels": map[string]any{"tier": "frontend"},
		},
		"spec": map[string]any{
			"ports": []any{
				map[string]any{"name": "http", "port": 8080, "targetPort": 80, "protocol": "TCP"},
			},
		},
	}
	if err := ApplyResourcePatch(obj, patch); err != nil {
		t.Fatalf("合并失败: %v", err)
	}

	ports := digSlice(obj, "spec", "ports")
	if len(ports) != 1 {
		t.Fatalf("端口数量 = %d，期望 1", len(ports))
	}
	if got := ports[0].(map[string]any)["port"]; toInt(got) != 8080 {
		t.Fatalf("port = %v，期望 8080", got)
	}

	labels := digMap(obj, "metadata", "labels")
	if labels["app"] != "rouyi-vue3" {
		t.Fatalf("原有标签 app 被丢弃: %v", labels)
	}
	if labels["tier"] != "frontend" {
		t.Fatalf("新标签 tier 未写入: %v", labels)
	}
	if digMap(obj, "spec", "selector")["app"] != "rouyi-vue3" {
		t.Fatalf("未提交的 selector 被破坏")
	}
}

func TestApplyResourcePatchNullDeletesField(t *testing.T) {
	obj := decode(t, serviceManifest)

	patch := map[string]any{
		"metadata": map[string]any{
			"labels": map[string]any{"app": nil},
		},
	}
	if err := ApplyResourcePatch(obj, patch); err != nil {
		t.Fatalf("合并失败: %v", err)
	}
	if _, exists := digMap(obj, "metadata", "labels")["app"]; exists {
		t.Fatalf("null 应当删除 labels.app")
	}
}

func TestApplyResourcePatchProtectsMetadata(t *testing.T) {
	obj := decode(t, serviceManifest)

	patch := map[string]any{
		"metadata": map[string]any{
			"name":            "hacked",
			"namespace":       "other",
			"resourceVersion": "1",
			"uid":             "0000",
			"annotations":     map[string]any{"note": "ok"},
		},
	}
	if err := ApplyResourcePatch(obj, patch); err != nil {
		t.Fatalf("合并失败: %v", err)
	}

	meta := digMap(obj, "metadata")
	if meta["name"] != "rouyi-vue3" {
		t.Fatalf("name 被改动: %v", meta["name"])
	}
	if meta["namespace"] != "test" {
		t.Fatalf("namespace 被改动: %v", meta["namespace"])
	}
	if meta["resourceVersion"] != "8801" {
		t.Fatalf("resourceVersion 被改动: %v", meta["resourceVersion"])
	}
	if meta["uid"] != "4f2c8e0a-1111-2222-3333-444455556666" {
		t.Fatalf("uid 被改动: %v", meta["uid"])
	}
	// 非保护字段照常写入
	if digMap(obj, "metadata", "annotations")["note"] != "ok" {
		t.Fatalf("annotations 未写入")
	}
}

func TestApplyResourcePatchRejectsIdentityChange(t *testing.T) {
	for _, field := range []string{"apiVersion", "kind"} {
		obj := decode(t, serviceManifest)
		err := ApplyResourcePatch(obj, map[string]any{field: "x"})
		if err == nil {
			t.Fatalf("%s 应当被拒绝", field)
		}
		if !strings.Contains(err.Error(), "不支持") {
			t.Fatalf("错误信息不含提示: %v", err)
		}
	}
}

func TestApplyResourcePatchRejectsEmpty(t *testing.T) {
	obj := decode(t, serviceManifest)
	if err := ApplyResourcePatch(obj, map[string]any{}); err == nil {
		t.Fatalf("空 patch 应当被拒绝")
	}
}

// 把 ConfigMap 的 data 整体替换，验证标量 map 的替换语义。
func TestApplyResourcePatchReplacesDataMap(t *testing.T) {
	obj := decode(t, `
apiVersion: v1
kind: ConfigMap
metadata:
  name: app-config
  namespace: test
  resourceVersion: "12"
data:
  OLD: keep
`)

	patch := map[string]any{
		"data": map[string]any{"NEW": "value", "OLD": nil},
	}
	if err := ApplyResourcePatch(obj, patch); err != nil {
		t.Fatalf("合并失败: %v", err)
	}
	data := digMap(obj, "data")
	if _, exists := data["OLD"]; exists {
		t.Fatalf("null 应当删除 data.OLD")
	}
	if data["NEW"] != "value" {
		t.Fatalf("data.NEW 未写入: %v", data)
	}
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return -1
}

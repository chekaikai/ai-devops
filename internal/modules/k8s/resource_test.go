package k8s

import (
	"encoding/json"
	"testing"
)

// decodeObject 用 JSON 反序列化模拟 API Server 返回的对象，
// 保证测试里的数值类型（float64）与真实路径一致。
func decodeObject(t *testing.T, raw string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		t.Fatalf("测试对象不是合法 JSON: %v", err)
	}
	return obj
}

func TestSummarizePodCrashLoop(t *testing.T) {
	kind, _ := builtinKind("pods")
	obj := decodeObject(t, `{
		"metadata": {"name": "mysql-abc", "namespace": "default", "creationTimestamp": "2026-11-12T10:00:00Z",
			"labels": {"app": "mysql"}},
		"spec": {"nodeName": "orbstack", "containers": [{"name": "mysql", "image": "mysql:8"}]},
		"status": {
			"phase": "Running", "podIP": "10.0.0.8",
			"containerStatuses": [{
				"name": "mysql", "ready": false, "restartCount": 17,
				"state": {"waiting": {"reason": "CrashLoopBackOff", "message": "back-off"}}
			}]
		}
	}`)
	item := summarize(kind, obj)
	if item.Status != "CrashLoopBackOff" {
		t.Errorf("Status = %q, want CrashLoopBackOff", item.Status)
	}
	if item.StatusType != "danger" {
		t.Errorf("StatusType = %q, want danger", item.StatusType)
	}
	if !item.Warning {
		t.Error("崩溃中的 Pod 应标记 warning")
	}
	if item.Values["ready"] != "0/1" || item.Values["restarts"] != "17" {
		t.Errorf("values = %v", item.Values)
	}
	if item.Values["containers"] != "mysql" {
		t.Errorf("containers = %q，日志/终端入口需要容器名", item.Values["containers"])
	}
	if item.Namespace != "default" || item.Name != "mysql-abc" {
		t.Errorf("固定字段错误: %+v", item)
	}
}

func TestSummarizeDeployment(t *testing.T) {
	kind, _ := builtinKind("deployments")
	obj := decodeObject(t, `{
		"metadata": {"name": "nginx", "namespace": "default", "creationTimestamp": "2026-11-12T10:00:00Z"},
		"spec": {"replicas": 2, "template": {"spec": {"containers": [{"name": "nginx", "image": "nginx:1.27"}]}}},
		"status": {"readyReplicas": 1, "updatedReplicas": 2}
	}`)
	item := summarize(kind, obj)
	if item.Status != "Progressing" || item.StatusType != "warning" || !item.Warning {
		t.Errorf("滚动中 Deployment 摘要错误: %+v", item)
	}
	if item.Values["ready"] != "1/2" || item.Values["image"] != "nginx:1.27" {
		t.Errorf("values = %v", item.Values)
	}
	if item.Values["replicas"] != "2" {
		t.Errorf("扩缩容入口需要 replicas 值: %v", item.Values)
	}
}

func TestSummarizeService(t *testing.T) {
	kind, _ := builtinKind("services")
	obj := decodeObject(t, `{
		"metadata": {"name": "web", "namespace": "default"},
		"spec": {"type": "ClusterIP", "clusterIP": "10.0.0.1",
			"ports": [{"port": 80, "targetPort": 8080, "protocol": "TCP"}]}
	}`)
	item := summarize(kind, obj)
	if item.Status != "Active" {
		t.Errorf("Status = %q", item.Status)
	}
	if item.Values["ports"] != "80→8080" {
		t.Errorf("ports = %q", item.Values["ports"])
	}
	if _, ok := item.Values["selector"]; ok {
		t.Error("selector 是 map，不应该出现在摘要里")
	}
}

func TestSummarizeCustomResource(t *testing.T) {
	kind := ResourceKind{Key: "crd.example.com.widgets", Kind: "Widget", Category: "custom", Custom: true}
	obj := decodeObject(t, `{"metadata":{"name":"w1","namespace":"default"},"status":{"phase":"Ready"}}`)
	item := summarize(kind, obj)
	if item.Status != "Ready" || item.StatusType != "success" {
		t.Errorf("自定义资源应读取 status.phase: %+v", item)
	}
}

func TestResourcePaths(t *testing.T) {
	deploy, _ := builtinKind("deployments")
	if got := deploy.collectionPath("kube-system"); got != "/apis/apps/v1/namespaces/kube-system/deployments" {
		t.Errorf("collectionPath = %q", got)
	}
	if got := deploy.collectionPath(""); got != "/apis/apps/v1/deployments" {
		t.Errorf("跨命名空间 collectionPath = %q", got)
	}
	if got := deploy.objectPath("a b", "x/y"); got != "/apis/apps/v1/namespaces/a%20b/deployments/x%2Fy" {
		t.Errorf("objectPath 未转义 = %q", got)
	}
	nodes, _ := builtinKind("nodes")
	if got := nodes.objectPath("ignored", "orbstack"); got != "/api/v1/nodes/orbstack" {
		t.Errorf("集群级 objectPath = %q", got)
	}
}

func TestNormalizeManifest(t *testing.T) {
	kind, _ := builtinKind("configmaps")
	obj := decodeObject(t, `{"apiVersion":"v1","kind":"configmap","metadata":{"name":"cfg"},"data":{"a":"b"}}`)
	ns, err := normalizeManifest(obj, kind, "")
	if err != nil {
		t.Fatalf("normalizeManifest: %v", err)
	}
	if ns != "default" {
		t.Errorf("空命名空间应回落到 default，got %q", ns)
	}
	if obj["kind"] != "ConfigMap" {
		t.Errorf("kind 未校正: %v", obj["kind"])
	}
	meta := obj["metadata"].(map[string]any)
	if meta["namespace"] != "default" {
		t.Errorf("metadata.namespace = %v", meta["namespace"])
	}

	override := decodeObject(t, `{"metadata":{"name":"cfg","namespace":"default"}}`)
	ns, err = normalizeManifest(override, kind, "kube-system")
	if err != nil {
		t.Fatalf("normalizeManifest: %v", err)
	}
	if ns != "kube-system" || override["metadata"].(map[string]any)["namespace"] != "kube-system" {
		t.Errorf("显式 namespace 应覆盖 YAML，got %q", ns)
	}

	nodes, _ := builtinKind("nodes")
	nodeObj := decodeObject(t, `{"metadata":{"name":"n1","namespace":"stale"}}`)
	ns, err = normalizeManifest(nodeObj, nodes, "")
	if err != nil {
		t.Fatalf("normalizeManifest(node): %v", err)
	}
	if ns != "" {
		t.Errorf("集群级资源不应有命名空间，got %q", ns)
	}
	if _, ok := nodeObj["metadata"].(map[string]any)["namespace"]; ok {
		t.Error("集群级资源应删除 YAML 里的 namespace")
	}
}

func TestSummarizeExtraKinds(t *testing.T) {
	csr, _ := builtinKind("certificatesigningrequests")
	item := summarize(csr, decodeObject(t, `{
		"metadata": {"name": "csr-1"},
		"spec": {"signerName": "kubernetes.io/kubelet-serving"},
		"status": {"conditions": [{"type": "Approved", "status": "True"}]}
	}`))
	if item.Status != "Approved" || item.StatusType != "success" {
		t.Errorf("CSR 摘要错误: %+v", item)
	}
	if item.Values["signer"] != "kubernetes.io/kubelet-serving" {
		t.Errorf("signer = %q", item.Values["signer"])
	}

	va, _ := builtinKind("volumeattachments")
	item = summarize(va, decodeObject(t, `{
		"metadata": {"name": "va-1"},
		"spec": {"attached": false, "nodeName": "node-1"}
	}`))
	if item.Status != "Detached" || !item.Warning {
		t.Errorf("VolumeAttachment 未挂载应告警: %+v", item)
	}

	api, _ := builtinKind("apiservices")
	item = summarize(api, decodeObject(t, `{
		"metadata": {"name": "v1beta1.metrics.k8s.io"},
		"spec": {"service": {"name": "metrics-server"}, "version": "v1beta1"},
		"status": {"conditions": [{"type": "Available", "status": "False"}]}
	}`))
	if item.Status != "Unavailable" || item.StatusType != "danger" {
		t.Errorf("APIService 不可用应告警: %+v", item)
	}

	pc, _ := builtinKind("priorityclasses")
	item = summarize(pc, decodeObject(t, `{
		"metadata": {"name": "system-cluster-critical"},
		"value": 2000000000, "globalDefault": false
	}`))
	if item.Values["value"] != "2000000000" || item.Values["globalDefault"] != "否" {
		t.Errorf("PriorityClass 摘要错误: %v", item.Values)
	}
}

func TestTagType(t *testing.T) {
	cases := map[string]string{
		"Running": "success", "Ready": "success", "Bound": "success",
		"CrashLoopBackOff": "danger", "ImagePullBackOff": "danger", "NotReady": "danger", "Failed": "danger",
		"Pending": "warning", "Progressing": "warning", "Terminating": "warning",
		"": "info", "自定义状态": "info",
	}
	for status, want := range cases {
		if got := tagType(status); got != want {
			t.Errorf("tagType(%q) = %q, want %q", status, got, want)
		}
	}
}

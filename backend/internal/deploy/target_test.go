package deploy

import "testing"

const statefulSetManifest = `apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: demo-sts
  namespace: demo
spec:
  replicas: 2
  serviceName: demo-sts
  selector:
    matchLabels:
      app: demo-sts
  template:
    metadata:
      labels:
        app: demo-sts
    spec:
      containers:
        - name: app
          image: registry.example.com/demo/app:v1.0.0
`

func TestParseWorkloadManifest(t *testing.T) {
	kind, name, namespace, err := ParseWorkloadManifest(statefulSetManifest)
	if err != nil {
		t.Fatalf("ParseWorkloadManifest: %v", err)
	}
	if kind != WorkloadStatefulSet || name != "demo-sts" || namespace != "demo" {
		t.Fatalf("解析结果不对：kind=%q name=%q namespace=%q", kind, name, namespace)
	}
	if _, _, _, err := ParseWorkloadManifest("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"); err == nil {
		t.Fatal("非工作负载 YAML 应当被拒绝")
	}
}

func TestNormalizeManifestUsesYAMLCoordinates(t *testing.T) {
	target := Target{
		Type:       TypeK8s,
		ClusterID:  "c1",
		Namespace:  "form-ns",
		Deployment: "form-name",
		Manifest:   statefulSetManifest,
	}
	if err := target.NormalizeManifest(); err != nil {
		t.Fatalf("NormalizeManifest: %v", err)
	}
	// YAML 是首次发布的配置主体：坐标必须以 YAML 为准。
	if target.WorkloadKind != WorkloadStatefulSet || target.Namespace != "demo" || target.Deployment != "demo-sts" {
		t.Fatalf("未按 YAML 归一：%+v", target)
	}
	if err := target.Validate(); err != nil {
		t.Fatalf("归一后应当通过校验：%v", err)
	}
}

func TestMergeKeepsRuleForManifestAndKind(t *testing.T) {
	base := Target{Type: TypeK8s, ClusterID: "c1", Namespace: "ns", Deployment: "app", WorkloadKind: WorkloadDeployment}
	merged := Merge(base, Target{Deployment: "app2", WorkloadKind: WorkloadStatefulSet, Manifest: "x: y"})
	if merged.ClusterID != "c1" || merged.Namespace != "ns" {
		t.Fatalf("未传的字段应沿用模板：%+v", merged)
	}
	if merged.Deployment != "app2" || merged.WorkloadKind != WorkloadStatefulSet || merged.Manifest != "x: y" {
		t.Fatalf("传入的字段未覆盖：%+v", merged)
	}
}

func TestWorkloadKindDefaultsToDeployment(t *testing.T) {
	if got := (Target{}).WorkloadKindOrDefault(); got != WorkloadDeployment {
		t.Fatalf("空串应按 Deployment 解释，得到 %q", got)
	}
}

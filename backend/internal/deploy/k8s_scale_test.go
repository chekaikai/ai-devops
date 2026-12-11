package deploy

import (
	"context"
	"strings"
	"testing"

	"github.com/pcxx/ops-platform/internal/modules/k8s"
)

type fakeKube struct {
	specReplicas int
	scaledTo     int
	scaleCalls   int
	imageSet     string
}

func (f *fakeKube) SetImage(_ context.Context, _, _, _, _, image string) (bool, error) {
	f.imageSet = image
	return false, nil
}

func (f *fakeKube) ApplyManifest(context.Context, string, string, string, string) (bool, error) {
	return false, nil
}

func (f *fakeKube) RolloutStatus(context.Context, string, string, string, string) (k8s.RolloutStatus, error) {
	return k8s.RolloutStatus{SpecReplicas: f.specReplicas}, nil
}

func (f *fakeKube) DiagnoseWorkload(context.Context, string, string, string) (k8s.WorkloadDiagnosis, error) {
	return k8s.WorkloadDiagnosis{}, nil
}

func (f *fakeKube) ScaleWorkload(_ context.Context, _, _, _ string, replicas int) error {
	f.scaledTo = replicas
	f.scaleCalls++
	return nil
}

func deployerWith(f *fakeKube) *K8sDeployer {
	return NewK8sDeployer(func(context.Context, string) (KubeClient, string, error) {
		return f, "test-cluster", nil
	})
}

func TestApplyScalesUpStoppedWorkload(t *testing.T) {
	fake := &fakeKube{specReplicas: 0}
	d := deployerWith(fake)
	var logs []string
	err := d.Apply(context.Background(), Request{
		Target: Target{Type: TypeK8s, ClusterID: "c1", Namespace: "default", Deployment: "app"},
		Image:  "registry/app:v1",
	}, func(line string) { logs = append(logs, line) })
	if err != nil {
		t.Fatalf("Apply 失败: %v", err)
	}
	if fake.scaleCalls != 1 || fake.scaledTo != 1 {
		t.Fatalf("副本为 0 时应拉起为 1，实际 calls=%d to=%d", fake.scaleCalls, fake.scaledTo)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "重新拉起") {
		t.Fatalf("日志应说明已重新拉起，实际: %s", joined)
	}
}

func TestApplyKeepsRunningWorkload(t *testing.T) {
	fake := &fakeKube{specReplicas: 2}
	d := deployerWith(fake)
	err := d.Apply(context.Background(), Request{
		Target: Target{Type: TypeK8s, ClusterID: "c1", Namespace: "default", Deployment: "app"},
		Image:  "registry/app:v2",
	}, func(string) {})
	if err != nil {
		t.Fatalf("Apply 失败: %v", err)
	}
	if fake.scaleCalls != 0 {
		t.Fatalf("运行中的工作负载不应被改副本数，实际调用 %d 次", fake.scaleCalls)
	}
	if fake.imageSet != "registry/app:v2" {
		t.Fatalf("镜像未更新: %q", fake.imageSet)
	}
}

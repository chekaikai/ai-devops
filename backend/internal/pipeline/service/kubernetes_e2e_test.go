package service

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"github.com/pcxx/ops-platform/internal/pipeline/events"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins/builtin"
	kuberunner "github.com/pcxx/ops-platform/internal/pipeline/runner/kubernetes"
	"github.com/pcxx/ops-platform/internal/store"
)

func TestIsolatedKubernetesPipeline(t *testing.T) {
	path := os.Getenv("PIPELINE_E2E_KUBECONFIG")
	if path == "" {
		t.Skip("requires isolated Kubernetes and MySQL fixtures")
	}
	cfg, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const namespace = "pipeline-e2e"
	client, err := k8s.NewClientFromRaw(k8s.RawClusterConn{Kubeconfig: string(cfg), Namespace: namespace})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db, err := store.Open(ctx, os.Getenv("PHASE2_TEST_MYSQL_DSN"), "/nonexistent-migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pub := events.NewPublisher(db)
	repo := NewRepository(db, pub, nil)
	queue := jobs.NewRepository(db)
	reg := plugins.NewRegistry()
	if err := builtin.Register(reg); err != nil {
		t.Fatal(err)
	}
	const image = "phase-rest-job:static"
	if err := builtin.RegisterClusterJobs(reg, kuberunner.Runner{Client: client, Namespace: namespace}, func(name string) string {
		if name == "unit-test" {
			return image
		}
		return ""
	}); err != nil {
		t.Fatal(err)
	}
	if err := builtin.RegisterDeployment(reg, func(context.Context, string) (*k8s.Client, string, error) { return client, "fixture", nil }); err != nil {
		t.Fatal(err)
	}
	mgr := plugins.NewManager(reg, time.Minute, slog.Default())
	svc := NewService(repo, queue, mgr, nil, slog.Default())
	candidate := map[string]any{"clusterId": "fixture", "namespace": namespace, "deployment": "candidate", "image": image, "replicas": 2}
	promotion := map[string]any{"clusterId": "fixture", "namespace": namespace, "deployment": "candidate", "image": image, "service": "stable", "currentSelector": map[string]any{"app": "stable"}, "nextSelector": map[string]any{"app": "candidate"}}
	rollback := map[string]any{"clusterId": "fixture", "namespace": namespace, "deployment": "stable", "image": image, "service": "stable", "currentSelector": map[string]any{"app": "candidate"}, "nextSelector": map[string]any{"app": "stable"}}
	def := model.Definition{Stages: []model.Stage{{Key: "delivery", Name: "Delivery", Steps: []model.Step{
		{Key: "test", Name: "Test", Plugin: "unit-test"},
		{Key: "image", Name: "Image", Plugin: "echo", Input: map[string]any{"message": map[string]any{"$var": "IMAGE"}}, Needs: []string{"test"}},
		{Key: "rolling", Name: "Rolling", Plugin: "deploy-rolling", Input: map[string]any{"clusterId": "fixture", "namespace": namespace, "deployment": "stable", "image": map[string]any{"$output": "image.message"}}, Needs: []string{"image"}},
		{Key: "canary", Name: "Canary", Plugin: "deploy-canary", Input: candidate, Needs: []string{"rolling"}},
		{Key: "promote", Name: "Promote", Plugin: "deploy-blue-green", Input: promotion, Needs: []string{"canary"}},
		{Key: "rollback", Name: "Rollback", Plugin: "deploy-blue-green", Input: rollback, Needs: []string{"promote"}},
	}}}}
	actor := identity.User{ID: "fixture", Name: "Fixture", Role: identity.RoleAdmin}
	pipeline, err := svc.Create(ctx, PipelineInput{Name: "Kubernetes E2E " + time.Now().Format("150405.000000"), Definition: def}, actor)
	if err != nil {
		t.Fatal(err)
	}
	ex, err := svc.Run(ctx, pipeline.ID, RunInput{Variables: map[string]string{"IMAGE": image}}, actor)
	if err != nil {
		t.Fatal(err)
	}
	runJob(t, ctx, queue, newEngine(t, repo, mgr, pub), ex.ID)
	assertExecutionStatus(t, svc, ex.ID, model.StatusSuccess)
	state, err := client.RolloutStatus(ctx, "Deployment", namespace, "candidate", "")
	if err != nil || state.SpecReplicas != 2 {
		t.Fatalf("canary replicas: %+v, %v", state, err)
	}
	service, err := client.GetResource(ctx, k8s.ResourceKind{Version: "v1", Segment: "services", Kind: "Service", Namespaced: true}, namespace, "stable")
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := service["spec"].(map[string]any)
	selector, _ := spec["selector"].(map[string]any)
	if selector["app"] != "stable" {
		t.Fatalf("rollback selector: %v", selector)
	}
	if os.Getenv("PIPELINE_E2E_ROLLBACK") == "1" {
		rb, e := svc.Rollback(ctx, ex.ID, "rolling", actor)
		if e != nil {
			t.Fatal(e)
		}
		runJob(t, ctx, queue, newEngine(t, repo, mgr, pub), rb.ID)
		assertExecutionStatus(t, svc, rb.ID, model.StatusSuccess)
		restored, e := client.RolloutStatus(ctx, "Deployment", namespace, "stable", "")
		if e != nil || restored.Image != rb.Snapshot.StepByKey()["restore"].Input["image"] {
			t.Fatalf("rollback failed: %v %+v", e, restored)
		}
	}
	history, err := svc.Events(ctx, ex.ID, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range history {
		if event.StepKey == "test" && strings.Contains(event.Message, "pipeline-fixture-ok") {
			return
		}
	}
	t.Fatal("missing Kubernetes Job output")
}

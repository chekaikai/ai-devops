package releases

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/modules/approvals"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/catalog"
	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins/builtin"
	"github.com/pcxx/ops-platform/internal/ports"
	"github.com/pcxx/ops-platform/internal/store"
)

func TestStandardDAG(t *testing.T) {
	rows := []StepRow{}
	for _, d := range Pipeline {
		rows = append(rows, StepRow{Name: d.Name, Seq: d.Seq})
	}
	def, err := standardDefinition(rows)
	if err != nil {
		t.Fatal(err)
	}
	for i, step := range def.Stages[0].Steps {
		if i == 0 && len(step.Needs) != 0 || i > 0 && (len(step.Needs) != 1 || step.Needs[0] != def.Stages[0].Steps[i-1].Key) {
			t.Fatal(step.Key)
		}
	}
	if _, err := standardDefinition(rows[:4]); err == nil {
		t.Fatal("incomplete DAG accepted")
	}
}

func TestMySQLStandardDelivery(t *testing.T) {
	dsn := os.Getenv("PHASE1_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("isolated MySQL required")
	}
	conn, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := context.Background()
	db := &store.DB{DB: conn}
	repo := NewRepository(db)
	events := NewEventStore(db)
	cat := catalog.NewService(catalog.NewRepository(db), nil)
	svc := NewService(repo, approvals.NewRepository(db), cat, jobs.NewRepository(db), events, audit.NewRepository(db), db, slog.Default(), nil, true)
	id := uuid.NewString()
	if _, err := conn.Exec("INSERT INTO services (id,service_key,name,owner,jenkins_job,created_at) VALUES (?,?,?,'test','','now')", id, id, id); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec("DELETE FROM services WHERE id=?", id)
	defer conn.Exec("DELETE FROM releases WHERE service_id=?", id)
	defer conn.Exec("DELETE FROM jobs WHERE ref_id IN (SELECT id FROM releases WHERE service_id=?)", id)
	defer conn.Exec("DELETE FROM audit_logs WHERE actor_id=?", id)
	defer conn.Exec("DELETE FROM release_events WHERE release_id IN (SELECT id FROM releases WHERE service_id=?)", id)
	actor := identity.User{ID: id, Name: "fixture", Role: identity.RoleAdmin}
	target := deploy.Target{Type: deploy.TypeK8s, ClusterID: id, Namespace: "test", Deployment: "fixture"}
	dep := deploy.NewK8sDeployer(func(context.Context, string) (deploy.KubeClient, string, error) { return nil, "cluster", nil })
	runner := NewRunner(repo, events, cat, ports.Bundle{}, slog.Default(), nil, nil, deploy.Registry{deploy.TypeK8s: dep}, nil)
	create := func(dry bool, version string) string {
		v, err := svc.Create(ctx, CreateInput{ServiceID: id, Env: "test", Version: version, Target: target, SkipBuild: true, Image: "registry.local/test/app:" + version, DryRun: dry}, actor)
		if err != nil {
			t.Fatal(err)
		}
		ap, err := svc.approvals.FindByRelease(ctx, v.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Approve(ctx, ap.ID, actor, "fixture"); err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	first := create(true, "1.0.0")
	if err := runner.Handle(ctx, jobs.Job{RefID: first}); err != nil {
		t.Fatal(err)
	}
	steps, err := repo.ListSteps(ctx, first)
	if err != nil || len(steps) != 5 {
		t.Fatalf("steps %v %v", steps, err)
	}
	for _, st := range steps {
		if st.Status != StepSuccess {
			t.Fatal(st)
		}
	}
	second := create(false, "1.0.1")
	key := deploy.WorkloadKey("cluster", target)
	release, err := deploy.DatabaseLocker(conn)(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	// A pipeline using the cluster name must conflict with a quick release using its ID.
	registry := plugins.NewRegistry()
	if err := builtin.RegisterDeployment(registry, func(context.Context, string) (*k8s.Client, string, error) { return nil, "cluster", nil }, deploy.DatabaseLocker(conn)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"deploy-rolling", "deploy-canary", "deploy-blue-green"} {
		plugin, _, err := registry.Resolve(name)
		if err != nil {
			t.Fatal(err)
		}
		_, err = plugin.Execute(ctx, map[string]any{"clusterId": "cluster", "namespace": "test", "deployment": "fixture", "container": "different", "image": "registry.local/test/app:1.0.1", "service": "fixture"})
		if err == nil || !strings.Contains(err.Error(), "正在发布") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	err = runner.Handle(ctx, jobs.Job{RefID: second})
	release()
	if err == nil || !strings.Contains(err.Error(), "正在发布") {
		t.Fatalf("conflict: %v", err)
	}
	steps, err = repo.ListSteps(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	for i, status := range []string{StepSuccess, StepSuccess, StepFailed, StepSkipped, StepSkipped} {
		if steps[i].Status != status {
			t.Fatal(steps)
		}
	}
	free, err := deploy.LockTargets(ctx, conn, key)
	if err != nil {
		t.Fatal(err)
	}
	free()
	items, _, err := repo.history(ctx, "", id, 1)
	if err != nil || len(items) != 2 {
		t.Fatalf("history: %v %v", items, err)
	}
}

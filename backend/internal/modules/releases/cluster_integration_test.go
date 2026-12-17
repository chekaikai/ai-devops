package releases

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/adapters/build"
	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/modules/approvals"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/catalog"
	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"github.com/pcxx/ops-platform/internal/ports"
	"github.com/pcxx/ops-platform/internal/store"
)

// Explicit fixture: isolated database, cluster, registry, Git source, and phase1-test/demo workload.
func TestIsolatedDigestDeploymentAndRollback(t *testing.T) {
	baseline := os.Getenv("PHASE1_TEST_BASELINE")
	if baseline == "" {
		t.Skip("requires isolated deployment fixture")
	}
	cfg, err := os.ReadFile(os.Getenv("PHASE1_TEST_KUBECONFIG"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := k8s.NewClientFromRaw(k8s.RawClusterConn{Kubeconfig: string(cfg)})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sql.Open("mysql", os.Getenv("PHASE1_TEST_MYSQL_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	db := &store.DB{DB: conn}
	queue := jobs.NewRepository(db)
	repo := NewRepository(db)
	events := NewEventStore(db)
	cat := catalog.NewService(catalog.NewRepository(db), nil)
	aps := approvals.NewRepository(db)
	svc := NewService(repo, aps, cat, queue, events, audit.NewRepository(db), db, slog.Default(), nil, true)
	id := uuid.NewString()
	actor := identity.User{ID: id, Name: "fixture", Role: identity.RoleAdmin}
	if _, err := conn.Exec("INSERT INTO services(id,service_key,name,owner,jenkins_job,created_at) VALUES(?,?,'fixture','fixture','','now')", id, id); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec("DELETE FROM services WHERE id=?", id)
	defer conn.Exec("DELETE FROM releases WHERE service_id=?", id)
	defer conn.Exec("DELETE FROM jobs WHERE ref_id IN (SELECT id FROM releases WHERE service_id=?)", id)
	defer conn.Exec("DELETE FROM release_events WHERE release_id IN (SELECT id FROM releases WHERE service_id=?)", id)
	defer conn.Exec("DELETE FROM audit_logs WHERE actor_id=?", id)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	engine := build.NewKaniko(func(context.Context, string) (*k8s.Client, string, error) { return client, "fixture", nil }, "gcr.io/kaniko-project/executor:latest", "alpine/git:latest", "phase1-test", time.Minute)
	resolver := func(ctx context.Context, row Row, _ catalog.ServiceRow) (*ports.BuildSpec, error) {
		return &ports.BuildSpec{Method: ports.BuildMethodKaniko, ClusterID: "test", RepoURL: os.Getenv("PHASE1_TEST_GIT"), GitCred: os.Getenv("PHASE1_TEST_GIT_CREDENTIAL"), Branch: row.Branch, Destination: row.Image, RegistryInsecure: true}, nil
	}
	adapter := deploy.NewK8sDeployer(func(context.Context, string) (deploy.KubeClient, string, error) { return client, "fixture", nil })
	runner := NewRunner(repo, events, cat, ports.Bundle{Build: engine}, slog.Default(), nil, resolver, deploy.Registry{deploy.TypeK8s: adapter}, nil)
	dispatcher := jobs.NewDispatcher(queue, slog.Default(), 1)
	dispatcher.Register(jobs.KindRelease, runner)
	dispatcher.Start()
	defer dispatcher.Stop()
	wait := func(v View) View {
		t.Helper()
		for {
			row, err := svc.Detail(ctx, v.ID)
			if err != nil {
				t.Fatal(err)
			}
			if row.Status == StatusSuccess {
				return row
			}
			if isTerminal(row.Status) {
				t.Fatalf("release ended %s: %v", row.Status, row.FailureReason)
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	submit := func(in CreateInput) View {
		t.Helper()
		v, err := svc.Create(ctx, in, actor)
		if err != nil {
			t.Fatal(err)
		}
		a, err := aps.FindByRelease(ctx, v.ID)
		if err != nil {
			t.Fatal(err)
		}
		v, err = svc.Approve(ctx, a.ID, actor, "fixture")
		if err != nil {
			t.Fatal(err)
		}
		return wait(v)
	}
	in := CreateInput{ServiceID: id, Env: "dev", Branch: "main", Version: "1.0.0", Image: baseline, SkipBuild: true, Target: deploy.Target{Type: deploy.TypeK8s, ClusterID: "test", Namespace: "phase1-test", Deployment: "demo"}}
	old := submit(in)
	in.Version = "2.0.0"
	in.Image = os.Getenv("PHASE1_TEST_IMAGE")
	in.SkipBuild = false
	current := submit(in)
	if current.CommitSHA != os.Getenv("PHASE1_TEST_COMMIT") || !strings.HasPrefix(current.Image, in.Image+"@sha256:") {
		t.Fatal("build provenance missing")
	}
	v, err := svc.Rollback(ctx, current.ID, RollbackInput{ToVersion: old.Version}, actor)
	if err != nil {
		t.Fatal(err)
	}
	rb := wait(v)
	state, err := client.RolloutStatus(ctx, "Deployment", "phase1-test", "demo", "")
	if err != nil {
		t.Fatal(err)
	}
	if state.Image != baseline || rb.Image != baseline || rb.RollbackFrom != current.ID {
		t.Fatalf("rollback image %q, live %q", rb.Image, state.Image)
	}
}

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
	"github.com/pcxx/ops-platform/internal/store"
)

// 回滚必须只认「原始成功发布单」作为制品来源，并且在同一个事务里锁定来源单。
// 这里用一条更晚完成的回滚单做诱饵：按 finished_at 倒序不加 rollback_from 过滤时，
// 旧实现会选中诱饵的镜像，把更早的制品又套回来。
func TestMySQLRollbackUsesOriginalArtifactAndLocksSource(t *testing.T) {
	dsn := os.Getenv("PHASE1_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires isolated MySQL")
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
	svc := NewService(repo, approvals.NewRepository(db), catalog.NewService(catalog.NewRepository(db), nil),
		jobs.NewRepository(db), events, audit.NewRepository(db), db, slog.Default(), nil, true)

	id := uuid.NewString()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO services (id,service_key,name,owner,jenkins_job,created_at) VALUES (?,?,'test','test','','now')", id, id)
	defer func() {
		conn.Exec("DELETE FROM release_events WHERE release_id IN (SELECT id FROM releases WHERE service_id=?)", id)
		conn.Exec("DELETE FROM jobs WHERE ref_id IN (SELECT id FROM releases WHERE service_id=?)", id)
		conn.Exec("DELETE FROM approvals WHERE release_id IN (SELECT id FROM releases WHERE service_id=?)", id)
		conn.Exec("DELETE FROM releases WHERE service_id=?", id)
		conn.Exec("DELETE FROM audit_logs WHERE actor_id=?", id)
		conn.Exec("DELETE FROM services WHERE id=?", id)
	}()

	actor := identity.User{ID: id, Name: "test", Role: identity.RoleAdmin}
	target := deploy.Target{Type: deploy.TypeK8s, ClusterID: "test", Namespace: "test", Deployment: "test"}
	createSuccess := func(version, image, finishedAt string) string {
		t.Helper()
		v, err := svc.Create(ctx, CreateInput{ServiceID: id, Env: "dev", Version: version, Target: target}, actor)
		if err != nil {
			t.Fatalf("create %s: %v", version, err)
		}
		// 直接落成成功单：这里验证的是回滚选品逻辑，不需要真的跑流水线。
		exec("UPDATE releases SET status='success', image=?, finished_at=? WHERE id=?", image, finishedAt, v.ID)
		return v.ID
	}

	digest := func(seed string) string {
		return "registry.local/test/app:" + seed + "@sha256:" + strings.Repeat(seed, 64/len(seed))
	}
	imgV1, imgV2, imgDecoy := digest("a"), digest("b"), digest("c")

	v1 := createSuccess("1.0.0", imgV1, "2026-12-01T00:00:00.000Z")
	v2 := createSuccess("1.1.0", imgV2, "2026-12-02T00:00:00.000Z")

	// 诱饵：一条更晚完成、版本号也是 1.0.0 的回滚单。
	decoy, err := svc.Create(ctx, CreateInput{ServiceID: id, Env: "dev", Version: "1.0.0", Target: target}, actor)
	if err != nil {
		t.Fatalf("create decoy: %v", err)
	}
	exec("UPDATE releases SET status='success', image=?, rollback_from=?, finished_at=? WHERE id=?",
		imgDecoy, v2, "2026-12-03T00:00:00.000Z", decoy.ID)

	rb, err := svc.Rollback(ctx, v2, RollbackInput{ToVersion: "1.0.0"}, actor)
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if rb.Image != imgV1 {
		t.Fatalf("rollback image = %s, want the original v1 artifact %s", rb.Image, imgV1)
	}
	if rb.RollbackFrom != v2 || rb.RollbackToVersion != "1.0.0" {
		t.Fatalf("rollback metadata = from %q to %q", rb.RollbackFrom, rb.RollbackToVersion)
	}
	if rb.SkipBuild != true {
		t.Fatal("rollback must reuse the artifact instead of rebuilding")
	}

	// 回滚单不能再作为回滚基线。
	if _, err := svc.Rollback(ctx, rb.ID, RollbackInput{}, actor); err == nil {
		t.Fatal("rollback of a rollback release was accepted")
	}
	// 失败的发布单也不能作为回滚基线。
	exec("UPDATE releases SET status='failed' WHERE id=?", v1)
	if _, err := svc.Rollback(ctx, v1, RollbackInput{}, actor); err == nil {
		t.Fatal("rollback from a failed release was accepted")
	}
}

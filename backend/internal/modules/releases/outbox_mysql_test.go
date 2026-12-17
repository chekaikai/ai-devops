package releases

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/modules/approvals"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/catalog"
	"github.com/pcxx/ops-platform/internal/outbox"
	"github.com/pcxx/ops-platform/internal/store"
)

// 审批通过与事件投递必须解耦：事务提交后，事件还在 outbox 里等投递，
// 此时进程崩溃也不会丢（下次启动补投）；投递完成后才出现在 release_events。
func TestMySQLApprovalEventIsDeliveredFromOutbox(t *testing.T) {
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
	outboxRepo := outbox.NewRepository(db)
	svc := NewService(repo, approvals.NewRepository(db), catalog.NewService(catalog.NewRepository(db), nil),
		jobs.NewRepository(db), events, audit.NewRepository(db), db, slog.Default(), nil, true)
	svc.AttachOutbox(outboxRepo)

	id := uuid.NewString()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO services (id,service_key,name,owner,jenkins_job,created_at) VALUES (?,?,'test','test','','now')", id, id)
	defer func() {
		conn.Exec("DELETE FROM outbox_events WHERE aggregate_id IN (SELECT id FROM releases WHERE service_id=?)", id)
		conn.Exec("DELETE FROM release_events WHERE release_id IN (SELECT id FROM releases WHERE service_id=?)", id)
		conn.Exec("DELETE FROM jobs WHERE ref_id IN (SELECT id FROM releases WHERE service_id=?)", id)
		conn.Exec("DELETE FROM approvals WHERE release_id IN (SELECT id FROM releases WHERE service_id=?)", id)
		conn.Exec("DELETE FROM releases WHERE service_id=?", id)
		conn.Exec("DELETE FROM audit_logs WHERE actor_id=?", id)
		conn.Exec("DELETE FROM services WHERE id=?", id)
	}()

	actor := identity.User{ID: id, Name: "test", Role: identity.RoleAdmin}
	view, err := svc.Create(ctx, CreateInput{
		ServiceID: id, Env: "dev", Version: "1.0.0",
		Target: deploy.Target{Type: deploy.TypeK8s, ClusterID: "test", Namespace: "test", Deployment: "test"},
	}, actor)
	if err != nil {
		t.Fatal(err)
	}
	approval, err := svc.approvals.FindByRelease(ctx, view.ID)
	if err != nil || approval == nil {
		t.Fatalf("approval=%v err=%v", approval, err)
	}
	if _, err := svc.Approve(ctx, approval.ID, actor, "outbox fixture"); err != nil {
		t.Fatal(err)
	}

	// 审批事务只写了发件箱，事件流里此刻还没有这条状态变更。
	var pending int
	if err := conn.QueryRow("SELECT COUNT(*) FROM outbox_events WHERE aggregate_id=? AND status='pending'", view.ID).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("pending outbox messages = %d, want 1", pending)
	}
	if n := countReleaseEvents(t, conn, view.ID); n != 0 {
		t.Fatalf("event published before delivery: %d", n)
	}

	// 投递后事件进入 release_events（SSE 的数据源），发件箱标记 dispatched。
	dispatcher := outbox.NewDispatcher(outboxRepo, slog.Default(), func(ctx context.Context, m outbox.Message) error {
		var ev Event
		if err := json.Unmarshal(m.Payload, &ev); err != nil {
			return err
		}
		events.Publish(ctx, m.AggregateID, ev)
		return nil
	}, 8)
	if err := dispatcher.DispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countReleaseEvents(t, conn, view.ID); n != 1 {
		t.Fatalf("delivered events = %d, want 1", n)
	}
	var status string
	if err := conn.QueryRow("SELECT status FROM outbox_events WHERE aggregate_id=?", view.ID).Scan(&status); err != nil || status != outbox.StatusDispatched {
		t.Fatalf("outbox status=%s err=%v", status, err)
	}
}

func countReleaseEvents(t *testing.T, conn *sql.DB, releaseID string) int {
	t.Helper()
	var n int
	if err := conn.QueryRow("SELECT COUNT(*) FROM release_events WHERE release_id=? AND payload LIKE '%release.updated%'", releaseID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

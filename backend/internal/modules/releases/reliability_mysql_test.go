package releases

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/modules/approvals"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/catalog"
	"github.com/pcxx/ops-platform/internal/store"
)

func TestMySQLReleaseConcurrencyRollbackAndStream(t *testing.T) {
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
	svc := NewService(repo, approvals.NewRepository(db), catalog.NewService(catalog.NewRepository(db), nil), jobs.NewRepository(db), events, audit.NewRepository(db), db, slog.Default(), nil, true)
	id := uuid.NewString()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO services (id,service_key,name,owner,jenkins_job,created_at) VALUES (?,?,'test','test','','now')", id, id)
	defer conn.Exec("DELETE FROM services WHERE id=?", id)
	defer conn.Exec("DELETE FROM releases WHERE service_id=?", id)
	defer conn.Exec("DELETE FROM release_events WHERE release_id IN (SELECT id FROM releases WHERE service_id=?)", id)
	defer conn.Exec("DELETE FROM jobs WHERE ref_id IN (SELECT id FROM releases WHERE service_id=?)", id)
	actor := identity.User{ID: id, Name: "test", Role: identity.RoleAdmin}
	defer conn.Exec("DELETE FROM audit_logs WHERE actor_id=?", id)
	in := CreateInput{ServiceID: id, Env: "dev", Version: "1.0.0", Target: deploy.Target{Type: deploy.TypeK8s, ClusterID: "test", Namespace: "test", Deployment: "test"}}
	type result struct {
		v   View
		err error
	}
	out := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() { v, err := svc.Create(ctx, in, actor); out <- result{v, err} }()
	}
	one, two := <-out, <-out
	if one.err != nil {
		one, two = two, one
	}
	if one.err != nil || two.err == nil {
		t.Fatalf("concurrent create: %v, %v", one.err, two.err)
	}
	source := one.v.ID
	// Inject a queue write failure for this fixture's release only.
	trigger := "phase1_" + strings.ReplaceAll(id, "-", "")
	exec("CREATE TRIGGER " + trigger + " BEFORE INSERT ON jobs FOR EACH ROW BEGIN IF NEW.ref_id='" + source + "' THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='fixture failure'; END IF; END")
	defer conn.Exec("DROP TRIGGER IF EXISTS " + trigger)
	ap, err := svc.approvals.FindByRelease(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, ap.ID, actor, "fixture"); err == nil {
		t.Fatal("queue failure ignored")
	}
	view, err := svc.Detail(ctx, source)
	if err != nil || view.Status != StatusPendingApproval {
		t.Fatalf("approval escaped rollback: %v %v", view.Status, err)
	}
	ap, err = svc.approvals.FindByRelease(ctx, source)
	if err != nil || ap.Status != approvals.StatusPending {
		t.Fatal("approval committed despite queue failure")
	}
	exec("DROP TRIGGER " + trigger)
	image := "registry.local/test/app:1.0.0@sha256:" + strings.Repeat("a", 64)
	exec("UPDATE releases SET status='success',image=? WHERE id=?", image, source)
	rb, err := svc.Rollback(ctx, source, RollbackInput{}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if rb.RollbackFrom != source || rb.Image != image {
		t.Fatalf("rollback metadata: %+v", rb)
	}
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM jobs WHERE ref_id=? AND status='queued'", rb.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("jobs=%d err=%v", count, err)
	}
	exec("UPDATE releases SET status='failed' WHERE id=?", source)
	if _, err := svc.Retry(ctx, source, actor); err == nil {
		t.Fatal("retry collided with active rollback")
	}
	// Seed two pages in one transaction, then publish from an independent EventStore.
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 0; i < 502; i++ {
		if _, err := tx.Exec("INSERT INTO release_events(release_id,payload,created_at) VALUES (?,?,?)", source, fmt.Sprintf(`{"type":"release.log","line":"line-%d"}`, i), "now"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	streamCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	w := &streamRecorder{ResponseRecorder: httptest.NewRecorder(), caughtUp: make(chan struct{}), cancel: cancel}
	done := make(chan error, 1)
	go func() { done <- events.Stream(streamCtx, w, source, 0) }()
	select {
	case <-w.caughtUp:
	case <-streamCtx.Done():
		t.Fatal("history truncated")
	}
	NewEventStore(db).Publish(ctx, source, Event{Type: "release.log", Line: "other-replica"})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Body.String(), "other-replica") || strings.Count(w.Body.String(), `"line":"line-`) != 502 {
		t.Fatal("incomplete stream")
	}
}

type streamRecorder struct {
	*httptest.ResponseRecorder
	caughtUp chan struct{}
	cancel   context.CancelFunc
	sent     bool
}

func (w *streamRecorder) Flush() {
	w.ResponseRecorder.Flush()
	if !w.sent && strings.Contains(w.Body.String(), "line-501") {
		w.sent = true
		close(w.caughtUp)
	}
	if strings.Contains(w.Body.String(), "other-replica") {
		w.cancel()
	}
}

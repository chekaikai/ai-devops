package jobs

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/store"
)

// Run against a dedicated, initialized MySQL database with no other dispatchers.
func TestMySQLLeaseAndTransaction(t *testing.T) {
	dsn := os.Getenv("PHASE1_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires isolated MySQL")
	}
	conn, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	if _, err := conn.Exec("CREATE TEMPORARY TABLE jobs_template LIKE jobs"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("CREATE TEMPORARY TABLE jobs LIKE jobs_template"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db := &store.DB{DB: conn}
	a, b := NewRepository(db), NewRepository(db)
	ref := uuid.NewString()
	defer conn.Exec("DELETE FROM jobs WHERE ref_id=?", ref)
	sentinel := errors.New("abort")
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		_, err := a.EnqueueTx(ctx, tx, "lease_test", ref)
		if err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	var count int
	if err := conn.QueryRow("SELECT COUNT(*) FROM jobs WHERE ref_id=?", ref).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rolled-back jobs=%d err=%v", count, err)
	}
	id, err := a.Enqueue(ctx, "lease_test", ref)
	if err != nil {
		t.Fatal(err)
	}
	job, err := a.Claim(ctx)
	if err != nil || job == nil || job.ID != id {
		t.Fatalf("claim=%v err=%v", job, err)
	}
	other := NewDispatcher(b, slog.Default(), 1)
	if err := other.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	// A crash between Claim and handler start is safe to reschedule.
	if _, err := conn.Exec("UPDATE jobs SET lease_until=UTC_TIMESTAMP()-INTERVAL 1 SECOND WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := other.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.MarkSucceeded(a.owned(ctx, *job), id); err == nil {
		t.Fatal("old attempt retained ownership")
	}
	job, err = a.Claim(ctx)
	if err != nil || job == nil || job.Attempts != 2 {
		t.Fatalf("safe requeue=%v, err=%v", job, err)
	}
	owned := a.owned(ctx, *job)
	if _, err := db.ExecContext(owned, "UPDATE jobs SET error='alive',handler_started=1 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec("UPDATE jobs SET lease_until=UTC_TIMESTAMP()-INTERVAL 1 SECOND WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := other.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.MarkSucceeded(owned, id); err == nil {
		t.Fatal("expired owner overwrote job")
	}
	var state string
	if err := conn.QueryRow("SELECT status FROM jobs WHERE id=?", id).Scan(&state); err != nil || state != StatusFailed {
		t.Fatalf("state=%s err=%v", state, err)
	}
}

// 毒任务（每次领取后、开始执行前就崩）不能无限重排：
// 达到 max_attempts 后必须领不出来，并由 FailExhausted 收敛为 failed。
func TestMySQLFailExhausted(t *testing.T) {
	dsn := os.Getenv("PHASE1_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires isolated MySQL")
	}
	conn, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	ctx := context.Background()
	repo := NewRepository(&store.DB{DB: conn})

	// 测试库专用：清空排队任务，避免领取到其他用例的残留。
	if _, err := conn.Exec("UPDATE jobs SET status='cancelled' WHERE status IN ('queued','running')"); err != nil {
		t.Fatal(err)
	}
	ref := uuid.NewString()
	defer conn.Exec("DELETE FROM jobs WHERE ref_id=?", ref)

	exhaustedID, freshID := uuid.NewString(), uuid.NewString()
	insert := `INSERT INTO jobs (id,kind,ref_id,status,attempts,max_attempts,cancel_requested,error,created_at,updated_at)
		VALUES (?,?,?,'queued',?,?,0,'',?,?)`
	if _, err := conn.Exec(insert, exhaustedID, "lease_test", ref, 5, 5, "now", "now"); err != nil {
		t.Fatal(err)
	}
	// 未达上限的任务必须还能正常领取，避免误杀。
	if _, err := conn.Exec(insert, freshID, "lease_test", ref, 4, 5, "now2", "now2"); err != nil {
		t.Fatal(err)
	}

	job, err := repo.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if job == nil || job.ID != freshID {
		t.Fatalf("claimed %+v, want the under-limit job", job)
	}
	if again, err := repo.Claim(ctx); err != nil || again != nil {
		t.Fatalf("exhausted job was claimed: %+v err=%v", again, err)
	}

	n, err := repo.FailExhausted(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("FailExhausted affected %d rows, want 1", n)
	}
	var state, reason string
	if err := conn.QueryRow("SELECT status,error FROM jobs WHERE id=?", exhaustedID).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	if state != StatusFailed || reason == "" {
		t.Fatalf("state=%s reason=%q", state, reason)
	}
}

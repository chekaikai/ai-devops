package outbox

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/pcxx/ops-platform/internal/store"
)

func TestBackoffIsBounded(t *testing.T) {
	cases := map[int]time.Duration{
		0: time.Second, 1: time.Second, 2: 2 * time.Second,
		3: 4 * time.Second, 6: 32 * time.Second, 9: 32 * time.Second,
	}
	for attempts, want := range cases {
		if got := backoff(attempts); got != want {
			t.Fatalf("backoff(%d)=%s want %s", attempts, got, want)
		}
	}
}

// Run against a dedicated, initialized MySQL database with no other dispatchers.
func TestMySQLOutboxTransactionAndDelivery(t *testing.T) {
	dsn := os.Getenv("PHASE1_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("requires isolated MySQL")
	}
	conn, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetMaxOpenConns(4)
	ctx := context.Background()
	db := &store.DB{DB: conn}
	repo := NewRepository(db)
	if _, err := conn.Exec("DELETE FROM outbox_events"); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec("DELETE FROM outbox_events")

	payload := []byte(`{"type":"release.updated","status":"approved"}`)

	// 1. 业务事务回滚时，待投递事件必须一起消失。
	sentinel := errors.New("abort")
	err = db.Tx(ctx, func(tx *sql.Tx) error {
		if err := repo.EnqueueTx(ctx, tx, AggregateRelease, "release-1", "release.updated", payload); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("unexpected tx error: %v", err)
	}
	if n := countOutbox(t, conn); n != 0 {
		t.Fatalf("rolled-back message persisted: %d", n)
	}

	// 2. 提交后可见，且领取一次就占住租约，第二个投递器领不到。
	if err := db.Tx(ctx, func(tx *sql.Tx) error {
		return repo.EnqueueTx(ctx, tx, AggregateRelease, "release-1", "release.updated", payload)
	}); err != nil {
		t.Fatal(err)
	}
	msgs, err := repo.claim(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].AggregateID != "release-1" || msgs[0].Attempts != 1 {
		t.Fatalf("claim = %+v", msgs)
	}
	if again, err := repo.claim(ctx, 10); err != nil || len(again) != 0 {
		t.Fatalf("claimed twice within lease: %+v err=%v", again, err)
	}

	// 3. 投递成功后不再可见。
	if err := repo.markDispatched(ctx, msgs[0].ID); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := conn.QueryRow("SELECT status FROM outbox_events WHERE id=?", msgs[0].ID).Scan(&status); err != nil || status != StatusDispatched {
		t.Fatalf("status=%s err=%v", status, err)
	}
	if left, err := repo.claim(ctx, 10); err != nil || len(left) != 0 {
		t.Fatalf("dispatched message reclaimed: %+v err=%v", left, err)
	}

	// 4. 失败按退避重排；达到上限转 dead 留档。
	if err := db.Tx(ctx, func(tx *sql.Tx) error {
		return repo.EnqueueTx(ctx, tx, AggregateRelease, "release-2", "release.finished", payload)
	}); err != nil {
		t.Fatal(err)
	}
	failed, err := repo.claim(ctx, 10)
	if err != nil || len(failed) != 1 {
		t.Fatalf("claim failed message: %+v err=%v", failed, err)
	}
	if err := repo.markRetry(ctx, failed[0], errors.New("sink unavailable"), 8, time.Second); err != nil {
		t.Fatal(err)
	}
	if retry, err := repo.claim(ctx, 10); err != nil || len(retry) != 0 {
		t.Fatalf("retry not delayed: %+v err=%v", retry, err)
	}
	var available time.Time
	if err := conn.QueryRow("SELECT available_at FROM outbox_events WHERE id=?", failed[0].ID).Scan(&available); err != nil {
		t.Fatal(err)
	}
	if !available.After(time.Now().UTC()) {
		t.Fatalf("available_at not pushed into future: %s", available)
	}

	exhausted := Message{ID: failed[0].ID, Attempts: 8}
	if err := repo.markRetry(ctx, exhausted, errors.New("still down"), 8, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow("SELECT status FROM outbox_events WHERE id=?", exhausted.ID).Scan(&status); err != nil || status != StatusDead {
		t.Fatalf("dead status=%s err=%v", status, err)
	}
}

func countOutbox(t *testing.T, conn *sql.DB) int {
	t.Helper()
	var n int
	if err := conn.QueryRow("SELECT COUNT(*) FROM outbox_events").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Package outbox 实现 Transactional Outbox（事务性发件箱）。
//
// 要解决的问题：业务状态变更（发布单转 approved、写入回滚元数据、投递任务）
// 已经在同一个 MySQL 事务里完成，但「通知前端 / 写事件流」这一步是事务提交后
// 再做的。进程如果正好在提交后、事件落库前崩溃或重启，状态变了而事件丢了，
// 前端只能等下一次刷新才知道结果。
//
// 做法：把「要投递的事件」和业务写进同一个事务；后台投递器再从表里取出来
// 投给真正的写入方（release_events + SSE 广播）。代价是 at-least-once：
// 投递成功但标记位没落库时会重复一次，因此消费方必须是幂等的
// （本项目里重复一条 release.updated 只是前端多刷一次，可接受）。
//
// 明确不做的事：不引入 Kafka / Redis。这个平台的事件量与并发都是个位数，
// MySQL 的 SELECT ... FOR UPDATE SKIP LOCKED 足够，也少一个必须运维的组件。
package outbox

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

// 消息状态。
const (
	StatusPending    = "pending"
	StatusDispatched = "dispatched"
	// StatusDead 表示超过最大投递次数，留档供人工排查，不再自动重试。
	StatusDead = "dead"
)

// 聚合类型：目前只有发布单，后续配置下发等模块可直接复用。
const AggregateRelease = "release"

// 领取租约：领取后把 available_at 推到 30 秒之后。
// 投递器在租约内崩溃，消息会在租约到期后重新可见（而不是永久卡在「投递中」）。
const claimLease = 30 * time.Second

// Message 是一条待投递事件。
type Message struct {
	ID            int64
	AggregateType string
	AggregateID   string
	EventType     string
	Payload       []byte
	Attempts      int
	CreatedAt     string
}

// Repository 是发件箱表的读写入口。
type Repository struct {
	db *store.DB
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

// EnqueueTx 在调用方事务内写入一条待投递事件。
//
// 刻意不提供不带 tx 的版本：脱离业务事务的 outbox 写入没有任何保证，
// 只会退化成一个「更慢的异步队列」，那还不如直接调 sink。
func (r *Repository) EnqueueTx(ctx context.Context, tx *sql.Tx, aggregateType, aggregateID, eventType string, payload []byte) error {
	const q = `INSERT INTO outbox_events
		(aggregate_type, aggregate_id, event_type, payload, status, attempts, available_at, created_at)
		VALUES (?, ?, ?, ?, 'pending', 0, UTC_TIMESTAMP(6), ?)`
	if _, err := tx.ExecContext(ctx, q, aggregateType, aggregateID, eventType, string(payload), clock.Now()); err != nil {
		return fmt.Errorf("写入待投递事件失败: %w", err)
	}
	return nil
}

// claim 原子地领取一批到期消息。多副本各自锁不同的行，不会重复投递。
func (r *Repository) claim(ctx context.Context, limit int) ([]Message, error) {
	if limit <= 0 {
		limit = 20
	}
	var out []Message
	err := r.db.Tx(ctx, func(tx *sql.Tx) error {
		const q = `SELECT id, aggregate_type, aggregate_id, event_type, payload, attempts, created_at
			FROM outbox_events
			WHERE status = 'pending' AND available_at <= UTC_TIMESTAMP(6)
			ORDER BY id LIMIT ? FOR UPDATE SKIP LOCKED`
		rows, err := tx.QueryContext(ctx, q, limit)
		if err != nil {
			return fmt.Errorf("领取待投递事件失败: %w", err)
		}
		defer func() { _ = rows.Close() }()

		for rows.Next() {
			var m Message
			var payload string
			if err := rows.Scan(&m.ID, &m.AggregateType, &m.AggregateID, &m.EventType, &payload, &m.Attempts, &m.CreatedAt); err != nil {
				return fmt.Errorf("扫描待投递事件失败: %w", err)
			}
			m.Payload = []byte(payload)
			out = append(out, m)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out) == 0 {
			return nil
		}

		// 领取即占用：把可见时间推到租约之后。投递成功会立刻改 dispatched，
		// 失败会按退避重排，所以这段租约只在「投递器崩溃」时才真正起作用。
		const occupy = `UPDATE outbox_events
			SET attempts = attempts + 1, available_at = UTC_TIMESTAMP(6) + INTERVAL ? SECOND
			WHERE id = ?`
		for i := range out {
			if _, err := tx.ExecContext(ctx, occupy, int(claimLease/time.Second), out[i].ID); err != nil {
				return fmt.Errorf("占用待投递事件失败: %w", err)
			}
			out[i].Attempts++
		}
		return nil
	})
	return out, err
}

// markDispatched 投递成功后落库。
func (r *Repository) markDispatched(ctx context.Context, id int64) error {
	const q = `UPDATE outbox_events SET status='dispatched', dispatched_at=UTC_TIMESTAMP(6), last_error='' WHERE id=?`
	if _, err := r.db.ExecContext(ctx, q, id); err != nil {
		return fmt.Errorf("标记事件已投递失败: %w", err)
	}
	return nil
}

// markRetry 投递失败：未超过上限则按指数退避重排，超过则转 dead 留档。
func (r *Repository) markRetry(ctx context.Context, m Message, cause error, maxAttempts int, delay time.Duration) error {
	reason := cause.Error()
	if m.Attempts >= maxAttempts {
		const dead = `UPDATE outbox_events SET status='dead', last_error=? WHERE id=?`
		if _, err := r.db.ExecContext(ctx, dead, reason, m.ID); err != nil {
			return fmt.Errorf("标记事件为死信失败: %w", err)
		}
		return nil
	}
	const q = `UPDATE outbox_events
		SET available_at = TIMESTAMPADD(MICROSECOND, ?, UTC_TIMESTAMP(6)), last_error=?
		WHERE id=? AND status='pending'`
	if _, err := r.db.ExecContext(ctx, q, delay.Microseconds(), reason, m.ID); err != nil {
		return fmt.Errorf("重排待投递事件失败: %w", err)
	}
	return nil
}

// Sink 是真正的投递动作：把消息写进事件流（release_events）并广播。
// 返回 error 表示本次投递失败，投递器会按退避重试。
type Sink func(ctx context.Context, m Message) error

// Dispatcher 后台轮询发件箱并投递。
type Dispatcher struct {
	repo        *Repository
	log         *slog.Logger
	sink        Sink
	poll        time.Duration
	batch       int
	maxAttempts int

	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// NewDispatcher 创建投递器。maxAttempts 传 0 时取 8 次（约 8 分钟退避总有界）。
func NewDispatcher(repo *Repository, log *slog.Logger, sink Sink, maxAttempts int) *Dispatcher {
	if maxAttempts <= 0 {
		maxAttempts = 8
	}
	return &Dispatcher{
		repo: repo, log: log, sink: sink,
		poll: 500 * time.Millisecond, batch: 20, maxAttempts: maxAttempts,
		stop: make(chan struct{}),
	}
}

// Start 启动轮询。非阻塞。
func (d *Dispatcher) Start() {
	d.wg.Add(1)
	go d.loop()
}

// Stop 停止领取并等待在途投递收尾（最多 5 秒）。
func (d *Dispatcher) Stop() {
	d.stopOnce.Do(func() { close(d.stop) })
	done := make(chan struct{})
	go func() {
		d.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		d.log.Warn("等待事件投递收尾超时，未投递的消息会由其他副本或下次启动继续")
	}
}

// DispatchOnce 立即投递一批到期消息。
// 供运维在「投递器长时间没动静」时手动补投，也用于链路测试。
func (d *Dispatcher) DispatchOnce(ctx context.Context) error { return d.drain(ctx) }

func (d *Dispatcher) loop() {
	defer d.wg.Done()
	ticker := time.NewTicker(d.poll)
	defer ticker.Stop()

	for {
		select {
		case <-d.stop:
			return
		case <-ticker.C:
			if err := d.drain(context.Background()); err != nil {
				d.log.Error("投递事件失败", "error", err)
			}
		}
	}
}

// drain 领取一批并逐条投递。串行是有意的：
// 平台事件量很小，串行能保证同一发布单的事件按 id 顺序到达，
// 前端不会看到「先 finished 再 updated」这种乱序。
func (d *Dispatcher) drain(ctx context.Context) error {
	msgs, err := d.repo.claim(ctx, d.batch)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if err := d.sink(ctx, m); err != nil {
			delay := backoff(m.Attempts)
			if markErr := d.repo.markRetry(ctx, m, err, d.maxAttempts, delay); markErr != nil {
				return markErr
			}
			d.log.Warn("事件投递失败，稍后重试", "id", m.ID, "event", m.EventType,
				"attempts", m.Attempts, "delay", delay, "error", err)
			continue
		}
		if err := d.repo.markDispatched(ctx, m.ID); err != nil {
			return err
		}
	}
	return nil
}

// backoff 返回第 attempts 次失败后的等待时长：1s、2s、4s… 上限 64s。
func backoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 6 {
		attempts = 6
	}
	return time.Second << (attempts - 1)
}

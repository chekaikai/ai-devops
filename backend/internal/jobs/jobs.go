// Package jobs 提供「可持久化、可恢复、可取消」的后台任务队列。
//
// 设计取舍说明：
//
//  1. 不引入 Redis / RabbitMQ。这个平台的任务量是个位数并发，
//     多一个中间件就多一个必须运维的故障点；MySQL 的
//     SELECT ... FOR UPDATE SKIP LOCKED 足以做到多副本下的原子领取（claim）。
//
//  2. 任务状态必须落库，不能只存内存。上一版的发布执行器把「正在跑」放在
//     map 里，进程重启后发布单会永久卡在 deploying——这正是要修的问题。
//
//  3. 取消走「标记 + 轮询」而不是内存 channel 广播。
//     代价是最多 1 秒延迟，换来的是多副本部署时取消请求也能生效。
package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

// 任务类型。业务模块注册同名 handler 来处理。
const (
	KindRelease      = "release"
	KindConfigDeploy = "config_deploy"
	// KindPipeline 是 DAG 流水线执行的调度任务，refID 为 executionID。
	KindPipeline = "pipeline"
)

// 任务状态。注意与业务状态分离：
// 发布单有自己的 pending_approval/success 等状态，这里只描述「任务执行」本身。
const (
	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// Job 是一条任务记录。
type Job struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	RefID           string `json:"refId"`
	Status          string `json:"status"`
	Attempts        int    `json:"attempts"`
	CancelRequested bool   `json:"cancelRequested"`
	Error           string `json:"error"`
	CreatedAt       string `json:"createdAt"`
	UpdatedAt       string `json:"updatedAt"`
}

// Repository 是任务表的读写入口。
type Repository struct {
	db     *store.DB
	worker string
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db, worker: uuid.NewString()} }

// Enqueue 投递一个任务。同一业务对象已有进行中的任务时直接复用，
// 避免「点两次审批通过」产生两个执行器抢同一张发布单。
func (r *Repository) Enqueue(ctx context.Context, kind, refID string) (string, error) {
	var id string
	err := r.db.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		id, err = r.EnqueueTx(ctx, tx, kind, refID)
		return err
	})
	return id, err
}

func (r *Repository) EnqueueTx(ctx context.Context, tx *sql.Tx, kind, refID string) (string, error) {
	const findActive = `SELECT id FROM jobs
		WHERE kind = ? AND ref_id = ? AND status IN ('queued','running')
		ORDER BY created_at DESC LIMIT 1`

	var existing string
	err := tx.QueryRowContext(ctx, findActive, kind, refID).Scan(&existing)
	switch {
	case err == nil:
		return existing, nil
	case !errors.Is(err, sql.ErrNoRows):
		return "", fmt.Errorf("查询进行中的任务失败: %w", err)
	}

	id := uuid.NewString()
	ts := clock.Now()
	const insert = `INSERT INTO jobs (id, kind, ref_id, status, attempts, cancel_requested, error, created_at, updated_at)
	                VALUES (?, ?, ?, 'queued', 0, 0, '', ?, ?)`
	if _, err := tx.ExecContext(ctx, insert, id, kind, refID, ts, ts); err != nil {
		return "", fmt.Errorf("投递任务失败: %w", err)
	}
	return id, nil
}

// Claim 原子地领取最早的一个排队任务。没有任务时返回 (nil, nil)。
//
// MySQL 没有 UPDATE ... RETURNING，改用「事务 + FOR UPDATE SKIP LOCKED」：
// 两个副本同时领取时，各自锁住不同的行，不会重复执行同一个任务。
//
// 领取条件带 attempts < max_attempts：毒任务（每次领取都在开始前崩掉）不能
// 无限重排刷库，超限的任务由 FailExhausted 收敛为 failed 交人工核对。
func (r *Repository) Claim(ctx context.Context) (*Job, error) {
	var claimed *Job
	err := r.db.Tx(ctx, func(tx *sql.Tx) error {
		const q = `SELECT id, kind, ref_id, status, attempts, cancel_requested, error, created_at, updated_at
			FROM jobs WHERE status = 'queued' AND attempts < max_attempts
			ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED`

		job := &Job{}
		err := tx.QueryRowContext(ctx, q).Scan(
			&job.ID, &job.Kind, &job.RefID, &job.Status,
			&job.Attempts, &job.CancelRequested, &job.Error, &job.CreatedAt, &job.UpdatedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("查询待领取任务失败: %w", err)
		}

		now := clock.Now()
		if _, err := tx.ExecContext(ctx,
			`UPDATE jobs SET status = 'running', handler_started=0, worker_id=?, lease_until=UTC_TIMESTAMP(6)+INTERVAL 30 SECOND, attempts = attempts + 1, updated_at = ? WHERE id = ?`,
			r.worker, now, job.ID); err != nil {
			return fmt.Errorf("领取任务失败: %w", err)
		}

		job.Status = StatusRunning
		job.Attempts++
		job.UpdatedAt = now
		claimed = job
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

// MarkSucceeded 标记任务成功。
func (r *Repository) MarkSucceeded(ctx context.Context, id string) error {
	return r.setStatus(ctx, id, StatusSucceeded, "")
}

// MarkFailed 标记任务失败并记录原因。
func (r *Repository) MarkFailed(ctx context.Context, id, reason string) error {
	return r.setStatus(ctx, id, StatusFailed, reason)
}

// MarkCancelled 标记任务被取消。
func (r *Repository) MarkCancelled(ctx context.Context, id string) error {
	return r.setStatus(ctx, id, StatusCancelled, "任务已取消")
}

func (r *Repository) setStatus(ctx context.Context, id, status, reason string) error {
	const q = `UPDATE jobs SET status = ?, error = ?, updated_at = ?, lease_until=NULL, worker_id=NULL WHERE id = ?`
	if _, err := r.db.ExecContext(ctx, q, status, reason, clock.Now(), id); err != nil {
		return fmt.Errorf("更新任务状态失败: %w", err)
	}
	return nil
}

// RequestCancel 给某个业务对象的所有进行中任务打上取消标记。
// 返回被标记的任务数，0 表示当前没有进行中的任务。
func (r *Repository) RequestCancel(ctx context.Context, kind, refID string) (int64, error) {
	const q = `UPDATE jobs SET cancel_requested = 1, updated_at = ?
		WHERE kind = ? AND ref_id = ? AND status IN ('queued','running')`
	res, err := r.db.ExecContext(ctx, q, clock.Now(), kind, refID)
	if err != nil {
		return 0, fmt.Errorf("请求取消任务失败: %w", err)
	}
	return res.RowsAffected()
}

// IsCancelRequested 供执行器轮询取消标记。
func (r *Repository) IsCancelRequested(ctx context.Context, id string) bool {
	const q = `SELECT cancel_requested FROM jobs WHERE id = ?`
	var flag int
	if err := r.db.QueryRowContext(ctx, q, id).Scan(&flag); err != nil {
		// 读不到就当没取消：宁可多跑一步，也不要因为一次查询抖动误杀发布。
		return false
	}
	return flag == 1
}

// ListByStatus 列出指定状态的任务，用于启动恢复。
func (r *Repository) ListByStatus(ctx context.Context, status string) ([]Job, error) {
	const q = `SELECT id, kind, ref_id, status, attempts, cancel_requested, error, created_at, updated_at
		FROM jobs WHERE status = ? ORDER BY created_at`
	rows, err := r.db.QueryContext(ctx, q, status)
	if err != nil {
		return nil, fmt.Errorf("查询任务失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Job
	for rows.Next() {
		var job Job
		if err := rows.Scan(&job.ID, &job.Kind, &job.RefID, &job.Status,
			&job.Attempts, &job.CancelRequested, &job.Error, &job.CreatedAt, &job.UpdatedAt); err != nil {
			return nil, fmt.Errorf("扫描任务失败: %w", err)
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

// ── 执行器 ──────────────────────────────────────────────────

// Handler 是具体任务的执行逻辑。返回 error 表示任务失败。
type Handler interface {
	Handle(ctx context.Context, job Job) error
}

// Recoverer 由业务模块实现：进程重启后把「卡在执行中」的业务状态收敛成可重试的失败态。
// 与 Handler 分开是因为恢复逻辑不应重新执行任务。
type Recoverer interface {
	RecoverInterrupted(ctx context.Context, job Job) (string, error)
}

// Dispatcher 负责轮询任务表并把任务分发给 handler。
type Dispatcher struct {
	repo     *Repository
	log      *slog.Logger
	handlers map[string]Handler
	recover  map[string]Recoverer

	mu      sync.Mutex
	running map[string]context.CancelFunc

	poll          time.Duration
	maxConcurrent int

	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// NewDispatcher 创建执行器。maxConcurrent 限制同时执行的任务数：
// 发布与配置下发会调用外部系统，并发太高反而把 Ansible 打满。
func NewDispatcher(repo *Repository, log *slog.Logger, maxConcurrent int) *Dispatcher {
	if maxConcurrent < 1 {
		maxConcurrent = 1
	}
	return &Dispatcher{
		repo:          repo,
		log:           log,
		handlers:      make(map[string]Handler),
		recover:       make(map[string]Recoverer),
		running:       make(map[string]context.CancelFunc),
		poll:          400 * time.Millisecond,
		maxConcurrent: maxConcurrent,
		stop:          make(chan struct{}),
	}
}

// Register 注册某类任务的执行逻辑。
func (d *Dispatcher) Register(kind string, h Handler) {
	d.handlers[kind] = h
	if r, ok := h.(Recoverer); ok {
		d.recover[kind] = r
	}
}

// Start 启动轮询循环。非阻塞。
func (d *Dispatcher) Start() {
	d.wg.Add(1)
	go d.loop()
}

// Stop 停止领取新任务，并等待在途任务收尾（最多等 5 秒）。
func (d *Dispatcher) Stop() {
	d.stopOnce.Do(func() { close(d.stop) })

	d.mu.Lock()
	for _, cancel := range d.running {
		cancel()
	}
	d.mu.Unlock()

	done := make(chan struct{})
	go func() {
		d.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		d.log.Warn("等待任务收尾超时，存在被强制中断的任务")
	}
}

// Recover takes ownership only after expiry. Interrupted external work needs reconciliation before retry.
func (d *Dispatcher) Recover(ctx context.Context) error {
	// 先收敛超过最大尝试次数的排队任务：它们再也领不出来，
	// 留在 queued 只会让队列看起来「有活却不动」。
	if n, err := d.repo.FailExhausted(ctx); err != nil {
		d.log.Error("收敛超限任务失败", "error", err)
	} else if n > 0 {
		d.log.Warn("任务超过最大尝试次数，已标记失败待人工核对", "count", n)
	}

	for {
		var job Job
		var started bool
		err := d.repo.db.Tx(ctx, func(tx *sql.Tx) error {
			err := tx.QueryRowContext(ctx, `SELECT id,kind,ref_id,attempts,handler_started FROM jobs WHERE status='running' AND (lease_until IS NULL OR lease_until<=UTC_TIMESTAMP(6)) ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&job.ID, &job.Kind, &job.RefID, &job.Attempts, &started)
			if err != nil {
				return err
			}
			if !started {
				// 领取后还没开始执行（handler_started=0）：直接重新排队是安全的，
				// 外部系统一定没被调用过。
				_, err = tx.ExecContext(ctx, "UPDATE jobs SET status='queued',worker_id=NULL,lease_until=NULL WHERE id=?", job.ID)
				return err
			}
			job.Attempts++
			_, err = tx.ExecContext(ctx, "UPDATE jobs SET worker_id=?,attempts=?,lease_until=UTC_TIMESTAMP(6)+INTERVAL 30 SECOND WHERE id=?", d.repo.worker, job.Attempts, job.ID)
			return err
		})
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !started {
			continue
		}

		// 到这里已经重新拿到执行权（worker_id + attempts 都换了），
		// 后续写入用 owned ctx 再过一次执行权校验。
		owned := d.repo.owned(ctx, job)
		status := StatusFailed
		reason := "执行租约过期，请核对外部执行结果后重试"
		rec := d.recover[job.Kind]
		if rec == nil {
			if err := d.repo.setStatus(owned, job.ID, status, reason); err != nil {
				return err
			}
			continue
		}
		resolved, recErr := rec.RecoverInterrupted(owned, job)
		if recErr != nil {
			// 单条恢复失败不能打断整轮：否则这一条过期任务会每 10 秒
			// 把后面所有待恢复的任务一起堵死。收敛成失败并能被人工核对。
			d.log.Error("恢复中断任务失败", "jobId", job.ID, "kind", job.Kind, "error", recErr)
			if err := d.repo.setStatus(owned, job.ID, StatusFailed, "恢复中断任务失败："+recErr.Error()); err != nil {
				return err
			}
			continue
		}
		if resolved != StatusFailed {
			reason = ""
		}
		if err := d.repo.setStatus(owned, job.ID, resolved, reason); err != nil {
			return err
		}
	}
}

// FailExhausted 把已经用完尝试次数的排队任务收敛为失败。
// 这些任务通常是「每次领取后、真正开始执行前就崩溃」，继续重排没有意义。
func (r *Repository) FailExhausted(ctx context.Context) (int64, error) {
	const q = `UPDATE jobs SET status='failed', error=?, worker_id=NULL, lease_until=NULL, updated_at=?
		WHERE status='queued' AND attempts >= max_attempts`
	res, err := r.db.ExecContext(ctx, q, "超过最大尝试次数，请核对外部执行结果后人工处理", clock.Now())
	if err != nil {
		return 0, fmt.Errorf("收敛超限任务失败: %w", err)
	}
	return res.RowsAffected()
}

func (r *Repository) owned(ctx context.Context, job Job) context.Context {
	return store.WithWriteGuard(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM jobs WHERE id=? AND status='running' AND worker_id=? AND attempts=? AND lease_until>UTC_TIMESTAMP(6) FOR UPDATE`, job.ID, r.worker, job.Attempts).Scan(&one)
		if err != nil {
			return fmt.Errorf("任务执行权校验失败: %w", err)
		}
		return nil
	})
}
func (d *Dispatcher) loop() {
	defer d.wg.Done()

	// 空闲时逐步退避：队列没活儿时没必要每 400ms 查一次库（一天几十万次空查）。
	// 领到任务说明可能还有积压，立刻恢复到最快轮询继续消费；
	// 并发已满时保持最快轮询，这样有 worker 空出来能马上接手排队的任务。
	const maxIdlePoll = 2 * time.Second
	interval := d.poll
	timer := time.NewTimer(interval)
	defer timer.Stop()
	recovery := time.NewTicker(10 * time.Second)
	defer recovery.Stop()

	for {
		select {
		case <-d.stop:
			return
		case <-recovery.C:
			if err := d.Recover(context.Background()); err != nil {
				d.log.Error("恢复过期任务失败", "error", err)
			}
		case <-timer.C:
			claimed, capacityFull := d.drain()
			switch {
			case claimed > 0 || capacityFull:
				interval = d.poll
			case interval < maxIdlePoll:
				interval *= 2
				if interval > maxIdlePoll {
					interval = maxIdlePoll
				}
			}
			timer.Reset(interval)
		}
	}
}

// drain 领取并启动任务，直到队列空、并发已满或收到停止信号。
// 返回值 usedFull 表示是否因为并发上限而停下，调用方据此决定要不要继续快速轮询。
func (d *Dispatcher) drain() (claimed int, capacityFull bool) {
	for {
		select {
		case <-d.stop:
			return claimed, false
		default:
		}

		d.mu.Lock()
		active := len(d.running)
		d.mu.Unlock()
		if active >= d.maxConcurrent {
			return claimed, true
		}

		job, err := d.repo.Claim(context.Background())
		if err != nil {
			d.log.Error("领取任务失败", "error", err)
			return claimed, false
		}
		if job == nil {
			return claimed, false
		}
		d.launch(*job)
		claimed++
	}
}

func (d *Dispatcher) launch(job Job) {
	ctx, cancel := context.WithCancel(d.repo.owned(context.Background(), job))

	d.mu.Lock()
	d.running[job.ID] = cancel
	d.mu.Unlock()

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer cancel()
		defer func() {
			d.mu.Lock()
			delete(d.running, job.ID)
			d.mu.Unlock()
		}()

		// 已排队就被取消：不必启动执行器。
		if job.CancelRequested {
			if err := d.repo.MarkCancelled(context.WithoutCancel(ctx), job.ID); err != nil {
				d.log.Error("标记取消失败", "jobId", job.ID, "error", err)
			}
			return
		}

		go d.watchCancel(ctx, job, cancel)

		handler, ok := d.handlers[job.Kind]
		if !ok {
			_ = d.repo.MarkFailed(context.WithoutCancel(ctx), job.ID, "没有注册该类型的任务执行器: "+job.Kind)
			d.log.Error("任务类型未注册", "kind", job.Kind, "jobId", job.ID)
			return
		}

		if _, err := d.repo.db.ExecContext(ctx, "UPDATE jobs SET handler_started=1 WHERE id=?", job.ID); err != nil {
			d.log.Error("确认任务执行权失败", "jobId", job.ID, "error", err)
			return
		}
		d.log.Info("任务开始执行", "jobId", job.ID, "kind", job.Kind, "refId", job.RefID)
		err := handler.Handle(ctx, job)

		// 取消优先于结果判定：被取消的任务即使内部返回 nil 也不该算成功。
		if ctx.Err() != nil {
			if err := d.repo.MarkCancelled(context.WithoutCancel(ctx), job.ID); err != nil {
				d.log.Warn("取消结果未提交", "jobId", job.ID, "error", err)
				return
			}
			d.log.Info("任务已取消", "jobId", job.ID, "kind", job.Kind)
			return
		}
		if err != nil {
			_ = d.repo.MarkFailed(context.WithoutCancel(ctx), job.ID, err.Error())
			d.log.Error("任务执行失败", "jobId", job.ID, "kind", job.Kind, "error", err)
			return
		}
		if err := d.repo.MarkSucceeded(context.WithoutCancel(ctx), job.ID); err != nil {
			d.log.Error("成功结果未提交", "jobId", job.ID, "error", err)
			return
		}
		d.log.Info("任务执行成功", "jobId", job.ID, "kind", job.Kind, "refId", job.RefID)
	}()
}

// watchCancel 轮询取消标记。用轮询而不是内存通知，
// 是为了让「另一个副本收到取消请求」也能生效。
func (d *Dispatcher) watchCancel(ctx context.Context, job Job, cancel context.CancelFunc) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			renewCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			_, err := d.repo.db.ExecContext(renewCtx, "UPDATE jobs SET lease_until=UTC_TIMESTAMP(6)+INTERVAL 30 SECOND WHERE id=?", job.ID)
			stop()
			if err != nil {
				// 续租走的是带执行权守卫的 ctx：失败意味着这条任务已经被别的
				// Worker 接管（worker_id / attempts 变了），必须立刻停手，
				// 否则会和接管者同时写同一张发布单。
				d.log.Warn("任务续租失败，已失去执行权，停止执行", "jobId", job.ID, "error", err)
				cancel()
				return
			}
			if d.repo.IsCancelRequested(ctx, job.ID) {
				d.log.Info("收到取消请求", "jobId", job.ID)
				cancel()
				return
			}
		}
	}
}

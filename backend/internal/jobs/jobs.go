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
	db *store.DB
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

// Enqueue 投递一个任务。同一业务对象已有进行中的任务时直接复用，
// 避免「点两次审批通过」产生两个执行器抢同一张发布单。
func (r *Repository) Enqueue(ctx context.Context, kind, refID string) (string, error) {
	const findActive = `SELECT id FROM jobs
		WHERE kind = ? AND ref_id = ? AND status IN ('queued','running')
		ORDER BY created_at DESC LIMIT 1`

	var existing string
	err := r.db.QueryRowContext(ctx, findActive, kind, refID).Scan(&existing)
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
	if _, err := r.db.ExecContext(ctx, insert, id, kind, refID, ts, ts); err != nil {
		return "", fmt.Errorf("投递任务失败: %w", err)
	}
	return id, nil
}

// Claim 原子地领取最早的一个排队任务。没有任务时返回 (nil, nil)。
//
// MySQL 没有 UPDATE ... RETURNING，改用「事务 + FOR UPDATE SKIP LOCKED」：
// 两个副本同时领取时，各自锁住不同的行，不会重复执行同一个任务。
func (r *Repository) Claim(ctx context.Context) (*Job, error) {
	var claimed *Job
	err := r.db.Tx(ctx, func(tx *sql.Tx) error {
		const q = `SELECT id, kind, ref_id, status, attempts, cancel_requested, error, created_at, updated_at
			FROM jobs WHERE status = 'queued' ORDER BY created_at LIMIT 1 FOR UPDATE SKIP LOCKED`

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
			`UPDATE jobs SET status = 'running', attempts = attempts + 1, updated_at = ? WHERE id = ?`,
			now, job.ID); err != nil {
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
	const q = `UPDATE jobs SET status = ?, error = ?, updated_at = ? WHERE id = ?`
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
	RecoverInterrupted(ctx context.Context, interrupted []Job) error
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

// Recover 在启动时调用一次：把上次进程遗留的 running 任务标记为失败，
// 并通知业务模块收敛自己的状态。
func (d *Dispatcher) Recover(ctx context.Context) error {
	interrupted, err := d.repo.ListByStatus(ctx, StatusRunning)
	if err != nil {
		return err
	}
	if len(interrupted) == 0 {
		return nil
	}

	// 先按类型归组，交给业务模块改业务表，再把任务本身标记失败。
	grouped := make(map[string][]Job)
	for _, job := range interrupted {
		grouped[job.Kind] = append(grouped[job.Kind], job)
	}

	for kind, list := range grouped {
		if rec, ok := d.recover[kind]; ok {
			if err := rec.RecoverInterrupted(ctx, list); err != nil {
				d.log.Error("恢复中断任务失败", "kind", kind, "count", len(list), "error", err)
			}
		}
	}

	for _, job := range interrupted {
		if err := d.repo.MarkFailed(ctx, job.ID, "执行进程重启，任务中断（可重试）"); err != nil {
			d.log.Error("标记中断任务失败", "jobId", job.ID, "error", err)
		}
	}

	d.log.Warn("已收敛上次进程遗留的执行中任务", "count", len(interrupted))
	return nil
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

	for {
		select {
		case <-d.stop:
			return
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
	ctx, cancel := context.WithCancel(context.Background())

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
			if err := d.repo.MarkCancelled(context.Background(), job.ID); err != nil {
				d.log.Error("标记取消失败", "jobId", job.ID, "error", err)
			}
			return
		}

		go d.watchCancel(ctx, job.ID, cancel)

		handler, ok := d.handlers[job.Kind]
		if !ok {
			_ = d.repo.MarkFailed(context.Background(), job.ID, "没有注册该类型的任务执行器: "+job.Kind)
			d.log.Error("任务类型未注册", "kind", job.Kind, "jobId", job.ID)
			return
		}

		d.log.Info("任务开始执行", "jobId", job.ID, "kind", job.Kind, "refId", job.RefID)
		err := handler.Handle(ctx, job)

		// 取消优先于结果判定：被取消的任务即使内部返回 nil 也不该算成功。
		if ctx.Err() != nil {
			_ = d.repo.MarkCancelled(context.Background(), job.ID)
			d.log.Info("任务已取消", "jobId", job.ID, "kind", job.Kind)
			return
		}
		if err != nil {
			_ = d.repo.MarkFailed(context.Background(), job.ID, err.Error())
			d.log.Error("任务执行失败", "jobId", job.ID, "kind", job.Kind, "error", err)
			return
		}
		_ = d.repo.MarkSucceeded(context.Background(), job.ID)
		d.log.Info("任务执行成功", "jobId", job.ID, "kind", job.Kind, "refId", job.RefID)
	}()
}

// watchCancel 轮询取消标记。用轮询而不是内存通知，
// 是为了让「另一个副本收到取消请求」也能生效。
func (d *Dispatcher) watchCancel(ctx context.Context, jobID string, cancel context.CancelFunc) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if d.repo.IsCancelRequested(context.Background(), jobID) {
				d.log.Info("收到取消请求", "jobId", jobID)
				cancel()
				return
			}
		}
	}
}

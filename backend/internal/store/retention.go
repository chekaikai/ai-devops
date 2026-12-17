package store

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/pcxx/ops-platform/internal/clock"
)

// RetentionPolicy 控制各类只增不删表的保留天数（0 表示跳过该表）。
type RetentionPolicy struct {
	AuditDays     int
	EventsDays    int
	JobsDays      int
	OutboxDays    int
	AIOpsRunsDays int
	Interval      time.Duration
}

// RetentionReport 记录一次清理各表删除的行数。
type RetentionReport struct {
	AuditLogs      int64
	ReleaseEvents  int64
	PipelineEvents int64
	Jobs           int64
	OutboxEvents   int64
	AIOpsRuns      int64
}

func (r RetentionReport) Total() int64 {
	return r.AuditLogs + r.ReleaseEvents + r.PipelineEvents + r.Jobs + r.OutboxEvents + r.AIOpsRuns
}

// RetentionCleaner 后台定时清理过期的审计日志、事件流、终态任务、发件箱和巡检历史。
// 多副本下通过 MySQL 命名锁互斥，每批最多删 retentionBatchSize 行，避免大事务锁表。
type RetentionCleaner struct {
	db     *DB
	policy RetentionPolicy
	log    *slog.Logger

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

const (
	retentionLockName   = "ops_platform_data_retention"
	retentionBatchSize  = 1000
	retentionMaxBatches = 50 // 单轮每张表最多删 5 万行，防止单次清理占用过久
)

func NewRetentionCleaner(db *DB, policy RetentionPolicy, log *slog.Logger) *RetentionCleaner {
	if log == nil {
		log = slog.Default()
	}
	return &RetentionCleaner{db: db, policy: policy, log: log}
}

// Start 启动定时清理协程；Interval <= 0 时不启动。
func (c *RetentionCleaner) Start() {
	if c.policy.Interval <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	c.done = make(chan struct{})

	go func() {
		defer close(c.done)
		// 启动后延迟 2 分钟首次清理，避免与启动期迁移/流量抢占资源。
		initial := time.NewTimer(2 * time.Minute)
		defer initial.Stop()
		select {
		case <-ctx.Done():
			return
		case <-initial.C:
			c.runOnceWithLock(ctx)
		}

		ticker := time.NewTicker(c.policy.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.runOnceWithLock(ctx)
			}
		}
	}()
}

// Stop 停止定时清理并等待当前轮次收尾。
func (c *RetentionCleaner) Stop() {
	c.mu.Lock()
	cancel := c.cancel
	done := c.done
	c.cancel = nil
	c.done = nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (c *RetentionCleaner) runOnceWithLock(ctx context.Context) {
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	release, ok, err := c.db.TryAdvisoryLock(runCtx, retentionLockName)
	if err != nil {
		c.log.Warn("数据清理获取分布式锁失败", "error", err)
		return
	}
	if !ok {
		return
	}
	defer release()

	rep, err := c.RunOnce(runCtx, time.Now().UTC())
	if err != nil {
		c.log.Warn("历史数据清理部分失败", "error", err, "deleted", rep.Total())
		return
	}
	if rep.Total() > 0 {
		c.log.Info("历史数据清理完成",
			"auditLogs", rep.AuditLogs,
			"releaseEvents", rep.ReleaseEvents,
			"pipelineEvents", rep.PipelineEvents,
			"jobs", rep.Jobs,
			"outboxEvents", rep.OutboxEvents,
			"aiopsRuns", rep.AIOpsRuns,
		)
	}
}

// RunOnce 执行一次清理，按 now 计算各表的截止时间。
func (c *RetentionCleaner) RunOnce(ctx context.Context, now time.Time) (RetentionReport, error) {
	var rep RetentionReport
	var firstErr error
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	if c.policy.AuditDays > 0 {
		cutoff := clock.Format(now.AddDate(0, 0, -c.policy.AuditDays))
		n, err := c.deleteInBatches(ctx, `DELETE FROM audit_logs WHERE created_at < ? LIMIT ?`, cutoff)
		rep.AuditLogs = n
		recordErr(err)
	}
	if c.policy.EventsDays > 0 {
		cutoff := clock.Format(now.AddDate(0, 0, -c.policy.EventsDays))
		n1, err := c.deleteInBatches(ctx, `DELETE FROM release_events WHERE created_at < ? LIMIT ?`, cutoff)
		rep.ReleaseEvents = n1
		recordErr(err)
		n2, err := c.deleteInBatches(ctx, `DELETE FROM pipeline_events WHERE created_at < ? LIMIT ?`, cutoff)
		rep.PipelineEvents = n2
		recordErr(err)
	}
	if c.policy.JobsDays > 0 {
		cutoff := clock.Format(now.AddDate(0, 0, -c.policy.JobsDays))
		n, err := c.deleteInBatches(ctx,
			`DELETE FROM jobs WHERE status IN ('succeeded', 'failed', 'cancelled') AND updated_at < ? LIMIT ?`, cutoff)
		rep.Jobs = n
		recordErr(err)
	}
	if c.policy.OutboxDays > 0 {
		cutoff := clock.Format(now.AddDate(0, 0, -c.policy.OutboxDays))
		n, err := c.deleteInBatches(ctx,
			`DELETE FROM outbox_events WHERE status IN ('dispatched', 'dead') AND created_at < ? LIMIT ?`, cutoff)
		rep.OutboxEvents = n
		recordErr(err)
	}
	if c.policy.AIOpsRunsDays > 0 {
		cutoff := clock.Format(now.AddDate(0, 0, -c.policy.AIOpsRunsDays))
		n, err := c.deleteInBatches(ctx, `DELETE FROM aiops_runs WHERE run_at < ? LIMIT ?`, cutoff)
		rep.AIOpsRuns = n
		recordErr(err)
	}
	return rep, firstErr
}

func (c *RetentionCleaner) deleteInBatches(ctx context.Context, query, cutoff string) (int64, error) {
	var total int64
	for i := 0; i < retentionMaxBatches; i++ {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		res, err := c.db.ExecContext(ctx, query, cutoff, retentionBatchSize)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < retentionBatchSize {
			break
		}
	}
	return total, nil
}

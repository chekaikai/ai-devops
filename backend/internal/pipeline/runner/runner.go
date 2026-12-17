// Package runner 把 DAG 引擎接到平台的任务队列上。
//
// 第二阶段是「进程内 Runner」：任务由 jobs.Dispatcher 领取，Runner 调用引擎推进执行。
// 第四阶段会替换成 Kubernetes Runner（每次执行起一个 Job/Pod），
// 届时只需换掉这个 Handler，引擎与服务层不用改。
package runner

import (
	"context"
	"errors"
	"log/slog"

	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/pipeline/engine"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

type Runner struct {
	engine *engine.Engine
	store  engine.Store
	log    *slog.Logger
}

// Runner 同时被任务队列当作执行器与恢复器使用。
var (
	_ jobs.Handler   = (*Runner)(nil)
	_ jobs.Recoverer = (*Runner)(nil)
)

func New(e *engine.Engine, store engine.Store, log *slog.Logger) *Runner {
	if log == nil {
		log = slog.Default()
	}
	return &Runner{engine: e, store: store, log: log}
}

// Handle 执行一个流水线任务。
//
// 注意返回值语义：流水线业务失败（某步失败、审批驳回、超时）
// 已经在数据库里体现为执行状态，这里返回 nil——任务本身「跑完了」。
// 只有数据库/引擎异常才返回 error，交给任务队列重试并把任务标记失败。
func (r *Runner) Handle(ctx context.Context, job jobs.Job) error {
	if err := r.engine.Execute(ctx, job.RefID); err != nil {
		if errors.Is(err, engine.ErrNotOwned) {
			// 执行权已经被别的 Worker 接管：静默退出，避免两边同时写同一执行。
			r.log.Warn("流水线执行权已失效，停止推进", "execution", job.RefID)
			return nil
		}
		return err
	}
	return nil
}

// RecoverInterrupted 由任务队列在租约过期后调用。
// 返回的任务状态会被写回 jobs 表，执行状态由引擎的恢复逻辑落库。
func (r *Runner) RecoverInterrupted(ctx context.Context, job jobs.Job) (string, error) {
	status, err := engine.RecoverInterrupted(ctx, r.store, job.RefID)
	if err != nil {
		return jobs.StatusFailed, err
	}
	if status == model.StatusSuccess {
		return jobs.StatusSucceeded, nil
	}
	return jobs.StatusFailed, nil
}

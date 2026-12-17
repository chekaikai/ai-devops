package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/pipeline/events"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

// RecoverInterrupted 收敛「Worker 失联后遗留的执行」。
//
// 关键取舍：不重新执行已经在跑的步骤。
// 步骤可能已经调用了外部系统（推送镜像、改了集群），平台无法确认它是否生效，
// 盲目重跑会造成「同一版本部署两次」或「两个构建抢同一 tag」。
// 因此这里把在途步骤标记为失败、其余未开始步骤标记为取消，
// 让操作者核对外部结果后手动重试——与第一阶段任务租约的语义保持一致。
func RecoverInterrupted(ctx context.Context, store Store, executionID string) (model.Status, error) {
	ex, err := store.LoadExecution(ctx, executionID)
	if err != nil {
		return "", err
	}
	if ex.Status.Terminal() {
		return ex.Status, nil
	}

	steps, err := store.LoadSteps(ctx, executionID)
	if err != nil {
		return "", err
	}
	stages, err := store.LoadStages(ctx, executionID)
	if err != nil {
		return "", err
	}

	now := clock.Now()
	ex.Status = model.StatusFailed
	ex.Error = "执行租约过期，已停止；请核对外部系统结果后重试"
	ex.FinishedAt = now

	err = store.Update(ctx, executionID, func(tx Tx) error {
		if err := tx.SaveExecution(ctx, ex); err != nil {
			return err
		}
		for _, st := range steps {
			if st.Status.Terminal() {
				continue
			}
			evType := events.TypeStepCanceled
			message := "执行中断，该步骤尚未开始"
			if st.Status == model.StatusRunning {
				// 只有「已经开始执行」的步骤存在外部副作用，需要人工核对。
				evType = events.TypeStepFailed
				message = "执行中断：Worker 在步骤执行期间失联，请核对外部系统结果"
			}
			st.Status = model.StatusFailed
			st.Error = message
			st.FinishedAt = now
			if evType == events.TypeStepCanceled {
				st.Status = model.StatusCanceled
			}
			if err := tx.SaveStep(ctx, st); err != nil {
				return err
			}
			if err := tx.AppendEvent(ctx, &events.Event{
				Type:        evType,
				ExecutionID: ex.ID,
				StepKey:     st.StepKey,
				Status:      string(st.Status),
				Message:     message,
				CreatedAt:   now,
			}); err != nil {
				return err
			}
		}
		if err := saveStages(ctx, tx, ex, stages, steps); err != nil {
			return err
		}
		return tx.AppendEvent(ctx, &events.Event{
			Type:        events.TypeExecutionRecovered,
			ExecutionID: ex.ID,
			Status:      string(model.StatusFailed),
			Message:     ex.Error,
			CreatedAt:   now,
		})
	})
	if err != nil {
		return model.StatusFailed, fmt.Errorf("恢复中断执行失败: %w", err)
	}
	return model.StatusFailed, nil
}

// CancelExecution 把一次执行同步收敛为 canceled 终态。
//
// 与 RecoverInterrupted 的区别和存在理由：
// 取消请求先由 Service 落 cancel_requested 标记，再由引擎在调度点读标记收敛。
// 但引擎只有在被调度到时才会读标记：
//   - queued/pending：任务可能还在队列里，dispatcher 一旦发现 cancel 标记就
//     直接 MarkCancelled 短路，根本不会调用 handler；
//   - waiting_approval：审批等待态没有活动任务，审批通过前不会有任务被调度。
//
// 这些状态下标记无人消费，执行会永久停在非终态。因此取消必须主动收敛一次，
// 与引擎自身的调度无关。running 态下引擎也会收敛，这里提前收敛是幂等的：
// finish 对已终态的执行与步骤直接跳过（见 finish 的 Terminal 判断）。
//
// 幂等性保证：已经终态的执行原样返回，不改写历史事实。
func CancelExecution(ctx context.Context, store Store, executionID string) (model.Status, error) {
	ex, err := store.LoadExecution(ctx, executionID)
	if err != nil {
		return "", err
	}
	if ex.Status.Terminal() {
		return ex.Status, nil
	}

	steps, err := store.LoadSteps(ctx, executionID)
	if err != nil {
		return "", err
	}
	stages, err := store.LoadStages(ctx, executionID)
	if err != nil {
		return "", err
	}

	now := clock.Now()
	message := "执行已取消"
	ex.Status = model.StatusCanceled
	ex.Error = message
	ex.FinishedAt = now
	// 收敛是用户主动取消，显式置位，避免运行中的调度循环再把它改回 running。
	ex.CancelRequested = true

	err = store.Update(ctx, executionID, func(tx Tx) error {
		if err := tx.SaveExecution(ctx, ex); err != nil {
			return err
		}
		for _, st := range steps {
			if st.Status.Terminal() {
				continue
			}
			st.Status = model.StatusCanceled
			st.Error = message
			if st.FinishedAt == "" {
				st.FinishedAt = now
			}
			if err := tx.SaveStep(ctx, st); err != nil {
				return err
			}
			if err := tx.AppendEvent(ctx, &events.Event{
				Type:        events.TypeStepCanceled,
				ExecutionID: ex.ID,
				StepKey:     st.StepKey,
				Status:      string(model.StatusCanceled),
				Message:     message,
				CreatedAt:   now,
			}); err != nil {
				return err
			}
		}
		if err := saveStages(ctx, tx, ex, stages, steps); err != nil {
			return err
		}
		return tx.AppendEvent(ctx, &events.Event{
			Type:        events.TypeExecutionCanceled,
			ExecutionID: ex.ID,
			Status:      string(model.StatusCanceled),
			Message:     message,
			CreatedAt:   now,
		})
	})
	if err != nil {
		return "", fmt.Errorf("收敛取消状态失败: %w", err)
	}
	return model.StatusCanceled, nil
}

// ErrNotOwned 由仓储在「执行权校验失败」时返回，用于区分
// 「任务已被别的 Worker 接管」与真正的数据库故障。
var ErrNotOwned = errors.New("任务执行权已失效")

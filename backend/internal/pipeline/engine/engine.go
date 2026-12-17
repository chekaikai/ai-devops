// Package engine 是第二阶段的 DAG 流水线执行引擎。
//
// 它只做三件事：
//   - 按依赖关系决定「下一步能跑什么」（scheduler）；
//   - 在限定的并发内执行步骤，并把每次尝试、日志、制品落库（executor）；
//   - 维护执行 / 阶段 / 步骤三层状态机，处理审批、取消、超时与中断恢复。
//
// 引擎不直接持有数据库句柄：持久化通过 Store 接口注入，
// 因此 DAG 语义可以用内存实现完整测试，不需要起 MySQL。
package engine

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/pipeline/events"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

// 单个步骤最多保留的日志行数。超出的部分丢弃并留一条提示：
// 一条把整个构建日志打 10 万行的流水线，数据库和浏览器都扛不住。
const maxLogLinesPerStep = 5000

type Engine struct {
	store   Store
	exec    *Executor
	emitter Emitter
	log     *slog.Logger
	// retryBase 是重试退避的基数。默认 2 秒；单测里调小，避免为了验证
	// 重试语义真的等上几秒。
	retryBase time.Duration
}

func New(store Store, manager *plugins.Manager, emitter Emitter, log *slog.Logger) *Engine {
	if log == nil {
		log = slog.Default()
	}
	return &Engine{store: store, exec: NewExecutor(manager), emitter: emitter, log: log, retryBase: 2 * time.Second}
}

// Execute 推进一次执行，直到进入终态或等待审批。
//
// 返回值只表示「引擎自身是否正常完成调度」：
// 流水线业务失败（某步失败、超时）会落库成执行状态并返回 nil；
// 返回 error 意味着数据库/基础设施异常，任务队列会按失败重试。
func (e *Engine) Execute(ctx context.Context, executionID string) error {
	ex, err := e.store.LoadExecution(ctx, executionID)
	if err != nil {
		return err
	}
	if ex.Status.Terminal() {
		return nil
	}

	steps, err := e.store.LoadSteps(ctx, executionID)
	if err != nil {
		return err
	}
	stages, err := e.store.LoadStages(ctx, executionID)
	if err != nil {
		return err
	}

	// 变量优先级（低 → 高）：YAML 快照里的默认变量 → 平台变量表 → 单次执行覆盖。
	// 快照变量随版本固定，即使后来平台变量表被改动，历史版本重跑仍能复现当时的默认值。
	stored, secretKeys, err := e.store.LoadVariables(ctx, ex.PipelineID)
	if err != nil {
		return err
	}
	vars := make(map[string]string, len(ex.Snapshot.Variables)+len(stored)+len(ex.Variables))
	for key, value := range ex.Snapshot.Variables {
		vars[key] = value
	}
	for key, value := range stored {
		vars[key] = value
	}
	for key, value := range ex.Variables {
		vars[key] = value
	}
	secrets := SecretValues(vars, secretKeys)

	// 写库统一走不带取消的 ctx：取消/超时后仍然要把终态、事件和阶段聚合落库，
	// 否则执行会永久停在 running。WithWriteGuard 的值仍然保留在 ctx 里。
	book := context.WithoutCancel(ctx)
	// 已经在 running 的执行（例如基础设施错误后任务重试）不重复发「开始」事件。
	if ex.Status != model.StatusRunning {
		if err := e.start(book, ex); err != nil {
			return err
		}
	}

	// 整体超时：从首次开始时间算，重启恢复后不会「重新计时」。
	var deadline time.Time
	if ex.Snapshot.TimeoutSec > 0 && ex.StartedAt != "" {
		if started, err := clock.Parse(ex.StartedAt); err == nil {
			deadline = started.Add(time.Duration(ex.Snapshot.TimeoutSec) * time.Second)
		}
	}
	runCtx := ctx
	if !deadline.IsZero() {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}

	for {
		if ctx.Err() != nil {
			return e.finish(context.WithoutCancel(ctx), ex, steps, stages, model.StatusCanceled, "执行已取消")
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return e.finish(context.WithoutCancel(ctx), ex, steps, stages, model.StatusTimeout, "执行超过整体超时时间")
		}
		// 取消标记兜底：取消请求由另一个副本写入时，本进程的任务 ctx
		// 也会由任务队列在一秒内取消；这里再查一次库，覆盖引擎刚启动的窗口。
		if current, err := e.store.LoadExecution(book, executionID); err == nil && current.CancelRequested {
			ex.CancelRequested = true
			return e.finish(context.WithoutCancel(ctx), ex, steps, stages, model.StatusCanceled, "执行已取消")
		}

		plan, err := BuildPlan(ex.Snapshot, steps, vars)
		if err != nil {
			return e.finish(context.WithoutCancel(ctx), ex, steps, stages, model.StatusFailed, err.Error())
		}

		if len(plan.Skip) > 0 {
			for _, key := range plan.Skip {
				if err := e.markSkipped(book, ex, steps[key]); err != nil {
					return err
				}
			}
			if err := e.syncStages(book, ex, stages, steps); err != nil {
				return err
			}
			continue
		}

		if len(plan.Ready) == 0 {
			if plan.Pending == 0 {
				break
			}
			if plan.Waiting > 0 {
				return e.setWaiting(book, ex, stages, steps)
			}
			// 理论上不会到这里：批次是同步等待的，不存在「有在途步骤但没就绪步骤」。
			// 真到了这里说明状态机有洞，收敛成失败比无限循环好排查。
			return e.finish(context.WithoutCancel(ctx), ex, steps, stages, model.StatusFailed, "调度停滞：没有可执行步骤，也没有在途步骤")
		}

		progress, waiting, err := e.runBatch(runCtx, ex, steps, plan.Ready, vars, secrets)
		if err != nil {
			return err
		}
		if err := e.syncStages(book, ex, stages, steps); err != nil {
			return err
		}
		if !progress {
			if waiting {
				return e.setWaiting(book, ex, stages, steps)
			}
			return e.finish(context.WithoutCancel(ctx), ex, steps, stages, model.StatusFailed, "调度停滞：可执行步骤没有产生状态变化")
		}
	}

	status, message := FinalStatus(ex.Snapshot, steps, ex.CancelRequested, false)
	return e.finish(context.WithoutCancel(ctx), ex, steps, stages, status, message)
}

// start 把执行从 queued / waiting_approval 推进到 running。
func (e *Engine) start(ctx context.Context, ex *model.Execution) error {
	previous := ex.Status
	now := clock.Now()
	ex.Status = model.StatusRunning
	ex.Error = ""
	if ex.StartedAt == "" {
		ex.StartedAt = now
	}

	return e.store.Update(ctx, ex.ID, func(tx Tx) error {
		if err := tx.SaveExecution(ctx, ex); err != nil {
			return err
		}
		ev := &events.Event{
			Type:        events.TypeExecutionStarted,
			ExecutionID: ex.ID,
			Status:      string(ex.Status),
			Message:     "开始执行",
			CreatedAt:   now,
		}
		if previous == model.StatusWaitingApproval {
			ev.Message = "审批通过，继续执行"
		}
		return tx.AppendEvent(ctx, ev)
	})
}

type stepResult struct {
	step     *model.StepExecution
	progress bool
	waiting  bool
	err      error
}

// runBatch 并行执行一批就绪步骤。
//
// 并发只在本批次内部生效：不同批次之间严格同步，保证「上游全部结束」
// 这个条件在依赖判断时一定成立，不需要额外的状态同步。
func (e *Engine) runBatch(ctx context.Context, ex *model.Execution, steps map[string]*model.StepExecution, ready []string, vars map[string]string, secrets []string) (bool, bool, error) {
	index := ex.Snapshot.StepByKey()
	sem := make(chan struct{}, ex.Snapshot.Parallel())

	type task struct {
		step model.Step
		exec *model.StepExecution
	}
	tasks := make([]task, 0, len(ready))
	for _, key := range ready {
		step, ok := index[key]
		if !ok {
			continue
		}
		tasks = append(tasks, task{step: step, exec: steps[key]})
	}

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		progress bool
		waiting  bool
		firstErr error
	)
	for _, t := range tasks {
		wg.Add(1)
		go func(t task) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				e.finishStepCanceled(context.WithoutCancel(ctx), ex, t.exec, "执行已取消")
				return
			}
			defer func() { <-sem }()

			res := e.runStep(ctx, ex, t.step, t.exec, vars, secrets)
			mu.Lock()
			defer mu.Unlock()
			if res.err != nil && firstErr == nil {
				firstErr = res.err
			}
			if res.progress {
				progress = true
			}
			if res.waiting {
				waiting = true
			}
			if res.step != nil {
				steps[t.step.Key] = res.step
			}
		}(t)
	}
	wg.Wait()
	return progress, waiting, firstErr
}

// runStep 执行单个步骤：审批门 → 重试循环 → 落终态。
func (e *Engine) runStep(ctx context.Context, ex *model.Execution, step model.Step, st *model.StepExecution, vars map[string]string, secrets []string) stepResult {
	if st == nil {
		return stepResult{err: errors.New("步骤执行记录缺失: " + step.Key)}
	}

	if step.Approval {
		approval, err := e.store.LoadApproval(ctx, ex.ID, step.Key)
		if err != nil {
			return stepResult{step: st, err: err}
		}
		if approval == nil || approval.Status == model.ApprovalPending {
			if st.Status != model.StatusWaitingApproval {
				if err := e.requestApproval(ctx, ex, step, st); err != nil {
					return stepResult{step: st, err: err}
				}
				return stepResult{step: st, waiting: true, progress: true}
			}
			return stepResult{step: st, waiting: true}
		}
		if approval.Status == model.ApprovalRejected {
			if st.Status != model.StatusFailed {
				if err := e.finishStep(ctx, ex, st, model.StatusFailed, "审批未通过："+approval.Comment, events.TypeStepFailed); err != nil {
					return stepResult{step: st, err: err}
				}
				return stepResult{step: st, progress: true}
			}
			return stepResult{step: st}
		}
	}

	// 纯审批节点：没有插件，审批通过即完成。
	if step.Plugin == "" {
		if st.Status == model.StatusSuccess {
			return stepResult{step: st}
		}
		if err := e.finishStep(ctx, ex, st, model.StatusSuccess, "审批通过", events.TypeStepSucceeded); err != nil {
			return stepResult{step: st, err: err}
		}
		return stepResult{step: st, progress: true}
	}

	maxAttempts := step.Retries + 1
	for attempt := st.Attempts + 1; attempt <= maxAttempts; attempt++ {
		if ctx.Err() != nil {
			status := model.StatusCanceled
			message := "执行已取消"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				status = model.StatusTimeout
				message = "执行超过整体超时时间"
			}
			_ = e.finishStep(context.WithoutCancel(ctx), ex, st, status, message, events.TypeStepCanceled)
			return stepResult{step: st, progress: true}
		}

		now := clock.Now()
		st.Attempts = attempt
		st.Status = model.StatusRunning
		st.Error = ""
		if st.StartedAt == "" {
			st.StartedAt = now
		}
		if err := e.store.Update(ctx, ex.ID, func(tx Tx) error {
			if err := tx.SaveStep(ctx, st); err != nil {
				return err
			}
			return tx.AppendEvent(ctx, &events.Event{
				Type:        events.TypeStepStarted,
				ExecutionID: ex.ID,
				StepKey:     step.Key,
				Status:      string(model.StatusRunning),
				Message:     step.Name,
				Data:        map[string]any{"attempt": attempt, "maxAttempts": maxAttempts},
				CreatedAt:   now,
			})
		}); err != nil {
			return stepResult{step: st, err: err}
		}

		logCount := 0
		logLine := func(line string) {
			if logCount >= maxLogLinesPerStep {
				if logCount == maxLogLinesPerStep {
					logCount++
					e.emit(context.WithoutCancel(ctx), events.Event{
						Type:        events.TypeStepLog,
						ExecutionID: ex.ID,
						StepKey:     step.Key,
						Message:     "日志超过上限，后续输出已省略",
						CreatedAt:   clock.Now(),
					})
				}
				return
			}
			logCount++
			line = Redact(strings.TrimRight(line, "\r\n"), secrets)
			if line == "" {
				return
			}
			e.emit(context.WithoutCancel(ctx), events.Event{
				Type:        events.TypeStepLog,
				ExecutionID: ex.ID,
				StepKey:     step.Key,
				Message:     line,
				CreatedAt:   clock.Now(),
			})
		}

		resolved, runErr := e.resolveStepInputs(ctx, ex.ID, step, vars)
		var output map[string]any
		if runErr == nil {
			output, runErr = e.exec.Run(ctx, resolved, ex.ID, vars, logLine)
		}
		if runErr == nil {
			artifacts := Artifacts(output, ex.ID, step.Key)
			if err := e.finishStepWithOutput(ctx, ex, st, model.StatusSuccess, "", events.TypeStepSucceeded, output, artifacts, secrets); err != nil {
				return stepResult{step: st, err: err}
			}
			return stepResult{step: st, progress: true}
		}

		// 判定失败类型：整体超时 / 单步超时 / 取消 / 业务失败。
		status := model.StatusFailed
		message := Redact(runErr.Error(), secrets)
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			status = model.StatusTimeout
			message = "执行超过整体超时时间"
		case ctx.Err() != nil:
			status = model.StatusCanceled
			message = "执行已取消"
		case errors.Is(runErr, context.DeadlineExceeded):
			status = model.StatusTimeout
			message = "步骤执行超时"
		}

		if status != model.StatusFailed || attempt >= maxAttempts {
			evType := events.TypeStepFailed
			if status == model.StatusTimeout {
				evType = events.TypeStepTimedOut
			}
			if status == model.StatusCanceled {
				evType = events.TypeStepCanceled
			}
			if err := e.finishStep(context.WithoutCancel(ctx), ex, st, status, message, evType); err != nil {
				return stepResult{step: st, err: err}
			}
			return stepResult{step: st, progress: true}
		}

		// 还有重试机会：记录一次重试事件，退避后继续。
		st.Error = message
		delay := e.retryBase * time.Duration(attempt)
		if delay > 30*time.Second {
			delay = 30 * time.Second
		}
		if err := e.store.Update(ctx, ex.ID, func(tx Tx) error {
			if err := tx.SaveStep(ctx, st); err != nil {
				return err
			}
			return tx.AppendEvent(ctx, &events.Event{
				Type:        events.TypeStepRetrying,
				ExecutionID: ex.ID,
				StepKey:     step.Key,
				Status:      string(model.StatusRunning),
				Message:     message,
				Data:        map[string]any{"attempt": attempt, "nextAttempt": attempt + 1, "delaySeconds": int(delay.Seconds())},
				CreatedAt:   clock.Now(),
			})
		}); err != nil {
			return stepResult{step: st, err: err}
		}
		e.log.Warn("步骤失败，准备重试", "execution", ex.ID, "step", step.Key, "attempt", attempt, "error", message)

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				_ = e.finishStep(context.WithoutCancel(ctx), ex, st, model.StatusTimeout, "执行超过整体超时时间", events.TypeStepTimedOut)
			} else {
				_ = e.finishStep(context.WithoutCancel(ctx), ex, st, model.StatusCanceled, "执行已取消", events.TypeStepCanceled)
			}
			return stepResult{step: st, progress: true}
		case <-timer.C:
		}
	}

	return stepResult{step: st}
}

// requestApproval 创建审批记录并把步骤挂起。
func (e *Engine) requestApproval(ctx context.Context, ex *model.Execution, step model.Step, st *model.StepExecution) error {
	now := clock.Now()
	approval := &model.Approval{
		ID:          uuid.NewString(),
		ExecutionID: ex.ID,
		StepKey:     step.Key,
		Status:      model.ApprovalPending,
		RequestedAt: now,
	}
	return e.store.Update(ctx, ex.ID, func(tx Tx) error {
		if err := tx.RequestApproval(ctx, approval); err != nil {
			return err
		}
		st.Status = model.StatusWaitingApproval
		st.Error = ""
		if st.StartedAt == "" {
			st.StartedAt = now
		}
		if err := tx.SaveStep(ctx, st); err != nil {
			return err
		}
		return tx.AppendEvent(ctx, &events.Event{
			Type:        events.TypeApprovalRequested,
			ExecutionID: ex.ID,
			StepKey:     step.Key,
			Status:      string(model.StatusWaitingApproval),
			Message:     "等待人工审批：" + step.Name,
			CreatedAt:   now,
		})
	})
}

// markSkipped 把条件不成立的步骤标记为跳过。
func (e *Engine) markSkipped(ctx context.Context, ex *model.Execution, st *model.StepExecution) error {
	if st == nil || st.Status.Terminal() {
		return nil
	}
	now := clock.Now()
	st.Status = model.StatusSkipped
	st.FinishedAt = now
	return e.store.Update(ctx, ex.ID, func(tx Tx) error {
		if err := tx.SaveStep(ctx, st); err != nil {
			return err
		}
		return tx.AppendEvent(ctx, &events.Event{
			Type:        events.TypeStepSkipped,
			ExecutionID: ex.ID,
			StepKey:     st.StepKey,
			Status:      string(model.StatusSkipped),
			Message:     "依赖未成功或执行条件不成立",
			CreatedAt:   now,
		})
	})
}

func (e *Engine) finishStep(ctx context.Context, ex *model.Execution, st *model.StepExecution, status model.Status, message, evType string) error {
	return e.finishStepWithOutput(ctx, ex, st, status, message, evType, nil, nil, nil)
}

func (e *Engine) finishStepWithOutput(ctx context.Context, ex *model.Execution, st *model.StepExecution, status model.Status, message, evType string, output map[string]any, artifacts []model.Artifact, secrets []string) error {
	now := clock.Now()
	st.Status = status
	st.Error = message
	st.FinishedAt = now
	if output != nil {
		st.Output = SanitizeOutput(output, secrets)
	}

	return e.store.Update(ctx, ex.ID, func(tx Tx) error {
		if err := tx.SaveStep(ctx, st); err != nil {
			return err
		}
		for i := range artifacts {
			a := artifacts[i]
			a.Name = Redact(a.Name, secrets)
			a.Kind = Redact(a.Kind, secrets)
			a.Ref = Redact(a.Ref, secrets)
			a.Digest = Redact(a.Digest, secrets)
			if a.ID == "" {
				a.ID = uuid.NewString()
			}
			a.CreatedAt = now
			if err := tx.AddArtifact(ctx, &a); err != nil {
				return err
			}
			if err := tx.AppendEvent(ctx, &events.Event{
				Type:        events.TypeArtifactCreated,
				ExecutionID: ex.ID,
				StepKey:     st.StepKey,
				Status:      status.String(),
				Message:     a.Name,
				Data:        map[string]any{"name": a.Name, "kind": a.Kind, "ref": a.Ref, "digest": a.Digest, "size": a.Size},
				CreatedAt:   now,
			}); err != nil {
				return err
			}
		}
		return tx.AppendEvent(ctx, &events.Event{
			Type:        evType,
			ExecutionID: ex.ID,
			StepKey:     st.StepKey,
			Status:      string(status),
			Message:     message,
			CreatedAt:   now,
		})
	})
}

func (e *Engine) finishStepCanceled(ctx context.Context, ex *model.Execution, st *model.StepExecution, message string) {
	if st == nil || st.Status.Terminal() {
		return
	}
	if err := e.finishStep(ctx, ex, st, model.StatusCanceled, message, events.TypeStepCanceled); err != nil {
		e.log.Error("标记步骤取消失败", "execution", ex.ID, "step", st.StepKey, "error", err)
	}
}

// setWaiting 把执行挂到等待审批状态并结束本次调度。
// 审批通过后 Service 会重新入队一个任务，从当前步骤继续。
func (e *Engine) setWaiting(ctx context.Context, ex *model.Execution, stages []*model.StageExecution, steps map[string]*model.StepExecution) error {
	now := clock.Now()
	ex.Status = model.StatusWaitingApproval
	return e.store.Update(ctx, ex.ID, func(tx Tx) error {
		if err := tx.SaveExecution(ctx, ex); err != nil {
			return err
		}
		if err := saveStages(ctx, tx, ex, stages, steps); err != nil {
			return err
		}
		return tx.AppendEvent(ctx, &events.Event{
			Type:        events.TypeExecutionWaitingApproval,
			ExecutionID: ex.ID,
			Status:      string(model.StatusWaitingApproval),
			Message:     "等待人工审批",
			CreatedAt:   now,
		})
	})
}

// finish 收敛执行终态。
func (e *Engine) finish(ctx context.Context, ex *model.Execution, steps map[string]*model.StepExecution, stages []*model.StageExecution, status model.Status, message string) error {
	now := clock.Now()
	ex.Status = status
	ex.Error = message
	ex.FinishedAt = now

	return e.store.Update(ctx, ex.ID, func(tx Tx) error {
		if err := tx.SaveExecution(ctx, ex); err != nil {
			return err
		}
		for _, st := range steps {
			if st.Status.Terminal() {
				continue
			}
			st.Status = model.StatusCanceled
			if st.FinishedAt == "" {
				st.FinishedAt = now
			}
			if st.Error == "" {
				st.Error = message
			}
			if err := tx.SaveStep(ctx, st); err != nil {
				return err
			}
			if err := tx.AppendEvent(ctx, &events.Event{
				Type:        events.TypeStepCanceled,
				ExecutionID: ex.ID,
				StepKey:     st.StepKey,
				Status:      string(model.StatusCanceled),
				Message:     "执行结束时该步骤尚未开始",
				CreatedAt:   now,
			}); err != nil {
				return err
			}
		}
		if err := saveStages(ctx, tx, ex, stages, steps); err != nil {
			return err
		}
		return tx.AppendEvent(ctx, &events.Event{
			Type:        statusEvent(status),
			ExecutionID: ex.ID,
			Status:      string(status),
			Message:     message,
			CreatedAt:   now,
		})
	})
}

func statusEvent(status model.Status) string {
	switch status {
	case model.StatusSuccess:
		return events.TypeExecutionSucceeded
	case model.StatusCanceled:
		return events.TypeExecutionCanceled
	case model.StatusTimeout:
		return events.TypeExecutionTimeout
	default:
		return events.TypeExecutionFailed
	}
}

// syncStages 把阶段状态聚合后写回。
func (e *Engine) syncStages(ctx context.Context, ex *model.Execution, stages []*model.StageExecution, steps map[string]*model.StepExecution) error {
	return e.store.Update(ctx, ex.ID, func(tx Tx) error {
		return saveStages(ctx, tx, ex, stages, steps)
	})
}

func saveStages(ctx context.Context, tx Tx, ex *model.Execution, stages []*model.StageExecution, steps map[string]*model.StepExecution) error {
	byKey := make(map[string]*model.StageExecution, len(stages))
	for _, stage := range stages {
		byKey[stage.StageKey] = stage
	}
	for _, def := range ex.Snapshot.Stages {
		stage, ok := byKey[def.Key]
		if !ok {
			continue
		}
		children := make([]*model.StepExecution, 0, len(def.Steps))
		for _, step := range def.Steps {
			if st, ok := steps[step.Key]; ok {
				children = append(children, st)
			}
		}
		next := AggregateStage(children)
		if next == stage.Status {
			continue
		}
		now := clock.Now()
		previous := stage.Status
		stage.Status = next
		if stage.StartedAt == "" && next != model.StatusPending {
			// 阶段开始时间取最早开始的子步骤：阶段本身不是一个可执行实体，
			// 只有步骤有真实开始时间，用「现在」会把时间线压成同一毫秒。
			stage.StartedAt = earliest(children, func(st *model.StepExecution) string { return st.StartedAt }, now)
		}
		if next.Terminal() {
			stage.FinishedAt = latest(children, func(st *model.StepExecution) string { return st.FinishedAt }, now)
		}
		if err := tx.SaveStage(ctx, stage); err != nil {
			return err
		}
		evType := ""
		switch {
		case previous == model.StatusPending && next == model.StatusRunning:
			evType = events.TypeStageStarted
		case next.Terminal():
			evType = events.TypeStageFinished
		}
		if evType != "" {
			if err := tx.AppendEvent(ctx, &events.Event{
				Type:        evType,
				ExecutionID: ex.ID,
				Status:      string(next),
				Message:     def.Name,
				Data:        map[string]any{"stageKey": def.Key},
				CreatedAt:   now,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) emit(ctx context.Context, ev events.Event) {
	if e.emitter == nil {
		return
	}
	e.emitter.Publish(ctx, ev)
}

func earliest(steps []*model.StepExecution, field func(*model.StepExecution) string, fallback string) string {
	best := ""
	for _, st := range steps {
		value := field(st)
		if value == "" {
			continue
		}
		if best == "" || value < best {
			best = value
		}
	}
	if best == "" {
		return fallback
	}
	return best
}

func latest(steps []*model.StepExecution, field func(*model.StepExecution) string, fallback string) string {
	best := ""
	for _, st := range steps {
		value := field(st)
		if value == "" {
			continue
		}
		if value > best {
			best = value
		}
	}
	if best == "" {
		return fallback
	}
	return best
}

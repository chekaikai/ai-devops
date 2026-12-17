package releases

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/pipeline/engine"
	"github.com/pcxx/ops-platform/internal/pipeline/events"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

// One private registry per approved release. User-authored DAGs cannot invoke
// a privileged release step or substitute a different release ID.
type standardStep struct {
	run func(context.Context, string) error
}

func (standardStep) Name() string    { return "standard-release" }
func (standardStep) Version() string { return "v1" }
func (p standardStep) Execute(ctx context.Context, in map[string]any) (map[string]any, error) {
	key, _ := in["stepKey"].(string)
	return nil, p.run(ctx, key)
}

func standardDefinition(rows []StepRow) (model.Definition, error) {
	stage := model.Stage{Key: "delivery", Name: "快速发布"}
	for i, row := range rows {
		if row.Seq != i+1 {
			return model.Definition{}, fmt.Errorf("发布步骤序号异常")
		}
		step := model.Step{Key: fmt.Sprintf("step-%d", row.Seq), Name: row.Name, Plugin: "standard-release"}
		if i > 0 {
			step.Needs = []string{stage.Steps[i-1].Key}
		}
		stage.Steps = append(stage.Steps, step)
	}
	if len(rows) != len(Pipeline) {
		return model.Definition{}, errors.New("发布步骤不完整")
	}
	return model.Definition{Version: 1, MaxParallel: 1, Stages: []model.Stage{stage}}, nil
}

func (r *Runner) runStandard(ctx context.Context, row Row, rows []StepRow, env func() stepEnv) error {
	def, err := standardDefinition(rows)
	if err != nil {
		return err
	}
	state := &releaseStore{runner: r, ex: &model.Execution{ID: row.ID, Status: model.StatusQueued, Snapshot: def}, steps: map[string]*model.StepExecution{}}
	byKey := map[string]StepRow{}
	for i, step := range def.Stages[0].Steps {
		byKey[step.Key] = rows[i]
		state.steps[step.Key] = &model.StepExecution{ID: rows[i].ID, ExecutionID: row.ID, StageKey: "delivery", StepKey: step.Key, Name: step.Name, Plugin: step.Plugin, Status: model.StatusPending}
	}
	var unlock func()
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	registry := plugins.NewRegistry()
	err = registry.Register(standardStep{run: func(stepCtx context.Context, key string) error {
		step, ok := byKey[key]
		if !ok {
			return errors.New("未知发布步骤")
		}
		current := env()
		if step.Seq == 3 && !row.DryRun {
			provider, ok := current.deployer.(interface {
				LockKeys(context.Context, deploy.Request) ([]string, error)
			})
			if !ok {
				return errors.New("部署器未提供发布锁")
			}
			keys, err := provider.LockKeys(stepCtx, current.deployReq)
			if err != nil {
				return err
			}
			unlock, err = deploy.LockTargets(stepCtx, r.repo.db.DB, keys...)
			if err != nil {
				return err
			}
		}
		return r.runStep(stepCtx, context.WithoutCancel(ctx), row, step, current)
	}})
	if err != nil {
		return err
	}
	manager := plugins.NewManager(registry, 24*time.Hour, r.log)
	if err := engine.New(state, manager, nil, r.log).Execute(ctx, row.ID); err != nil {
		return err
	}
	if state.ex.Status != model.StatusSuccess {
		return fmt.Errorf("快速发布 %s：%s", state.ex.Status, state.ex.Error)
	}
	return nil
}

// The release tables remain authoritative for retries, SSE and recovery.
// Approval has already completed before the queue dispatches this DAG.
type releaseStore struct {
	runner *Runner
	ex     *model.Execution
	steps  map[string]*model.StepExecution
}

func (s *releaseStore) LoadExecution(ctx context.Context, id string) (*model.Execution, error) {
	if s.runner.alreadyCancelled(ctx, id) {
		s.ex.CancelRequested = true
	}
	return s.ex, nil
}
func (s *releaseStore) LoadSteps(context.Context, string) (map[string]*model.StepExecution, error) {
	return s.steps, nil
}
func (s *releaseStore) LoadStages(context.Context, string) ([]*model.StageExecution, error) {
	return []*model.StageExecution{{StageKey: "delivery", Status: model.StatusPending}}, nil
}
func (s *releaseStore) LoadVariables(context.Context, string) (map[string]string, map[string]bool, error) {
	return nil, nil, nil
}
func (s *releaseStore) LoadApproval(context.Context, string, string) (*model.Approval, error) {
	return nil, errors.New("快速发布在入队前审批")
}
func (s *releaseStore) Update(ctx context.Context, id string, fn func(engine.Tx) error) error {
	return s.runner.repo.db.Tx(ctx, func(tx *sql.Tx) error { return fn(releaseTx{tx}) })
}

type releaseTx struct{ tx *sql.Tx }

// The runner owns the release header and publishes its existing event format.
// There is only one stage, whose status is derived from release_steps.
func (releaseTx) SaveExecution(context.Context, *model.Execution) error  { return nil }
func (releaseTx) SaveStage(context.Context, *model.StageExecution) error { return nil }
func (releaseTx) AppendEvent(context.Context, *events.Event) error       { return nil }
func (releaseTx) RequestApproval(context.Context, *model.Approval) error {
	return errors.New("快速发布在入队前审批")
}
func (releaseTx) AddArtifact(context.Context, *model.Artifact) error {
	return errors.New("快速发布制品由构建器登记")
}
func (t releaseTx) SaveStep(ctx context.Context, st *model.StepExecution) error {
	// Handle engine-level skips, lock conflicts, timeouts and plugin panics.
	// runStep writes detailed logs for steps that actually ran.
	if !st.Status.Terminal() {
		return nil
	}
	status := StepFailed
	if st.Status == model.StatusSuccess {
		status = StepSuccess
	}
	if st.Status == model.StatusSkipped || st.Status == model.StatusCanceled {
		status = StepSkipped
	}
	_, err := t.tx.ExecContext(ctx, "UPDATE release_steps SET status=?, detail=?, finished_at=? WHERE id=? AND status IN ('pending','running')", status, st.Error, st.FinishedAt, st.ID)
	return err
}

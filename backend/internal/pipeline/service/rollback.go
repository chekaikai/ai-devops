package service

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

// Only persisted, resolved deployment output is accepted. Never replay builds,
// notifications or mutable variables to reconstruct a previous image.
func rollbackDefinition(old *model.Execution, step *model.StepExecution) (model.Definition, error) {
	var def model.Definition
	if !old.Status.Terminal() || step == nil || step.Status != model.StatusSuccess || (step.Plugin != "deploy-rolling" && step.Plugin != "deploy-canary") {
		return def, apperr.StateInvalid("只能回滚已结束流水线中的成功滚动或金丝雀部署")
	}
	out := step.Output
	input := map[string]any{}
	for _, key := range []string{"clusterId", "namespace", "deployment", "container", "healthUrl", "previousImage", "image", "uid", "generation"} {
		value, _ := out[key].(string)
		if (value == "" && key != "container" && key != "healthUrl") || strings.Contains(value, "***") || strings.Contains(value, "${{") {
			return def, apperr.StateInvalid("历史记录缺少可靠回滚快照：" + key)
		}
		input[key] = value
	}
	n, ok := out["previousReplicas"].(float64)
	if !ok || n < 0 || float64(int(n)) != n {
		return def, apperr.StateInvalid("缺少历史副本数")
	}
	input["expectedUID"] = input["uid"]
	input["expectedGeneration"] = input["generation"]
	input["expectedImage"] = input["image"]
	input["image"] = input["previousImage"]
	input["restoreReplicas"] = strconv.Itoa(int(n))
	for _, k := range []string{"uid", "generation", "previousImage"} {
		delete(input, k)
	}
	input["rollbackOf"] = old.ID
	// Keep approval gates even when the original approval was a separate DAG node.
	gate := false
	for _, s := range old.Snapshot.StepByKey() {
		gate = gate || s.Approval
	}
	def = model.Definition{Version: old.Version, Stages: []model.Stage{{Key: "rollback", Name: "部署回滚", Steps: []model.Step{{Key: "restore", Name: "回滚 " + step.Name, Plugin: "deploy-rolling", Input: input, Approval: gate, TimeoutSec: 360}}}}}
	return def, nil
}

func (s *Service) Rollback(ctx context.Context, id, key string, actor identity.User) (*model.Execution, error) {
	old, err := s.repo.LoadExecution(ctx, id)
	if err != nil {
		return nil, err
	}
	p, err := s.repo.GetPipeline(ctx, old.PipelineID)
	if err != nil {
		return nil, err
	}
	if !p.Enabled {
		return nil, apperr.StateInvalid("流水线已停用")
	}
	steps, err := s.repo.LoadSteps(ctx, id)
	if err != nil {
		return nil, err
	}
	def, err := rollbackDefinition(old, steps[key])
	if err != nil {
		return nil, err
	}
	if _, err = s.checkDefinition(def); err != nil {
		return nil, err
	}
	ex := &model.Execution{ID: uuid.NewString(), PipelineID: p.ID, PipelineName: p.Name, VersionID: old.VersionID, Version: old.Version, Trigger: "rollback", Actor: actorName(actor), RequesterID: actor.ID, Status: model.StatusQueued, Snapshot: def, CreatedAt: clock.Now()}
	if err = s.repo.CreateExecution(ctx, ex, func(ctx context.Context, tx *sql.Tx) error {
		_, e := s.jobs.EnqueueTx(ctx, tx, jobs.KindPipeline, ex.ID)
		return e
	}); err != nil {
		return nil, err
	}
	s.record(ctx, actor, "pipeline.rollback", ex.ID, fmt.Sprintf("回滚执行 %s 的步骤 %s", id, key))
	return ex, nil
}

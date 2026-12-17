package engine

import (
	"testing"

	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

func stepState(key string, status model.Status) *model.StepExecution {
	return &model.StepExecution{StepKey: key, Status: status}
}

func TestBuildPlanLinear(t *testing.T) {
	def := defOf(stageOf("s", stepOf("a"), stepOf("b", "a")))
	steps := map[string]*model.StepExecution{
		"a": stepState("a", model.StatusPending),
		"b": stepState("b", model.StatusPending),
	}

	plan, err := BuildPlan(def, steps, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Ready) != 1 || plan.Ready[0] != "a" {
		t.Fatalf("首轮只应调度 a，实际 %v", plan.Ready)
	}
	if plan.Pending != 2 {
		t.Fatalf("Pending = %d, want 2", plan.Pending)
	}

	steps["a"].Status = model.StatusSuccess
	plan, err = BuildPlan(def, steps, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Ready) != 1 || plan.Ready[0] != "b" {
		t.Fatalf("a 成功后应调度 b，实际 %v", plan.Ready)
	}
}

func TestBuildPlanSkipsDownstreamOfFailure(t *testing.T) {
	def := defOf(stageOf("s",
		stepOf("a"),
		stepOf("b", "a"),
		model.Step{Key: "c", Name: "c", Plugin: "echo", Needs: []string{"a"}, Condition: "always()"},
	))
	steps := map[string]*model.StepExecution{
		"a": stepState("a", model.StatusFailed),
		"b": stepState("b", model.StatusPending),
		"c": stepState("c", model.StatusPending),
	}

	plan, err := BuildPlan(def, steps, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Skip) != 1 || plan.Skip[0] != "b" {
		t.Fatalf("b 应被跳过，实际 skip=%v ready=%v", plan.Skip, plan.Ready)
	}
	if len(plan.Ready) != 1 || plan.Ready[0] != "c" {
		t.Fatalf("always() 的 c 应继续，实际 %v", plan.Ready)
	}
}

func TestBuildPlanContinueOnErrorCountsAsSuccess(t *testing.T) {
	def := defOf(stageOf("s", stepOf("a"), stepOf("b", "a")))
	steps := map[string]*model.StepExecution{
		"a": {StepKey: "a", Status: model.StatusFailed, ContinueOnError: true},
		"b": stepState("b", model.StatusPending),
	}
	plan, err := BuildPlan(def, steps, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Ready) != 1 || plan.Ready[0] != "b" {
		t.Fatalf("continue_on_error 的上游应允许下游继续，实际 %v", plan.Ready)
	}
}

func TestBuildPlanWaitsForApproval(t *testing.T) {
	def := defOf(stageOf("s", model.Step{Key: "gate", Name: "审批", Approval: true, Plugin: "echo"}))
	steps := map[string]*model.StepExecution{"gate": stepState("gate", model.StatusWaitingApproval)}
	plan, err := BuildPlan(def, steps, nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Waiting != 1 {
		t.Fatalf("Waiting = %d, want 1", plan.Waiting)
	}
	if len(plan.Ready) != 1 {
		t.Fatalf("等待审批的步骤应交给执行器判断，实际 ready=%v", plan.Ready)
	}
}

func TestBuildPlanConditionVars(t *testing.T) {
	def := defOf(stageOf("s",
		model.Step{Key: "prod", Name: "prod", Plugin: "echo", Condition: "vars.env == 'prod'"},
		model.Step{Key: "dev", Name: "dev", Plugin: "echo", Condition: "vars.env == 'dev'"},
	))
	steps := map[string]*model.StepExecution{
		"prod": stepState("prod", model.StatusPending),
		"dev":  stepState("dev", model.StatusPending),
	}
	plan, err := BuildPlan(def, steps, map[string]string{"env": "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Ready) != 1 || plan.Ready[0] != "dev" {
		t.Fatalf("只应调度 dev，实际 %v", plan.Ready)
	}
	if len(plan.Skip) != 1 || plan.Skip[0] != "prod" {
		t.Fatalf("prod 应跳过，实际 %v", plan.Skip)
	}
}

func TestAggregateStage(t *testing.T) {
	cases := []struct {
		name   string
		status []model.Status
		want   model.Status
	}{
		{"全部等待", []model.Status{model.StatusPending, model.StatusPending}, model.StatusPending},
		{"有运行", []model.Status{model.StatusSuccess, model.StatusRunning}, model.StatusRunning},
		{"有等待审批", []model.Status{model.StatusSuccess, model.StatusWaitingApproval}, model.StatusWaitingApproval},
		{"有失败", []model.Status{model.StatusSuccess, model.StatusFailed}, model.StatusFailed},
		{"取消优先于成功", []model.Status{model.StatusSuccess, model.StatusCanceled}, model.StatusCanceled},
		{"全跳过", []model.Status{model.StatusSkipped, model.StatusSkipped}, model.StatusSkipped},
		{"全部成功", []model.Status{model.StatusSuccess, model.StatusSkipped}, model.StatusSuccess},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			steps := make([]*model.StepExecution, 0, len(c.status))
			for i, s := range c.status {
				steps = append(steps, &model.StepExecution{StepKey: string(rune('a' + i)), Status: s})
			}
			if got := AggregateStage(steps); got != c.want {
				t.Fatalf("AggregateStage = %s, want %s", got, c.want)
			}
		})
	}
}

func TestFinalStatusIgnoresContinueOnError(t *testing.T) {
	def := defOf(stageOf("s", stepOf("a"), stepOf("b")))
	steps := map[string]*model.StepExecution{
		"a": {StepKey: "a", Status: model.StatusFailed, ContinueOnError: true},
		"b": {StepKey: "b", Status: model.StatusSuccess},
	}
	status, msg := FinalStatus(def, steps, false, false)
	if status != model.StatusSuccess || msg != "" {
		t.Fatalf("continue_on_error 不应让执行失败: %s %q", status, msg)
	}

	steps["b"].Status = model.StatusTimeout
	status, _ = FinalStatus(def, steps, false, false)
	if status != model.StatusTimeout {
		t.Fatalf("超时应优先于成功: %s", status)
	}
}

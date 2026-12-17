package engine

import (
	"fmt"

	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

// Plan 是一次调度决策的结果。
//
// 调度器是纯函数：给定定义 + 当前步骤状态 + 变量，算出这一轮能跑什么、
// 该跳过什么、还在等什么。它不写库、不发事件，因此可以用表驱动测试
// 把 DAG 语义固定下来，不用起数据库。
type Plan struct {
	// Ready 是依赖已满足、条件成立、可以执行的步骤。
	Ready []string
	// Skip 是依赖已满足但条件不成立、应当标记为跳过的步骤。
	Skip []string
	// Pending 是尚未进入终态的步骤数（含 Ready 与等待审批的步骤）。
	Pending int
	// Waiting 是已经停在等待审批上的步骤数。
	Waiting int
}

// BuildPlan 计算本轮调度计划。
func BuildPlan(def model.Definition, steps map[string]*model.StepExecution, vars map[string]string) (Plan, error) {
	var plan Plan
	index := def.StepByKey()

	for _, key := range TopoOrder(def) {
		st, ok := steps[key]
		if !ok {
			return plan, fmt.Errorf("执行记录缺少步骤 %q", key)
		}
		if st.Status.Terminal() {
			continue
		}
		plan.Pending++

		if st.Status == model.StatusRunning {
			// 在途步骤不参与本轮调度，等它自己结束。
			continue
		}
		if st.Status == model.StatusWaitingApproval {
			// 审批节点：依赖若已满足，交给执行器判断「通过没通过」。
			deps, ready := dependencyStatuses(index[key], steps)
			if !ready {
				continue
			}
			ok, err := EvalCondition(index[key].Condition, ConditionContext{Vars: vars, Deps: deps})
			if err != nil {
				return plan, err
			}
			if !ok {
				plan.Skip = append(plan.Skip, key)
				continue
			}
			plan.Waiting++
			plan.Ready = append(plan.Ready, key)
			continue
		}

		deps, ready := dependencyStatuses(index[key], steps)
		if !ready {
			continue
		}
		ok, err := EvalCondition(index[key].Condition, ConditionContext{Vars: vars, Deps: deps})
		if err != nil {
			return plan, err
		}
		if !ok {
			plan.Skip = append(plan.Skip, key)
			continue
		}
		plan.Ready = append(plan.Ready, key)
	}
	return plan, nil
}

// dependencyStatuses 返回依赖的「有效状态」。
//
// 有效状态与展示状态是两件事：continue_on_error 的步骤在界面上仍然标红，
// 但对下游来说它算成功——这正是「允许失败但继续」的语义。
// 依赖尚未进入终态时 ready=false，步骤继续排队。
func dependencyStatuses(step model.Step, steps map[string]*model.StepExecution) ([]model.Status, bool) {
	deps := make([]model.Status, 0, len(step.Needs))
	for _, dep := range step.Needs {
		st, ok := steps[dep]
		if !ok {
			return nil, false
		}
		if !st.Status.Terminal() {
			return nil, false
		}
		deps = append(deps, EffectiveStatus(st))
	}
	return deps, true
}

// EffectiveStatus 是依赖视角下的步骤状态。
func EffectiveStatus(st *model.StepExecution) model.Status {
	if st.ContinueOnError && (st.Status == model.StatusFailed || st.Status == model.StatusTimeout) {
		return model.StatusSuccess
	}
	return st.Status
}

// AggregateStage 把步骤状态聚合成阶段状态。
func AggregateStage(steps []*model.StepExecution) model.Status {
	if len(steps) == 0 {
		return model.StatusPending
	}
	var (
		allTerminal = true
		anyRunning  bool
		anyWaiting  bool
		anyFailed   bool
		anyTimeout  bool
		anyCanceled bool
		anySuccess  bool
	)
	for _, st := range steps {
		switch st.Status {
		case model.StatusRunning:
			anyRunning = true
			allTerminal = false
		case model.StatusWaitingApproval:
			anyWaiting = true
			allTerminal = false
		case model.StatusPending, model.StatusQueued:
			allTerminal = false
		case model.StatusFailed:
			anyFailed = true
		case model.StatusTimeout:
			anyTimeout = true
		case model.StatusCanceled:
			anyCanceled = true
		case model.StatusSuccess:
			anySuccess = true
		case model.StatusSkipped:
			// 跳过不影响阶段成败，但全跳过时阶段也是「跳过」。
		}
	}

	switch {
	case anyRunning:
		return model.StatusRunning
	case anyWaiting:
		return model.StatusWaitingApproval
	case !allTerminal:
		return model.StatusPending
	case anyFailed:
		return model.StatusFailed
	case anyTimeout:
		return model.StatusTimeout
	case anyCanceled:
		return model.StatusCanceled
	case anySuccess:
		return model.StatusSuccess
	default:
		return model.StatusSkipped
	}
}

// FinalStatus 根据步骤结果推导整次执行的终态。
//
// continue_on_error 的失败不改变整次执行的成败，但会被单独记录在步骤上：
// 「构建成功、通知失败」不应该让整条流水线变红。
func FinalStatus(snapshot model.Definition, steps map[string]*model.StepExecution, canceled bool, timedOut bool) (model.Status, string) {
	if canceled {
		return model.StatusCanceled, "执行已取消"
	}
	index := snapshot.StepByKey()
	firstError := ""
	hasTimeout := timedOut
	hasFailure := false
	for _, key := range TopoOrder(snapshot) {
		st, ok := steps[key]
		if !ok {
			continue
		}
		if st.ContinueOnError {
			continue
		}
		switch st.Status {
		case model.StatusFailed:
			hasFailure = true
			if firstError == "" {
				firstError = fmt.Sprintf("步骤 %s 失败：%s", index[key].Name, st.Error)
			}
		case model.StatusTimeout:
			hasTimeout = true
			if firstError == "" {
				firstError = fmt.Sprintf("步骤 %s 超时", index[key].Name)
			}
		}
	}
	if hasTimeout {
		if firstError == "" {
			firstError = "执行超时"
		}
		return model.StatusTimeout, firstError
	}
	if hasFailure {
		return model.StatusFailed, firstError
	}
	return model.StatusSuccess, ""
}

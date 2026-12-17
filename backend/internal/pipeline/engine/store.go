package engine

import (
	"context"

	"github.com/pcxx/ops-platform/internal/pipeline/events"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

// Store 是引擎需要的持久化能力。
//
// 定义在引擎这一侧（而不是让引擎 import service）有两个目的：
//  1. 依赖方向保持 service → engine，避免循环依赖；
//  2. 单测可以用内存实现替换 MySQL，DAG 语义不依赖数据库。
type Store interface {
	LoadExecution(ctx context.Context, id string) (*model.Execution, error)
	LoadStages(ctx context.Context, executionID string) ([]*model.StageExecution, error)
	LoadSteps(ctx context.Context, executionID string) (map[string]*model.StepExecution, error)
	LoadApproval(ctx context.Context, executionID, stepKey string) (*model.Approval, error)
	// LoadVariables 返回合并后的变量与「哪些是密钥」的标记。
	// 密钥值只在内存里存在，不写执行快照，也不进事件。
	LoadVariables(ctx context.Context, pipelineID string) (map[string]string, map[string]bool, error)
	// Update 在一个事务里执行 fn。实现必须保证：
	//   - 整个 fn 与事件写入同事务提交；
	//   - ctx 携带的任务执行权校验在事务内生效（phase 1 的租约机制）。
	Update(ctx context.Context, executionID string, fn func(tx Tx) error) error
}

// Tx 是事务内可用的写操作。
type Tx interface {
	SaveExecution(ctx context.Context, ex *model.Execution) error
	SaveStage(ctx context.Context, st *model.StageExecution) error
	SaveStep(ctx context.Context, st *model.StepExecution) error
	AddArtifact(ctx context.Context, a *model.Artifact) error
	RequestApproval(ctx context.Context, a *model.Approval) error
	AppendEvent(ctx context.Context, ev *events.Event) error
}

// Emitter 用于实时日志等「不必与状态同事务」的事件。
// *events.Publisher 实现了它；单测里可以用内存记录器。
type Emitter interface {
	Publish(ctx context.Context, ev events.Event)
}

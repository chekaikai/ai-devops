// Package model 定义流水线的领域模型。
//
// 这里刻意不依赖数据库、HTTP 和任何执行引擎：
//   - Pipeline / Definition 描述「流水线长什么样」，是执行时快照的唯一来源；
//   - Execution / StepExecution 描述「这一次跑到哪儿了」；
//   - 状态机与 DAG 规则放在 engine 包，SQL 放在 service 包。
//
// 这样做的直接收益是：DAG 调度与状态聚合可以用纯内存单测覆盖，
// 不需要起 MySQL，也不会因为一次数据库抖动把业务规则带偏。
package model

import "fmt"

// 流水线执行的规模上限。上限存在的意义不是「防止用户建大流水线」，
// 而是防止一次请求把几百 MB 的 JSON 写进数据库、再让每个 Worker 解析一遍。
const (
	MaxStages     = 50
	MaxSteps      = 500
	MaxInputBytes = 64 * 1024
	MaxNameLen    = 191
)

// DefaultParallel 是单次执行默认的并行步骤数。
// 4 的取值与平台现有任务队列并发（2 个任务 × 每任务几个步骤）匹配；
// 再高只会把目标集群或 Git 服务器打成瓶颈，不会让流水线更快。
const DefaultParallel = 4

// Status 是执行 / 阶段 / 步骤共用的状态。
//
// 用一个类型覆盖三层，是为了让前端的进度组件只认一套状态，
// 聚合规则也只需要写一次（见 engine.Aggregate）。
type Status string

const (
	StatusPending         Status = "pending"
	StatusQueued          Status = "queued"
	StatusRunning         Status = "running"
	StatusSuccess         Status = "success"
	StatusFailed          Status = "failed"
	StatusCanceled        Status = "canceled"
	StatusTimeout         Status = "timeout"
	StatusWaitingApproval Status = "waiting_approval"
	StatusSkipped         Status = "skipped"
)

// Terminal 表示状态不会再变化。
// waiting_approval 不是终态：审批通过后同一次执行会继续推进。
func (s Status) Terminal() bool {
	switch s {
	case StatusSuccess, StatusFailed, StatusCanceled, StatusTimeout, StatusSkipped:
		return true
	}
	return false
}

func (s Status) Valid() bool {
	switch s {
	case StatusPending, StatusQueued, StatusRunning, StatusSuccess,
		StatusFailed, StatusCanceled, StatusTimeout, StatusWaitingApproval, StatusSkipped:
		return true
	}
	return false
}

// String 让 Status 可以直接当字符串写入日志、事件与 SQL。
func (s Status) String() string { return string(s) }

// Label 给日志与错误信息用，避免到处写中英文混排的 switch。
func (s Status) Label() string {
	switch s {
	case StatusPending:
		return "等待中"
	case StatusQueued:
		return "已排队"
	case StatusRunning:
		return "执行中"
	case StatusSuccess:
		return "成功"
	case StatusFailed:
		return "失败"
	case StatusCanceled:
		return "已取消"
	case StatusTimeout:
		return "已超时"
	case StatusWaitingApproval:
		return "等待审批"
	case StatusSkipped:
		return "已跳过"
	}
	return string(s)
}

// Pipeline 是流水线定义的头信息。真正的步骤在 Definition 里，
// 按版本快照存放，修改定义不会影响已经在跑的执行。
// 流水线定义的来源：
//   - inline：定义直接保存在平台版本里（可视化或 YAML 编辑）；
//   - git：版本从代码仓库里的 .ops-pipeline.yaml 同步而来。
const (
	SourceInline = "inline"
	SourceGit    = "git"
)

type Pipeline struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	Enabled       bool   `json:"enabled"`
	LatestVersion int    `json:"latestVersion"`
	CreatedAt     string `json:"createdAt"`
	UpdatedAt     string `json:"updatedAt"`

	// 代码仓库绑定：SourceType=git 时有效。路径/分支决定每次同步读哪份 YAML；
	// WebhookToken 只用于推送触发鉴权，不在列表接口返回（json:"-"）。
	SourceType      string `json:"sourceType,omitempty"`
	SourceServiceID string `json:"sourceServiceId,omitempty"`
	SourceBranch    string `json:"sourceBranch,omitempty"`
	SourcePath      string `json:"sourcePath,omitempty"`
	SourceCommit    string `json:"sourceCommit,omitempty"`
	WebhookToken    string `json:"-"`
}

// Definition 是一个版本的完整配置。
// 执行创建时把它整体复制进 pipeline_executions.snapshot_json：
// 即使之后流水线改了三版，历史执行仍然能按当时的步骤回放。
type Definition struct {
	Version     int     `json:"version"`
	Stages      []Stage `json:"stages"`
	TimeoutSec  int     `json:"timeoutSec,omitempty"`
	MaxParallel int     `json:"maxParallel,omitempty"`
	// Variables 是 YAML 里声明的非密钥变量，随版本快照固定；
	// 运行时作为默认变量，优先级低于平台变量表与单次执行覆盖。
	Variables map[string]string `json:"variables,omitempty"`
}

// Stage 是阶段。阶段本身不承担调度语义（依赖写在 Step.Needs 上），
// 它的作用是分组展示与状态聚合——前端按阶段折叠，一眼能看出卡在哪一段。
type Stage struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Steps []Step `json:"steps"`
}

// Step 是一个可执行节点。
//
// Needs 是 DAG 的边：为空表示「没有前置依赖」，可与其它无依赖步骤并行。
// Condition 是执行条件，支持 always()/success()/failure()/canceled() 与
// vars.KEY 比较（见 engine.EvalCondition）。空串等价 success()，这是最符合
// 直觉的默认值：上游失败，下游默认不跑。
type Position struct {
	X int `json:"x"`
	Y int `json:"y"`
}

type Step struct {
	Position        *Position      `json:"position,omitempty"`
	Key             string         `json:"key"`
	Name            string         `json:"name"`
	Plugin          string         `json:"plugin,omitempty"`
	Input           map[string]any `json:"input,omitempty"`
	Needs           []string       `json:"needs,omitempty"`
	Condition       string         `json:"condition,omitempty"`
	Retries         int            `json:"retries,omitempty"`
	TimeoutSec      int            `json:"timeoutSec,omitempty"`
	ContinueOnError bool           `json:"continueOnError,omitempty"`
	// Approval 表示执行前需要人工审批。审批通过后同一步骤继续执行；
	// Plugin 为空时它是一个纯审批节点（常用于生产发布前的卡点）。
	Approval bool `json:"approval,omitempty"`
}

// StepByKey 建立步骤索引。DAG 校验、调度、快照回放都依赖它。
func (d Definition) StepByKey() map[string]Step {
	out := make(map[string]Step, len(d.Stages)*2)
	for _, st := range d.Stages {
		for _, step := range st.Steps {
			out[step.Key] = step
		}
	}
	return out
}

// StageOf 返回步骤所属阶段，供状态聚合与事件展示使用。
func (d Definition) StageOf(stepKey string) (Stage, bool) {
	for _, st := range d.Stages {
		for _, step := range st.Steps {
			if step.Key == stepKey {
				return st, true
			}
		}
	}
	return Stage{}, false
}

// Parallel 返回本次执行允许的并行步骤数。
func (d Definition) Parallel() int {
	if d.MaxParallel <= 0 {
		return DefaultParallel
	}
	if d.MaxParallel > 32 {
		return 32
	}
	return d.MaxParallel
}

// ValidateName 统一校验流水线名称，Service 与 Handler 共用。
func ValidateName(name string) error {
	if name == "" {
		return fmt.Errorf("流水线名称不能为空")
	}
	if len([]rune(name)) > MaxNameLen {
		return fmt.Errorf("流水线名称不能超过 %d 个字符", MaxNameLen)
	}
	return nil
}

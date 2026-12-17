package model

// Execution 是一次流水线执行。
//
// Snapshot 是创建执行时复制下来的配置版本，执行过程中的所有调度都只看它：
// 修改流水线定义只产生新版本，不会改变已经在跑或已经跑完的执行。
type Execution struct {
	RequesterID     string            `json:"-"`
	ID              string            `json:"id"`
	PipelineID      string            `json:"pipelineId"`
	PipelineName    string            `json:"pipelineName"`
	VersionID       string            `json:"versionId"`
	Version         int               `json:"version"`
	Status          Status            `json:"status"`
	Trigger         string            `json:"trigger"`
	Actor           string            `json:"actor"`
	Variables       map[string]string `json:"variables,omitempty"`
	Snapshot        Definition        `json:"snapshot"`
	CancelRequested bool              `json:"cancelRequested"`
	Error           string            `json:"error"`
	CreatedAt       string            `json:"createdAt"`
	StartedAt       string            `json:"startedAt"`
	FinishedAt      string            `json:"finishedAt"`
}

// StageExecution 是阶段的执行状态，由引擎按步骤状态聚合后写回。
// 单独存一份是为了列表页不必把几百条 step_executions 全查出来再算。
type StageExecution struct {
	ID          string `json:"id"`
	ExecutionID string `json:"executionId"`
	StageKey    string `json:"stageKey"`
	Name        string `json:"name"`
	Seq         int    `json:"seq"`
	Status      Status `json:"status"`
	StartedAt   string `json:"startedAt"`
	FinishedAt  string `json:"finishedAt"`
}

// StepExecution 是单个步骤的执行记录。
type StepExecution struct {
	ID              string         `json:"id"`
	ExecutionID     string         `json:"executionId"`
	StageKey        string         `json:"stageKey"`
	StepKey         string         `json:"stepKey"`
	Name            string         `json:"name"`
	Plugin          string         `json:"plugin"`
	Status          Status         `json:"status"`
	Attempts        int            `json:"attempts"`
	ContinueOnError bool           `json:"continueOnError"`
	StartedAt       string         `json:"startedAt"`
	FinishedAt      string         `json:"finishedAt"`
	Error           string         `json:"error"`
	Output          map[string]any `json:"output,omitempty"`
}

// 审批状态。与执行状态分开命名，避免「审批通过」被误当成「发布成功」。
const (
	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalRejected = "rejected"
)

// Approval 是一条人工审批记录。
// 同一执行里的同一步骤只允许一条（唯一键 uk_pipeline_approval），
// 否则「通过 / 拒绝」并发点两次会各写一条，前端不知道该信谁。
type Approval struct {
	ID          string `json:"id"`
	ExecutionID string `json:"executionId"`
	StepKey     string `json:"stepKey"`
	Status      string `json:"status"`
	RequestedAt string `json:"requestedAt"`
	DecidedAt   string `json:"decidedAt"`
	DecidedBy   string `json:"decidedBy"`
	Comment     string `json:"comment"`
}

// Artifact 是步骤产出的制品索引。
// 只存「指向哪里 + 摘要」，真正的文件在镜像仓库 / 制品库，
// 平台不复制大文件，回滚与审计靠 digest 校验。
type Artifact struct {
	ID          string `json:"id"`
	ExecutionID string `json:"executionId"`
	StepKey     string `json:"stepKey"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Ref         string `json:"ref"`
	Digest      string `json:"digest"`
	Size        int64  `json:"size"`
	CreatedAt   string `json:"createdAt"`
}

// Variable 是流水线变量。
// Secret=true 的变量加密落库、接口只返回掩码，执行时在内存里解密后注入。
type Variable struct {
	Key       string `json:"key"`
	Value     string `json:"value,omitempty"`
	Secret    bool   `json:"secret"`
	HasValue  bool   `json:"hasValue,omitempty"`
	UpdatedAt string `json:"updatedAt"`
}

// ExecutionDetail 是执行详情接口的返回体：一次查询给出整条链路。
type ExecutionDetail struct {
	Execution
	Stages    []StageExecution `json:"stages"`
	Steps     []StepExecution  `json:"steps"`
	Approvals []Approval       `json:"approvals"`
	Artifacts []Artifact       `json:"artifacts"`
}

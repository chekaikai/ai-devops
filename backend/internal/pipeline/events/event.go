// Package events 负责流水线执行事件的持久化、广播与回放。
//
// 事件既是前端进度条的数据源，也是审计与故障定位的线索，
// 因此不能只放在内存里：进程重启或多副本部署后，内存事件就断了。
//
// 取舍与发布模块一致：MySQL 持久化 + 进程内广播 + SSE 按事件 ID 回放。
// 第二阶段的量级（每天几十次执行）不值得引入 Redis / Kafka。
package events

import (
	"context"
	"database/sql"
	"encoding/json"
)

// 事件类型。字符串一旦发布就被前端依赖，不再改名。
const (
	TypeExecutionQueued          = "execution.queued"
	TypeExecutionStarted         = "execution.started"
	TypeExecutionWaitingApproval = "execution.waiting_approval"
	TypeExecutionSucceeded       = "execution.succeeded"
	TypeExecutionFailed          = "execution.failed"
	TypeExecutionCanceled        = "execution.canceled"
	TypeExecutionCancelRequested = "execution.cancel_requested"
	TypeExecutionTimeout         = "execution.timeout"
	TypeExecutionRecovered       = "execution.recovered"
	TypeStageStarted             = "stage.started"
	TypeStageFinished            = "stage.finished"
	TypeStepStarted              = "step.started"
	TypeStepSucceeded            = "step.succeeded"
	TypeStepFailed               = "step.failed"
	TypeStepSkipped              = "step.skipped"
	TypeStepRetrying             = "step.retrying"
	TypeStepTimedOut             = "step.timeout"
	TypeStepCanceled             = "step.canceled"
	TypeStepLog                  = "step.log"
	TypeApprovalRequested        = "approval.requested"
	TypeApprovalApproved         = "approval.approved"
	TypeApprovalRejected         = "approval.rejected"
	TypeArtifactCreated          = "artifact.created"
)

// Event 是一条执行事件。
type Event struct {
	// ID 对应 pipeline_events.seq：既是 SSE 的 id 行，也随 JSON 返回，
	// 让 /events 接口的调用方可以拿它做增量拉取。
	ID          int64          `json:"id"`
	Type        string         `json:"type"`
	ExecutionID string         `json:"executionId"`
	StepKey     string         `json:"stepKey,omitempty"`
	Status      string         `json:"status,omitempty"`
	Message     string         `json:"message,omitempty"`
	Data        map[string]any `json:"data,omitempty"`
	CreatedAt   string         `json:"createdAt"`
}

// Append allocates event IDs while holding the execution lock until commit.
func Append(ctx context.Context, tx *sql.Tx, ev *Event) (int64, error) {
	var executionID string
	if err := tx.QueryRowContext(ctx, "SELECT id FROM pipeline_executions WHERE id=? FOR UPDATE", ev.ExecutionID).Scan(&executionID); err != nil {
		return 0, err
	}
	payload := "{}"
	if len(ev.Data) > 0 {
		raw, err := json.Marshal(ev.Data)
		if err != nil {
			return 0, err
		}
		payload = string(raw)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO pipeline_events (execution_id, type, step_key, status, message, data_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ev.ExecutionID, ev.Type, ev.StepKey, ev.Status, ev.Message, payload, ev.CreatedAt)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	ev.ID = id
	return id, nil
}

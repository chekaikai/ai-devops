// Package audit 记录「谁在什么时候对什么做了什么」。
//
// 审计写成同步写库而不是异步队列：运维平台的操作量很低（每天几十到几百条），
// 用队列换来的性能没有意义，反而会出现「操作成功了但审计丢了」的窗口。
package audit

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

// Entry 是一条审计记录。
type Entry struct {
	ID         string `json:"id"`
	ActorID    string `json:"actorId"`
	ActorName  string `json:"actorName"`
	Action     string `json:"action"`
	TargetType string `json:"targetType"`
	TargetID   string `json:"targetId"`
	Detail     string `json:"detail"`
	IP         string `json:"ip"`
	CreatedAt  string `json:"createdAt"`
}

// Filter 是审计列表的查询条件。
type Filter struct {
	ActorID  string
	Action   string
	TargetID string
	Limit    int
	Offset   int
}

type Repository struct {
	db *store.DB
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

// Record 写一条审计。失败只返回错误，由调用方决定是否影响主流程——
// 主流程已经成功时不该因为审计写失败而回滚。
func (r *Repository) Record(ctx context.Context, e Entry) error {
	if e.ID == "" {
		e.ID = uuid.NewString()
	}
	if e.CreatedAt == "" {
		e.CreatedAt = clock.Now()
	}
	const q = `INSERT INTO audit_logs (id, actor_id, actor_name, action, target_type, target_id, detail, ip, created_at)
	           VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := r.db.ExecContext(ctx, q,
		e.ID, e.ActorID, e.ActorName, e.Action, e.TargetType, e.TargetID, e.Detail, e.IP, e.CreatedAt)
	if err != nil {
		return fmt.Errorf("写审计日志失败: %w", err)
	}
	return nil
}

// List 按条件倒序查询，返回当页数据与总数。
func (r *Repository) List(ctx context.Context, f Filter) ([]Entry, int, error) {
	where := []string{"1=1"}
	args := []any{}

	if f.ActorID != "" {
		where = append(where, "actor_id = ?")
		args = append(args, f.ActorID)
	}
	if f.Action != "" {
		where = append(where, "action = ?")
		args = append(args, f.Action)
	}
	if f.TargetID != "" {
		where = append(where, "target_id = ?")
		args = append(args, f.TargetID)
	}
	clause := strings.Join(where, " AND ")

	var total int
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_logs WHERE "+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计审计记录失败: %w", err)
	}

	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT id, actor_id, actor_name, action, target_type, target_id, detail, ip, created_at
	      FROM audit_logs WHERE ` + clause + ` ORDER BY created_at DESC LIMIT ? OFFSET ?`
	rows, err := r.db.QueryContext(ctx, q, append(args, limit, f.Offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("查询审计记录失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.ActorID, &e.ActorName, &e.Action, &e.TargetType, &e.TargetID, &e.Detail, &e.IP, &e.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("扫描审计记录失败: %w", err)
		}
		out = append(out, e)
	}
	return out, total, rows.Err()
}

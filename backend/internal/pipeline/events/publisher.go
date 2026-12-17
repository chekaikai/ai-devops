package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

// Publisher 负责事件落库、广播与 SSE 回放。
//
// 引擎的状态变更事件由仓储在业务事务里写入（见 service.Repository.Update），
// 提交后再调用 Notify 唤醒本地订阅者；日志这类高频、允许偶发丢失的事件
// 直接走 Publish（单条事务）立即推送。
type Publisher struct {
	db *store.DB

	mu   sync.RWMutex
	subs map[string]map[chan Event]struct{}
}

func NewPublisher(db *store.DB) *Publisher {
	return &Publisher{db: db, subs: make(map[string]map[chan Event]struct{})}
}

// Publish 落库后立即广播，用于日志行等不参与状态事务的事件。
func (p *Publisher) Publish(ctx context.Context, ev Event) {
	if ev.CreatedAt == "" {
		ev.CreatedAt = clock.Now()
	}
	if err := p.db.Tx(ctx, func(tx *sql.Tx) error { _, err := Append(ctx, tx, &ev); return err }); err != nil {
		slog.Error("保存流水线事件失败", "execution", ev.ExecutionID, "type", ev.Type, "error", err)
		return
	}
	p.Notify(ev)
}

// Notify 只广播不落库：调用方已经在事务里写过这条事件。
func (p *Publisher) Notify(ev Event) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	for ch := range p.subs[ev.ExecutionID] {
		select {
		case ch <- ev:
		default:
			// 订阅者读得慢就丢这一条：SSE 循环每秒会按 ID 补一次，
			// 丢广播不会丢事件。
		}
	}
}

// Since 返回 ID 大于 after 的事件，用于 Last-Event-ID 回放。
func (p *Publisher) Since(ctx context.Context, executionID string, after int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	return p.read(ctx, executionID, "seq > ?", []any{after}, limit)
}

// LastID captures a finite export cutoff while an execution is still writing events.
func (p *Publisher) LastID(ctx context.Context, executionID string) (int64, error) {
	var id int64
	err := p.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq),0) FROM pipeline_events WHERE execution_id=?", executionID).Scan(&id)
	return id, err
}

func (p *Publisher) LogPage(ctx context.Context, executionID, step string, after, through int64) ([]Event, error) {
	filter := "seq > ? AND seq <= ? AND type = 'step.log'"
	values := []any{after, through}
	if step != "" {
		filter += " AND step_key = ?"
		values = append(values, step)
	}
	return p.read(ctx, executionID, filter, values, 500)
}

func (p *Publisher) read(ctx context.Context, executionID, filter string, values []any, limit int) ([]Event, error) {
	const base = `SELECT seq, execution_id, type, step_key, status, message, data_json, created_at
		FROM pipeline_events WHERE execution_id = ? AND `
	args := append([]any{executionID}, values...)
	args = append(args, limit)
	rows, err := p.db.QueryContext(ctx, base+filter+" ORDER BY seq LIMIT ?", args...)

	if err != nil {
		return nil, fmt.Errorf("读取流水线事件失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]Event, 0, limit)
	for rows.Next() {
		var (
			ev      Event
			dataRaw string
		)
		if err := rows.Scan(&ev.ID, &ev.ExecutionID, &ev.Type, &ev.StepKey, &ev.Status, &ev.Message, &dataRaw, &ev.CreatedAt); err != nil {
			return nil, fmt.Errorf("扫描流水线事件失败: %w", err)
		}
		if dataRaw != "" && dataRaw != "{}" {
			_ = json.Unmarshal([]byte(dataRaw), &ev.Data)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// Subscribe 订阅某个执行的实时事件，返回取消函数。
func (p *Publisher) Subscribe(executionID string) (<-chan Event, func()) {
	ch := make(chan Event, 1)

	p.mu.Lock()
	if p.subs[executionID] == nil {
		p.subs[executionID] = make(map[chan Event]struct{})
	}
	p.subs[executionID][ch] = struct{}{}
	p.mu.Unlock()

	return ch, func() {
		p.mu.Lock()
		if set, ok := p.subs[executionID]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(p.subs, executionID)
			}
		}
		p.mu.Unlock()
		close(ch)
	}
}

// Stream 是完整的 SSE 循环：先订阅、再回放、最后实时推送。
//
// 订阅必须早于回放：否则「查完历史、还没订阅」这段窗口里的事件会丢。
// 每秒轮询一次数据库，既补上多副本之间的广播缺口，也让没有收到广播的
// 事件（例如另一个 Pod 写入的）能在一个心跳内到达前端。
func (p *Publisher) Stream(ctx context.Context, w http.ResponseWriter, executionID string, lastID int64) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("当前 ResponseWriter 不支持流式输出")
	}

	ch, unsubscribe := p.Subscribe(executionID)
	defer unsubscribe()

	page, err := p.Since(ctx, executionID, lastID, 500)
	if err != nil {
		return err
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, "retry: 3000\n\n")
	flusher.Flush()

	sent := lastID
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		for _, ev := range page {
			if err := writeEvent(w, ev); err != nil {
				return nil
			}
			sent = ev.ID
		}
		if len(page) > 0 {
			flusher.Flush()
		}
		if len(page) < 500 {
			select {
			case <-ctx.Done():
				return nil
			case <-ch:
			case <-poll.C:
			case <-heartbeat.C:
				if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
					return nil
				}
				flusher.Flush()
			}
		}
		page, err = p.Since(ctx, executionID, sent, 500)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("流水线 SSE 读库失败，关闭连接以便续传", "execution", executionID, "lastEventID", sent, "error", err)
			}
			return nil
		}
	}

}

func writeEvent(w http.ResponseWriter, ev Event) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	if ev.ID != 0 {
		if _, err := fmt.Fprintf(w, "id: %d\n", ev.ID); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", payload)
	return err
}

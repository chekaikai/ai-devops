package releases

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

// Event 是推送给前端的进度事件。
//
// Type 与字段名与 Node 版保持一致，前端的解析逻辑不用改：
//
//	release.updated  —— 发布单状态变化
//	release.step     —— 某一步状态变化
//	release.log      —— 某一步的输出行
//	release.finished —— 终态
type Event struct {
	// ID 对应 release_events.seq，作为 SSE 的 id 字段用于断线回放。
	ID        int64  `json:"-"`
	Type      string `json:"type"`
	ReleaseID string `json:"releaseId"`
	StepID    string `json:"stepId,omitempty"`
	StepSeq   int    `json:"seq,omitempty"`
	Status    string `json:"status,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Line      string `json:"line,omitempty"`
}

// EventStore 同时承担两件事：事件落库（供回放）与进程内广播（供实时）。
//
// 为什么两者都要：
//   - 只有广播：客户端断线重连会丢掉中间日志，刷新页面后只剩每步的最终汇总。
//   - 只有轮询：前端看不到构建实时输出，还把压力转嫁给了数据库。
type EventStore struct {
	db *store.DB

	mu   sync.RWMutex
	subs map[string]map[chan Event]struct{}
}

func NewEventStore(db *store.DB) *EventStore {
	return &EventStore{db: db, subs: make(map[string]map[chan Event]struct{})}
}

// Publish 先落库再广播。
// 事务提交后通知本地订阅者补读。
func (s *EventStore) Publish(ctx context.Context, releaseID string, ev Event) {
	ev.ReleaseID = releaseID
	payload, err := json.Marshal(ev)
	if err != nil {
		return
	}
	// Serialize ID allocation per release so a reader cannot advance past an uncommitted event.
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var one int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM releases WHERE id=? FOR UPDATE", releaseID).Scan(&one); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO release_events (release_id,payload,created_at) VALUES (?,?,?)", releaseID, string(payload), clock.Now())
		if err != nil {
			return err
		}
		ev.ID, err = res.LastInsertId()
		return err
	})
	if err != nil {
		slog.Error("保存发布事件失败", "release", releaseID, "error", err)
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for ch := range s.subs[releaseID] {
		select {
		case ch <- ev:
		default:
			// 订阅者读得太慢：丢弃这一条，回放接口能补齐。
		}
	}
}

// Since 返回 seq 大于 after 的事件，用于 Last-Event-ID 回放。
func (s *EventStore) Since(ctx context.Context, releaseID string, after int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	const q = `SELECT seq, payload FROM release_events WHERE release_id = ? AND seq > ? ORDER BY seq LIMIT ?`
	rows, err := s.db.QueryContext(ctx, q, releaseID, after, limit)
	if err != nil {
		return nil, fmt.Errorf("读取发布事件失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Event
	for rows.Next() {
		var (
			seq     int64
			payload string
		)
		if err := rows.Scan(&seq, &payload); err != nil {
			return nil, fmt.Errorf("扫描发布事件失败: %w", err)
		}
		var ev Event
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			ev = Event{Type: "release.log", ReleaseID: releaseID, Line: "历史事件内容无法解析"}
		}
		ev.ID = seq
		out = append(out, ev)
	}
	return out, rows.Err()
}

// Subscribe 订阅某个发布单的实时事件，返回取消函数。
func (s *EventStore) Subscribe(releaseID string) (<-chan Event, func()) {
	ch := make(chan Event, 1)

	s.mu.Lock()
	if s.subs[releaseID] == nil {
		s.subs[releaseID] = make(map[chan Event]struct{})
	}
	s.subs[releaseID][ch] = struct{}{}
	s.mu.Unlock()

	return ch, func() {
		s.mu.Lock()
		if set, ok := s.subs[releaseID]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(s.subs, releaseID)
			}
		}
		s.mu.Unlock()
		close(ch)
	}
}

// Stream 是完整的 SSE 循环：先回放历史，再进入实时推送，用 sent 去重。
func (s *EventStore) Stream(ctx context.Context, w http.ResponseWriter, releaseID string, lastID int64) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return fmt.Errorf("当前 ResponseWriter 不支持流式输出")
	}

	// 先订阅再回放：否则「查完历史、还没订阅」这段窗口里的事件会丢。
	ch, unsubscribe := s.Subscribe(releaseID)
	defer unsubscribe()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no") // Nginx 必须关缓冲，否则事件会攒着不发
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n\n")
	flusher.Flush()

	sent := lastID

	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		for {
			page, err := s.Since(ctx, releaseID, sent, 500)
			if err != nil {
				return err
			}
			for _, ev := range page {
				if err := writeEvent(w, ev); err != nil {
					return err
				}
				sent = ev.ID
			}
			if len(page) > 0 {
				flusher.Flush()
			}
			if len(page) < 500 {
				break
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ch:
		case <-poll.C:
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return err
			}
			flusher.Flush()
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

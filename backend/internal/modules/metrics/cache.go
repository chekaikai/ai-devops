package metrics

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/pcxx/ops-platform/internal/ports"
)

// Service 给任意指标来源加一层 TTL 缓存。
//
// 为什么缓存放在这里而不是各采集器内部：前端总览页每 10 秒轮询一次，
// 而 SSH 采集一轮要好几秒。没有缓存时，刷新页面几次就能把目标机的 sshd 打满。
//
// 并发控制用 singleflight 而不是简单加锁：缓存过期瞬间如果同时来了 5 个请求，
// 加锁方案会让 5 个请求排队各采一次；singleflight 只让 1 个去采，其余共享结果。
type Service struct {
	source ports.Metrics
	ttl    time.Duration
	log    *slog.Logger

	mu        sync.Mutex
	data      map[string]ports.HostMetrics
	expiresAt time.Time

	group singleflight.Group
}

func NewService(source ports.Metrics, ttl time.Duration, log *slog.Logger) *Service {
	if ttl <= 0 {
		ttl = 10 * time.Second
	}
	return &Service{source: source, ttl: ttl, log: log}
}

func (s *Service) Mode() string   { return s.source.Mode() }
func (s *Service) Source() string { return s.source.Source() }

// Invalidate 让缓存立即失效。主机增删改后必须调用，
// 否则新加的主机最长要等一个 TTL 周期才会出现在总览里。
func (s *Service) Invalidate() {
	s.mu.Lock()
	s.data = nil
	s.expiresAt = time.Time{}
	s.mu.Unlock()
}

// Cached 只返回尚未过期的缓存快照，绝不触发采集。
// 供「不能等 SSH」的调用方使用（例如对话助手的快速查询）。
func (s *Service) Cached() (map[string]ports.HostMetrics, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil || time.Now().After(s.expiresAt) {
		return nil, false
	}
	return copyMap(s.data), true
}

// snapshotTimeout 是一次共享采集的时间上限。
//
// singleflight 内的采集不再跟随调用方 ctx（否则首个请求断开会让所有等待者一起失败），
// 因此必须自己兜一个超时，避免采集卡死时后续所有请求都被这个 key 挡住。
const snapshotTimeout = 30 * time.Second

type snapshotOutcome struct {
	data map[string]ports.HostMetrics
	err  error
}

// Snapshot 返回指标快照。cached 表示本次是否直接命中缓存，
// 前端用它区分「刚采的」和「缓存里的」，避免误以为数据是实时的。
func (s *Service) Snapshot(ctx context.Context, hosts []ports.HostRef) (map[string]ports.HostMetrics, bool, error) {
	s.mu.Lock()
	if s.data != nil && time.Now().Before(s.expiresAt) {
		snapshot := copyMap(s.data)
		s.mu.Unlock()
		return snapshot, true, nil
	}
	s.mu.Unlock()

	// singleflight 的结果被所有等待者共享，不能挂在某一个调用方的 ctx 上：
	// 用户刷新页面导致 ctx 取消时，如果采集被中断，其他正在等的请求会一起失败。
	// 这里把采集放到独立 goroutine + 独立 ctx，调用方只等待「自己是否已经放弃」。
	outcome := make(chan snapshotOutcome, 1)
	go func() {
		result, err, _ := s.group.Do("snapshot", func() (any, error) {
			// 双重检查：等锁期间可能已经有人把缓存填好了。
			s.mu.Lock()
			if s.data != nil && time.Now().Before(s.expiresAt) {
				snapshot := copyMap(s.data)
				s.mu.Unlock()
				return snapshot, nil
			}
			s.mu.Unlock()

			collectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotTimeout)
			defer cancel()

			start := time.Now()
			fresh, err := s.source.QueryHosts(collectCtx, hosts)
			if err != nil {
				return nil, err
			}

			s.mu.Lock()
			s.data = fresh
			s.expiresAt = time.Now().Add(s.ttl)
			s.mu.Unlock()

			s.log.Debug("指标快照已刷新",
				"source", s.source.Source(),
				"hosts", len(fresh),
				"elapsedMs", time.Since(start).Milliseconds(),
			)
			return copyMap(fresh), nil
		})

		out := snapshotOutcome{err: err}
		if err == nil {
			if snapshot, ok := result.(map[string]ports.HostMetrics); ok {
				out.data = snapshot
			} else {
				out.data = map[string]ports.HostMetrics{}
			}
		}
		outcome <- out // 带缓冲，调用方放弃时也不会阻塞
	}()

	select {
	case <-ctx.Done():
		return nil, false, ctx.Err()
	case out := <-outcome:
		if out.err != nil {
			return nil, false, out.err
		}
		return out.data, false, nil
	}
}

// copyMap 返回浅拷贝：调用方可能对结果做增删（比如按环境过滤后剔除），
// 直接给缓存内部 map 会让下一次读取拿到被改过的数据。
func copyMap(src map[string]ports.HostMetrics) map[string]ports.HostMetrics {
	dst := make(map[string]ports.HostMetrics, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

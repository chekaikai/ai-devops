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

	result, err, _ := s.group.Do("snapshot", func() (any, error) {
		// 双重检查：等锁期间可能已经有人把缓存填好了。
		s.mu.Lock()
		if s.data != nil && time.Now().Before(s.expiresAt) {
			snapshot := copyMap(s.data)
			s.mu.Unlock()
			return snapshot, nil
		}
		s.mu.Unlock()

		start := time.Now()
		fresh, err := s.source.QueryHosts(ctx, hosts)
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
	if err != nil {
		return nil, false, err
	}

	snapshot, ok := result.(map[string]ports.HostMetrics)
	if !ok {
		return map[string]ports.HostMetrics{}, false, nil
	}
	return snapshot, false, nil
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

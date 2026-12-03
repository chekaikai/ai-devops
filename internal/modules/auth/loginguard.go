package auth

import (
	"sync"
	"time"
)

const (
	// 同一账号在窗口期内连续失败达到上限即锁定。
	loginFailureLimit  = 5
	loginFailureWindow = 15 * time.Minute
	loginLockDuration  = 15 * time.Minute
	// 同一来源 IP 的上限更宽：一个出口 NAT 后面可能坐着整个办公室。
	loginIPFailureLimit = 30
	// 防御性上限：异常流量下不让 map 无限增长。
	loginGuardMaxEntries = 4096
)

type loginAttempt struct {
	failures int
	until    time.Time // 计数窗口结束时间；锁定期间表示解锁时间
	locked   bool
}

// loginGuard 是进程内的登录失败计数器。
// 单副本部署时它就是完整防护；多副本下每个副本各记各的，
// 仍然显著抬高暴力破解成本，且不会因共享存储故障影响登录。
type loginGuard struct {
	mu      sync.Mutex
	entries map[string]loginAttempt
}

func newLoginGuard() *loginGuard {
	return &loginGuard{entries: make(map[string]loginAttempt)}
}

// blocked 返回最长还需要等待多久，0 表示未被锁定。
func (g *loginGuard) blocked(keys []string, now time.Time) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()

	var wait time.Duration
	for _, key := range keys {
		entry, ok := g.entries[key]
		if !ok {
			continue
		}
		if !now.Before(entry.until) {
			delete(g.entries, key)
			continue
		}
		if entry.locked {
			if d := entry.until.Sub(now); d > wait {
				wait = d
			}
		}
	}
	return wait
}

// fail 记一次失败；达到 limit 后锁定 lock 时长。
func (g *loginGuard) fail(key string, limit int, window, lock time.Duration, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()

	entry, ok := g.entries[key]
	if !ok {
		if len(g.entries) >= loginGuardMaxEntries {
			g.purge(now)
		}
		entry = loginAttempt{until: now.Add(window)}
	} else if !now.Before(entry.until) {
		// 窗口已过，重新计数。
		entry = loginAttempt{until: now.Add(window)}
	} else if entry.locked {
		// 锁定期间不再累加，避免攻击者把受害者账号无限期锁死。
		return
	}

	entry.failures++
	if entry.failures >= limit {
		entry.locked = true
		entry.until = now.Add(lock)
	}
	g.entries[key] = entry
}

func (g *loginGuard) reset(key string) {
	g.mu.Lock()
	delete(g.entries, key)
	g.mu.Unlock()
}

// purge 清理已过期的计数项。调用方需持有 g.mu。
func (g *loginGuard) purge(now time.Time) {
	for key, entry := range g.entries {
		if !now.Before(entry.until) {
			delete(g.entries, key)
		}
	}
}

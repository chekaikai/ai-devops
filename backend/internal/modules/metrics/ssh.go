package metrics

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/pcxx/ops-platform/internal/modules/connectivity"
	"github.com/pcxx/ops-platform/internal/ports"
)

// sshConcurrency 限制并发 SSH 数。
// 目标机的 sshd 有 MaxStartups 限制（默认 10:30:60），
// 一次开几十条连接会被直接拒绝，表现为「随机几台采不到」。
const sshConcurrency = 6

// SSHCollector 直接 SSH 到主机读 /proc 采集指标，不依赖 Prometheus / node_exporter。
// 适合中小规模环境：零 Agent、零额外组件，代价是每次采集都有 SSH 握手开销。
type SSHCollector struct {
	defaults connectivity.Credentials
	log      *slog.Logger
}

func NewSSHCollector(defaults connectivity.Credentials, log *slog.Logger) *SSHCollector {
	return &SSHCollector{defaults: defaults, log: log}
}

func (c *SSHCollector) Mode() string   { return "real" }
func (c *SSHCollector) Source() string { return "ssh" }

// QueryHosts 并发采集，单台失败只记日志不影响其它主机。
// 这一点很重要：一台机器网络抖动不该让整个总览页变成错误页。
func (c *SSHCollector) QueryHosts(ctx context.Context, hosts []ports.HostRef) (map[string]ports.HostMetrics, error) {
	out := make(map[string]ports.HostMetrics, len(hosts))
	if len(hosts) == 0 {
		return out, nil
	}

	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(sshConcurrency)

	for _, host := range hosts {
		host := host
		g.Go(func() error {
			item, err := c.collect(gctx, host)
			if err != nil {
				// 没配凭据是「运维还没填」，不是故障：用 Debug 级别，
				// 否则 15 台未配置的主机会每 10 秒刷 15 条 WARN，把真问题淹没。
				if errors.Is(err, connectivity.ErrNoCredentials) {
					c.log.Debug("主机未配置 SSH 凭据，跳过指标采集", "host", host.Name)
				} else {
					c.log.Warn("SSH 指标采集失败", "host", host.Name, "ip", host.IP, "reason", err)
				}
				return nil // 刻意不返回错误：单机失败是常态，不是整批失败
			}
			mu.Lock()
			out[host.Name] = item
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait()
	return out, nil
}

func (c *SSHCollector) collect(ctx context.Context, host ports.HostRef) (ports.HostMetrics, error) {
	creds := c.resolve(host)

	timeout := creds.Timeout
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	// 脚本里有两段采样（约 0.6s）加一次 SSH 握手，给足余量但必须有上限。
	runCtx, cancel := context.WithTimeout(ctx, timeout+3*time.Second)
	defer cancel()

	output, err := connectivity.Exec(runCtx, host.IP, creds, remoteScript)
	if err != nil {
		return ports.HostMetrics{}, err
	}
	return ParseSnapshot(host.Name, output)
}

// resolve 实现「主机级凭据优先、全局兜底」。
// 与 connectivity 里的解析保持同一套规则，避免两处行为不一致。
func (c *SSHCollector) resolve(host ports.HostRef) connectivity.Credentials {
	creds := c.defaults
	if host.SSH != nil {
		if host.SSH.User != "" {
			creds.User = host.SSH.User
		}
		if host.SSH.Password != "" {
			creds.Password = host.SSH.Password
		}
		if host.SSH.Port > 0 {
			creds.Port = host.SSH.Port
		}
	}
	return creds
}

package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"
)

// 单步输出的上限。插件把整个构建日志塞进 output 会让 step_executions 迅速膨胀，
// 日志应该走 log 回调（事件流），output 只放结构化结果。
const maxOutputBytes = 1 << 20

// Manager 负责「解析插件 → 加超时 → 隔离 panic → 收敛输出」。
// 引擎只跟 Manager 打交道，不直接持有 Plugin。
type Manager struct {
	registry *Registry
	log      *slog.Logger
	timeout  time.Duration
	max      time.Duration
}

func NewManager(reg *Registry, defaultTimeout time.Duration, log *slog.Logger) *Manager {
	if defaultTimeout <= 0 {
		defaultTimeout = 10 * time.Minute
	}
	if log == nil {
		log = slog.Default()
	}
	return &Manager{registry: reg, log: log, timeout: defaultTimeout, max: 24 * time.Hour}
}

// ErrPluginNotFound 让引擎区分「配置写错」和「插件执行失败」。
var ErrPluginNotFound = errors.New("插件不存在")

// Resolve 供创建流水线时做「插件是否存在」的早期校验。
func (m *Manager) Resolve(ref string) (Metadata, error) {
	_, meta, err := m.registry.Resolve(ref)
	if err != nil {
		return Metadata{}, fmt.Errorf("%w: %s", ErrPluginNotFound, err)
	}
	return meta, nil
}

// List 返回全部插件元数据。
func (m *Manager) List() []Metadata { return m.registry.List() }

// Execute 执行一次插件调用。
//
// timeout 是步骤声明的超时；0 表示用默认值。无论如何都不会超过 Manager 的硬上限：
// 一个插件卡死会占住一个 Worker 和一条数据库租约，必须有兜底。
func (m *Manager) Execute(ctx context.Context, ref string, input map[string]any, timeout time.Duration, logLine func(string)) (map[string]any, error) {
	plugin, meta, err := m.registry.Resolve(ref)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPluginNotFound, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = m.timeout
	}
	if timeout > m.max {
		timeout = m.max
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if logLine == nil {
		logLine = func(string) {}
	}

	// panic 隔离：一个插件的空指针不该让整个后端进程退出。
	// 这是「插件是外部扩展」这一事实的最低成本防线。
	var (
		output   map[string]any
		execErr  error
		panicked bool
	)
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				panicked = true
				execErr = fmt.Errorf("插件 %s 执行 panic: %v", meta.Name, rec)
				m.log.Error("插件执行 panic", "plugin", meta.Name, "version", meta.Version, "panic", rec, "stack", string(debug.Stack()))
			}
		}()
		if streaming, ok := plugin.(Streaming); ok {
			output, execErr = streaming.ExecuteStream(runCtx, input, logLine)
			return
		}
		output, execErr = plugin.Execute(runCtx, input)
	}()
	if panicked {
		return nil, execErr
	}

	if execErr != nil {
		return output, execErr
	}
	if runCtx.Err() != nil {
		// 插件自己忽略了 ctx 并正常返回，但超时/取消已经发生：
		// 以引擎视角为准，否则会把一次超时当成成功。
		return nil, runCtx.Err()
	}

	if len(output) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return nil, fmt.Errorf("插件 %s 的输出无法序列化: %w", meta.Name, err)
	}
	if len(raw) > maxOutputBytes {
		return nil, fmt.Errorf("插件 %s 的输出超过 %d 字节上限，请把日志写入日志流", meta.Name, maxOutputBytes)
	}
	return output, nil
}

// Package ports 定义领域层依赖的外部能力接口。
//
// 这一层存在的意义：service 只依赖接口，不依赖具体实现。
// 于是「指标从 Prometheus 来」和「指标从 SSH 直连来」对业务代码是同一件事，
// 切换后端不需要动业务逻辑——这正是 Node 版做到了一半的地方，
// 但它的接口定义在 adapters/types.ts 里，与某个具体实现绑在一起。
package ports

import "context"

// MetricPoint 是折线图上的一个采样点。
type MetricPoint struct {
	TS     string  `json:"ts"`
	CPUPct float64 `json:"cpuPct"`
	MemPct float64 `json:"memPct"`
}

// HostMetrics 是一台主机在某一时刻的运行指标。
type HostMetrics struct {
	Host        string        `json:"host"`
	CPUPct      float64       `json:"cpuPct"`
	MemPct      float64       `json:"memPct"`
	DiskPct     float64       `json:"diskPct"`
	Load1       float64       `json:"load1"`
	NetInMbps   float64       `json:"netInMbps"`
	NetOutMbps  float64       `json:"netOutMbps"`
	UptimeHours int           `json:"uptimeHours"`
	Series      []MetricPoint `json:"series"`
	CollectedAt string        `json:"collectedAt"`
}

// SSHOverride 是主机级凭据覆盖项，未填的字段回退全局配置。
type SSHOverride struct {
	User     string
	Password string
	Port     int
}

// HostRef 是采集指标所需的最小主机信息。
// 只带 name/ip/凭据，不把整行数据库记录传进适配器，避免适配器与表结构耦合。
type HostRef struct {
	Name string
	IP   string
	SSH  *SSHOverride
}

// Metrics 是指标来源接口。
type Metrics interface {
	// Mode 返回 mock 或 real，前端据此提示「数据是模拟的还是真实的」。
	Mode() string
	// Source 返回具体来源：prometheus / ssh / mock。
	Source() string
	// QueryHosts 批量采集。返回的 map 只包含成功采到的主机，
	// 单台失败不应影响其它主机。
	QueryHosts(ctx context.Context, hosts []HostRef) (map[string]HostMetrics, error)
}

// BuildResult 是一次构建触发的结果。
type BuildRef struct {
	QueueID string
	BuildNo int
}

// BuildStatus 是构建的当前状态。
type BuildStatus struct {
	Building bool
	Result   string
	Log      string
}

// Jenkins 是 CI 能力接口。
type Jenkins interface {
	TriggerBuild(ctx context.Context, job string, params map[string]string) (BuildRef, error)
	GetBuildStatus(ctx context.Context, job string, buildNo int) (BuildStatus, error)
}

// PlaybookResult 是一次 playbook 执行的结果。
type PlaybookResult struct {
	Status string
	TaskID string
	Output string
}

// PlaybookRequest 描述要执行的 playbook。
type PlaybookRequest struct {
	Playbook  string
	Limit     string
	ExtraVars map[string]string
}

// Automation 是配置下发与批量执行能力接口。
type Automation interface {
	RunPlaybook(ctx context.Context, req PlaybookRequest) (PlaybookResult, error)
}

// Bundle 汇总全部外部能力，便于装配层一次性注入。
type Bundle struct {
	Mode     string
	Metrics  Metrics
	Jenkins  Jenkins
	Automation Automation
}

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
	// Source 返回具体来源：ssh。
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

// BuildSpec 描述一次平台内构建（不依赖外部 Jenkins）。
type BuildSpec struct {
	// Method 决定用什么方式构建：kaniko（K8s 构建 Pod）或 docker（本机 docker build）。
	// K8s 部署目标用 kaniko，虚拟机部署目标用 docker。
	Method string

	// 构建目标集群（K8s 集群 ID）。kaniko 方法必需；docker 方法留空。
	ClusterID string
	// 构建 Job 运行的命名空间，空串用集群/配置默认值。
	BuildNamespace string

	// 代码源。
	ExpectedCommit string
	RecordBuild    func(commit, digest string) error
	RepoURL        string // 完整 git 地址
	Branch         string
	GitCred        string // 可选，私有仓库访问凭据（user:token 或 token）

	// 构建定义。
	DockerfilePath string            // 仓库内 Dockerfile 相对路径，空串 = 根目录
	BuildArgs      map[string]string // 构建参数

	// 编译步骤：clone 之后、构建镜像之前执行（如 mvn clean package）。
	// 编译属于流水线，不塞进 Dockerfile——镜像只负责运行，代码怎么编是流水线的事。
	// 为空表示不需要编译：要么 Dockerfile 自己多阶段构建，要么源码树已就绪。
	BuildCommands []string
	// BuildImage 是执行 BuildCommands 的容器镜像（如 ci-maven）。
	// BuildCommands 非空时必须提供。
	BuildImage string
	// CacheImage 是可选的依赖缓存种子镜像：镜像内 /m2 目录会被拷进
	// /workspace/.m2 再执行 BuildCommands。用来跳过每次构建的依赖全量下载，
	// 空串表示不做缓存预热（依赖照旧在线拉取）。
	CacheImage string

	// 目标镜像（含 tag）。
	Destination string

	// Registry 推送凭据。
	RegistryHost     string
	RegistryUsername string
	RegistryPassword string
	RegistryInsecure bool

	// 制品导出（jar / war 部署用）：构建完成后从镜像里拷出该路径的制品文件。
	// 仅 docker 方法使用；空串表示不导出制品（image 部署）。
	ArtifactPath string
	// 制品导出后的本地落盘路径（含文件名），供制品存储使用。
	// 构建引擎把制品文件写到这里，ArtifactURL 供部署阶段下载。
	ArtifactDest string
	// 制品下载地址（部署命令 {{artifact}} 占位符注入的值）。
	// 非空表示本次构建产出了可下载制品。
	ArtifactURL string
}

// 构建方法常量，与 BuildSpec.Method 对应。
const (
	BuildMethodKaniko = "kaniko"
	BuildMethodDocker = "docker"
)

// BuildEngine 是平台内构建能力接口。
// 实现（Kaniko 等）负责：拉代码 → 构建镜像 → 推送到仓库，
// 通过 sink 逐行回传日志，返回最终状态。
type BuildEngine interface {
	// Run 执行一次构建，阻塞直到成功或失败。sink 用于实时日志回传。
	Run(ctx context.Context, spec BuildSpec, sink func(line string)) error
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
	// Content 是本次要下发的配置正文（SSH 直连实现需要它落盘到目标主机；
	// Ansible 实现可以从服务端自行拉取，可忽略）。
	Content string
	// FilePath 是配置在目标主机上的落盘路径（SSH 直连实现用；Ansible 忽略）。
	FilePath string
}

// Automation 是配置下发与批量执行能力接口。
type Automation interface {
	RunPlaybook(ctx context.Context, req PlaybookRequest) (PlaybookResult, error)
}

// Bundle 汇总全部外部能力，便于装配层一次性注入。
type Bundle struct {
	Metrics    Metrics
	Jenkins    Jenkins
	Automation Automation
	// Build 是平台内构建引擎；为 nil 表示未开启平台构建。
	Build BuildEngine
}

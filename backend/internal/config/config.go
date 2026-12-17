// Package config 集中管理全部运行时配置。
//
// 硬规则：
//   - 配置只来自环境变量（可经 .env 文件注入），任何模块都不得直接读取 os.Getenv；
//   - 启动时一次性校验，失败立即返回错误由 main 退出（快速失败），
//     不允许「配置错了但服务照跑，直到第一次用到才炸」。
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Auth 是鉴权相关配置。
type Auth struct {
	AccessSecret   string
	AccessTTL      time.Duration
	RefreshTTLDays int
	RefreshCookie  string
	// CookieSecure 决定 refresh cookie 是否带 Secure 标志：auto | true | false。
	// auto 跟随 APP_ENV（production 视为 https 部署）。
	// 纯 HTTP 入口（如 http://ip:nodeport）必须显式设为 false，
	// 否则浏览器会丢弃带 Secure 的 cookie，刷新页面就回到登录页。
	CookieSecure string
}

// SSHCredential 是 SSH 连接的可选凭据来源，主机级配置优先于此处的全局兜底。
type SSHCredential struct {
	User     string
	Port     int
	KeyPath  string
	Password string
	Timeout  time.Duration
}

// MetricsConfig 决定指标从哪里来。当前只支持 SSH 直连采集，
// 未配置或采集失败时直接返回错误，不会用模拟数据填充。
type MetricsConfig struct {
	Backend string // auto | ssh
	SSH     SSHCredential
}

type JenkinsConfig struct {
	BaseURL   string
	User      string
	APIToken  string
	VerifySSL bool
}

type PrometheusConfig struct {
	BaseURL     string
	BearerToken string
	SSHFallback SSHCredential
}

type AnsibleConfig struct {
	PlaybookDir string
	Inventory   string
	SSHUser     string
	SSHKeyPath  string
	Timeout     time.Duration
}

// ConfigDeployConfig 决定「配置下发」走哪条路径。
// Backend: ansible | ssh。ssh 表示直接 SSH 到纳管主机推送配置，不依赖 Ansible。
type ConfigDeployConfig struct {
	Backend     string // ansible | ssh
	TargetDir   string // 配置在目标主机上的落盘目录，默认 /etc/{{service}}/conf.d
	ReloadCmd   string // 下发后触发的 reload 命令，默认 systemctl reload {{service}}
	SSHUser     string // SSH 直连默认用户（未在主机级配置时用）
	SSHKeyPath  string // SSH 直连默认私钥
	SSHPassword string // SSH 直连默认密码
	Timeout     time.Duration
}

// BuildConfig 控制平台内构建（不依赖外部 Jenkins）。
// Mode: off | kaniko。off 时走服务绑定的外部 Jenkins，未绑定则发布失败。
//
// 构建集群（BuildCluster*）是平台内构建专用 K8s 集群，与业务集群隔离：
// 不管最终部署目标是 K8s 还是虚拟机，构建 Job 都跑在这里。
// 未配置时回退到「用发布目标自己的集群」构建。
type BuildConfig struct {
	Mode           string // off | kaniko
	KanikoImage    string // kaniko 执行器镜像，默认 gcr.io/kaniko-project/executor:latest
	GitImage       string // git clone 用镜像，默认 alpine/git:latest
	BuildNamespace string // 构建 Pod 运行的命名空间，默认 default
	Timeout        time.Duration
	// RegistryMirrors 是 Docker Hub 镜像加速地址（逗号分隔），
	// 传给 Kaniko 的 --registry-mirror，解决构建机拉不到 index.docker.io 的问题。
	RegistryMirrors []string

	// 编译镜像不在这里配：它由「构建工具链」页面维护并存在数据库里。
	// 同一个环境里 Java 8 和 Java 17 往往同时存在，按环境变量只能配一套，
	// 版本差异只能靠改部署配置重启发版，满足不了按项目区分版本的需求。

	// BaseImage 是 Dockerfile 的 FROM 兜底（按语言映射到内网基础镜像）。
	// 集群无外网时 kaniko 拉不到 docker.io 的 eclipse-temurin / node / golang，
	// 会在「Retrieving image manifest」处超时。这里配好内网镜像地址后，
	// 平台在构建时自动注入 BASE_IMAGE 构建参数（Dockerfile 用 ARG BASE_IMAGE 接收），
	// 用户不必改每个仓库的 Dockerfile。
	// 形如：java=ctmc-nexus-01:5000/ops-platform/eclipse-temurin:17-jre
	// 留空则该语言不注入，沿用 Dockerfile 默认值。
	BaseImages map[string]string

	// CacheImages 是编译依赖缓存种子镜像（按语言映射），形如
	// java=ctmc-nexus-01:5000/ops-platform/m2-cache-java17:1。
	// 构建时把镜像里的依赖缓存拷进工作区，避免每次构建重下全套依赖。
	CacheImages map[string]string

	// 独立构建集群（可选）。二选一：Kubeconfig 优先，其次 API Server + Token。
	BuildClusterKubeconfig string // 完整 kubeconfig（YAML），含 CA 与 ServiceAccount Token
	BuildClusterAPIServer  string // 直接填 API Server 地址（配合 BuildClusterToken 用）
	BuildClusterToken      string // ServiceAccount Token
	BuildClusterCACert     string // CA 证书 PEM（base64，可选）
	BuildClusterInsecure   bool   // 跳过 TLS 校验（仅测试环境）
}

type AdaptersConfig struct {
	Metrics      MetricsConfig
	Jenkins      JenkinsConfig
	Prometheus   PrometheusConfig
	Ansible      AnsibleConfig
	ConfigDeploy ConfigDeployConfig
	Build        BuildConfig
}

// AIOpsConfig 是可选的 LLM 增强分析配置。
// 全部留空时 AIOps 仍然可用（纯规则引擎），界面会明确标注分析来源，
// 不会拿「AI」两个字冒充已接入大模型。
type AIOpsConfig struct {
	LLMBaseURL string
	LLMAPIKey  string
	LLMModel   string
	Timeout    time.Duration
	// ScanInterval 是自动巡检间隔；0 表示关闭自动巡检。
	ScanInterval time.Duration
}

// RetentionConfig 控制历史表（审计日志、事件流、已完成任务、发件箱、巡检留档）的保留天数。
// 某项设为 0 表示不自动清理该表；CleanupInterval 为 0 表示关闭定时清理。
type RetentionConfig struct {
	AuditDays       int
	EventsDays      int
	JobsDays        int
	OutboxDays      int
	AIOpsRunsDays   int
	CleanupInterval time.Duration
}

// Config 是校验后的完整配置，其它包只读不改。
type Config struct {
	Env         string
	Port        int
	LogLevel    slog.Level
	DatabaseDSN string
	// MigrationsDir 是迁移 SQL 文件目录（不编译进二进制，部署时挂载/指定）。
	// 默认 ./migrations，可用 MIGRATIONS_DIR 覆盖。
	MigrationsDir string
	Auth          Auth
	CORSOrigins   []string
	Adapters      AdaptersConfig
	AIOps         AIOpsConfig
	Retention     RetentionConfig
	// SSHHostKeyPolicy 控制 SSH 主机指纹校验：tofu（默认，首次信任后严格比对）或 off。
	SSHHostKeyPolicy string
	// ArtifactDir 是平台内构建产出的非镜像制品（jar/war）的本地存储目录。
	ArtifactDir string

	// CredentialKey 用于 SSH 密码与各类 token 落库前的 AES-256-GCM 加密，
	// 长度必须为 32 字节，由部署系统注入（容器里通过环境变量传入）。
	// 密钥与数据库分离保存：数据库被拷走不等于外部系统被接管。
	CredentialKey []byte
}

func (c Config) IsProduction() bool { return c.Env == "production" }

// SecureCookie 决定 refresh cookie 是否加 Secure 标志。
// 显式配置优先；auto 时按 APP_ENV 推断（production 走 https）。
// 部署在纯 HTTP 入口时必须配 COOKIE_SECURE=false，
// 否则浏览器拒收 Secure cookie，刷新即掉登录。
func (c Config) SecureCookie() bool {
	switch c.Auth.CookieSecure {
	case "true":
		return true
	case "false":
		return false
	default:
		return c.IsProduction()
	}
}

// Load 读取并校验配置。任何一项不合法都返回聚合后的错误，一次说清所有问题。
func Load() (Config, error) {
	loadDotEnv()

	var problems []string

	cfg := Config{
		Env:           envString("APP_ENV", "development"),
		LogLevel:      parseLevel(envString("LOG_LEVEL", "info")),
		DatabaseDSN:   envString("MYSQL_DSN", ""),
		MigrationsDir: envString("MIGRATIONS_DIR", "./migrations"),
		ArtifactDir:   envString("ARTIFACT_DIR", "./data/artifacts"),
	}

	// 数据库是外部 MySQL：启动前先校验 DSN 格式，避免连上之后才报错。
	if cfg.DatabaseDSN == "" {
		problems = append(problems, "MYSQL_DSN 未配置，形如 user:password@tcp(mysql:3306)/ops_platform?charset=utf8mb4")
	} else if parsed, err := mysql.ParseDSN(cfg.DatabaseDSN); err != nil {
		problems = append(problems, fmt.Sprintf("MYSQL_DSN 格式非法: %v", err))
	} else if parsed.DBName == "" {
		problems = append(problems, "MYSQL_DSN 必须包含数据库名，形如 .../ops_platform")
	}

	switch cfg.Env {
	case "development", "test", "production":
	default:
		problems = append(problems, fmt.Sprintf("APP_ENV=%q 不合法，只能是 development / test / production", cfg.Env))
	}

	// API_PORT 是 Go 服务唯一监听端口。
	if raw, err := strconv.Atoi(envString("API_PORT", "8081")); err != nil || raw <= 0 || raw > 65535 {
		problems = append(problems, "API_PORT 必须是 1-65535 的整数")
	} else {
		cfg.Port = raw
	}

	cfg.Auth = Auth{
		AccessSecret:   envString("JWT_ACCESS_SECRET", ""),
		AccessTTL:      parseDuration(envString("ACCESS_TOKEN_TTL", "15m")),
		RefreshTTLDays: envInt("REFRESH_TOKEN_TTL_DAYS", 7),
		RefreshCookie:  "pcxx_rt",
		CookieSecure:   strings.ToLower(envString("COOKIE_SECURE", "auto")),
	}
	if len(cfg.Auth.AccessSecret) < 16 {
		problems = append(problems, "JWT_ACCESS_SECRET 至少 16 个字符")
	}
	switch cfg.Auth.CookieSecure {
	case "auto", "true", "false":
	default:
		problems = append(problems, "COOKIE_SECURE 只能是 auto / true / false")
	}
	if cfg.Auth.RefreshTTLDays <= 0 {
		problems = append(problems, "REFRESH_TOKEN_TTL_DAYS 必须为正整数")
	}

	cfg.CORSOrigins = splitAndTrim(envString("CORS_ORIGINS", "http://localhost:8081,http://localhost:5174"))

	cfg.Adapters = AdaptersConfig{
		Metrics: MetricsConfig{
			Backend: envString("METRICS_BACKEND", "ssh"),
			SSH: SSHCredential{
				User:     envString("METRICS_SSH_USER", "root"),
				Port:     envInt("METRICS_SSH_PORT", 22),
				KeyPath:  envString("METRICS_SSH_KEY_PATH", ""),
				Password: envString("METRICS_SSH_PASSWORD", ""),
				Timeout:  time.Duration(envInt("METRICS_SSH_TIMEOUT_MS", 8000)) * time.Millisecond,
			},
		},
		Jenkins: JenkinsConfig{
			BaseURL:   envString("JENKINS_URL", ""),
			User:      envString("JENKINS_USER", ""),
			APIToken:  envString("JENKINS_API_TOKEN", ""),
			VerifySSL: envString("JENKINS_VERIFY_SSL", "true") != "false",
		},
		Prometheus: PrometheusConfig{
			BaseURL:     envString("PROMETHEUS_URL", ""),
			BearerToken: envString("PROMETHEUS_BEARER_TOKEN", ""),
		},
		Ansible: AnsibleConfig{
			PlaybookDir: envString("ANSIBLE_PLAYBOOK_DIR", ""),
			Inventory:   envString("ANSIBLE_INVENTORY", ""),
			SSHUser:     envString("ANSIBLE_SSH_USER", ""),
			SSHKeyPath:  envString("ANSIBLE_SSH_KEY_PATH", ""),
			Timeout:     time.Duration(envInt("ANSIBLE_TIMEOUT_MS", 120000)) * time.Millisecond,
		},
		ConfigDeploy: ConfigDeployConfig{
			Backend:     envString("CONFIG_DEPLOY_BACKEND", "ssh"),
			TargetDir:   envString("CONFIG_DEPLOY_TARGET_DIR", "/etc/{{service}}/conf.d"),
			ReloadCmd:   envString("CONFIG_DEPLOY_RELOAD_CMD", "sudo systemctl reload {{service}}"),
			SSHUser:     envString("CONFIG_DEPLOY_SSH_USER", "root"),
			SSHKeyPath:  envString("CONFIG_DEPLOY_SSH_KEY_PATH", ""),
			SSHPassword: envString("CONFIG_DEPLOY_SSH_PASSWORD", ""),
			Timeout:     time.Duration(envInt("CONFIG_DEPLOY_TIMEOUT_MS", 120000)) * time.Millisecond,
		},
		Build: BuildConfig{
			Mode:            envString("PLATFORM_BUILD", "off"),
			KanikoImage:     envString("KANIKO_IMAGE", "gcr.io/kaniko-project/executor:latest"),
			GitImage:        envString("BUILD_GIT_IMAGE", "alpine/git:latest"),
			BuildNamespace:  envString("BUILD_NAMESPACE", "default"),
			Timeout:         time.Duration(envInt("BUILD_TIMEOUT_MS", 600000)) * time.Millisecond,
			RegistryMirrors: envList("BUILD_REGISTRY_MIRRORS"),

			// 形如 java=img1,node=img2；留空表示不注入 BASE_IMAGE。
			BaseImages:  envMap("BUILD_BASE_IMAGES"),
			CacheImages: envMap("BUILD_CACHE_IMAGES"),

			BuildClusterKubeconfig: envString("BUILD_CLUSTER_KUBECONFIG", ""),
			BuildClusterAPIServer:  envString("BUILD_CLUSTER_API_SERVER", ""),
			BuildClusterToken:      envString("BUILD_CLUSTER_TOKEN", ""),
			BuildClusterCACert:     envString("BUILD_CLUSTER_CA_CERT", ""),
			BuildClusterInsecure:   envBool("BUILD_CLUSTER_INSECURE"),
		},
	}

	cfg.AIOps = AIOpsConfig{
		LLMBaseURL: strings.TrimRight(envString("AIOPS_LLM_BASE_URL", ""), "/"),
		LLMAPIKey:  envString("AIOPS_LLM_API_KEY", ""),
		LLMModel:   envString("AIOPS_LLM_MODEL", "gpt-4o-mini"),
		Timeout:    time.Duration(envInt("AIOPS_LLM_TIMEOUT_MS", 20000)) * time.Millisecond,
	}
	if cfg.AIOps.LLMBaseURL != "" && cfg.AIOps.LLMAPIKey == "" {
		problems = append(problems, "配置了 AIOPS_LLM_BASE_URL 时必须提供 AIOPS_LLM_API_KEY")
	}

	cfg.SSHHostKeyPolicy = strings.ToLower(strings.TrimSpace(envString("SSH_HOST_KEY_POLICY", "tofu")))
	switch cfg.SSHHostKeyPolicy {
	case "tofu", "off", "insecure", "none":
	default:
		problems = append(problems, fmt.Sprintf("SSH_HOST_KEY_POLICY=%q 不合法，只能是 tofu 或 off", cfg.SSHHostKeyPolicy))
	}

	cleanupHours := envInt("RETENTION_CLEANUP_INTERVAL_HOURS", 6)
	if cleanupHours < 0 {
		problems = append(problems, "RETENTION_CLEANUP_INTERVAL_HOURS 不能为负数")
	}
	cfg.Retention = RetentionConfig{
		AuditDays:       envInt("RETENTION_AUDIT_DAYS", 180),
		EventsDays:      envInt("RETENTION_EVENTS_DAYS", 30),
		JobsDays:        envInt("RETENTION_JOBS_DAYS", 30),
		OutboxDays:      envInt("RETENTION_OUTBOX_DAYS", 14),
		AIOpsRunsDays:   envInt("RETENTION_AIOPS_RUNS_DAYS", 90),
		CleanupInterval: time.Duration(cleanupHours) * time.Hour,
	}
	if cfg.Retention.AuditDays < 0 || cfg.Retention.EventsDays < 0 || cfg.Retention.JobsDays < 0 ||
		cfg.Retention.OutboxDays < 0 || cfg.Retention.AIOpsRunsDays < 0 {
		problems = append(problems, "RETENTION_*_DAYS 不能为负数（0 表示不自动清理）")
	}

	// Jenkins 是可选的全局兜底：服务可以在「集成」里单独绑定 Jenkins，
	// 也可以使用平台内构建。但只要填了其中任意一项，就必须填全，
	// 避免半套配置在第一次发布时才暴露问题。
	jenkinsSet := strings.TrimSpace(cfg.Adapters.Jenkins.BaseURL) != ""
	jenkinsCredSet := strings.TrimSpace(cfg.Adapters.Jenkins.User) != "" && strings.TrimSpace(cfg.Adapters.Jenkins.APIToken) != ""
	if jenkinsSet && !jenkinsCredSet {
		problems = append(problems, "配置了 JENKINS_URL 时必须同时提供 JENKINS_USER 与 JENKINS_API_TOKEN")
	}
	if !jenkinsSet && jenkinsCredSet {
		problems = append(problems, "配置了 JENKINS_USER / JENKINS_API_TOKEN 时必须同时提供 JENKINS_URL")
	}

	switch cfg.Adapters.Metrics.Backend {
	case "auto", "ssh":
	case "prometheus":
		problems = append(problems, "METRICS_BACKEND=prometheus 尚未实现，请使用 ssh 采集或先接入真实 Prometheus 采集器")
	default:
		problems = append(problems, fmt.Sprintf("METRICS_BACKEND=%q 不合法，只能是 auto / ssh", cfg.Adapters.Metrics.Backend))
	}

	switch cfg.Adapters.Build.Mode {
	case "off", "kaniko":
	default:
		problems = append(problems, fmt.Sprintf("PLATFORM_BUILD=%q 不合法，只能是 off 或 kaniko", cfg.Adapters.Build.Mode))
	}

	switch cfg.Adapters.ConfigDeploy.Backend {
	case "ansible":
		// 选择了 Ansible 就必须把执行参数配全，否则每次下发都会在运行期失败。
		if strings.TrimSpace(cfg.Adapters.Ansible.PlaybookDir) == "" {
			problems = append(problems, "CONFIG_DEPLOY_BACKEND=ansible 时必须提供 ANSIBLE_PLAYBOOK_DIR")
		}
		if strings.TrimSpace(cfg.Adapters.Ansible.Inventory) == "" {
			problems = append(problems, "CONFIG_DEPLOY_BACKEND=ansible 时必须提供 ANSIBLE_INVENTORY")
		}
	case "ssh":
	default:
		problems = append(problems, fmt.Sprintf("CONFIG_DEPLOY_BACKEND=%q 不合法，只能是 ansible 或 ssh", cfg.Adapters.ConfigDeploy.Backend))
	}
	// 独立构建集群：API Server 与 Token 必须成对出现，否则连不上还会误以为配置正确。
	if cfg.Adapters.Build.Mode == "kaniko" {
		bc := cfg.Adapters.Build
		if bc.BuildClusterAPIServer != "" && bc.BuildClusterToken == "" {
			problems = append(problems, "配置了 BUILD_CLUSTER_API_SERVER 时必须提供 BUILD_CLUSTER_TOKEN")
		}
		if bc.BuildClusterAPIServer == "" && bc.BuildClusterToken != "" {
			problems = append(problems, "配置了 BUILD_CLUSTER_TOKEN 时必须提供 BUILD_CLUSTER_API_SERVER")
		}
	}

	if key, err := resolveCredentialKey(); err != nil {
		problems = append(problems, err.Error())
	} else {
		cfg.CredentialKey = key
	}

	if len(problems) > 0 {
		return Config{}, fmt.Errorf("配置校验失败，拒绝启动：\n  - %s", strings.Join(problems, "\n  - "))
	}
	return cfg, nil
}

// resolveCredentialKey 解析凭据加密密钥。
// 支持两种写法：32 字节原始字符串，或 base64 编码的 32 字节。
func resolveCredentialKey() ([]byte, error) {
	return ParseCredentialKey(os.Getenv("CREDENTIAL_KEY"))
}

func ParseCredentialKey(value string) ([]byte, error) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return nil, errors.New("CREDENTIAL_KEY 未设置：SSH 密码将无法加密落库，请提供 32 字节密钥（base64 或原文）")
	}
	key := []byte(raw)
	if len(key) == 32 {
		return key, nil
	}
	if decoded, err := base64.StdEncoding.DecodeString(raw); err == nil && len(decoded) == 32 {
		return decoded, nil
	}
	return nil, fmt.Errorf("CREDENTIAL_KEY 长度必须为 32 字节（当前 %d 字节），可用 openssl rand -base64 32 生成", len(key))
}

// loadDotEnv 从当前目录向上最多找三层 .env，先找到的先加载、不覆盖已有环境变量。
// 这样无论是从仓库根目录还是 backend/ 启动都能读到同一份配置。
func loadDotEnv() {
	dir, err := os.Getwd()
	if err != nil {
		return
	}
	for i := 0; i < 3; i++ {
		path := filepath.Join(dir, ".env")
		if data, err := os.ReadFile(path); err == nil {
			applyEnvFile(string(data))
			return
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return
		}
		dir = parent
	}
}

// applyEnvFile 是一个最小可用的 .env 解析器：支持注释、空行、引号与 export 前缀。
func applyEnvFile(content string) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'') {
			value = value[1 : len(value)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, value)
		}
	}
}

func envString(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

// envList 读取逗号分隔的字符串列表，忽略空项与首尾空格。
func envList(key string) []string {
	raw := envString(key, "")
	if raw == "" {
		return nil
	}
	out := make([]string, 0, 4)
	for _, part := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// envMap 解析 key=value 形式的逗号分隔列表（如 java=img1,node=img2）。
// 值里可能含逗号之外的字符（镜像地址含冒号和斜杠），只按第一个 = 切分。
func envMap(key string) map[string]string {
	raw := envString(key, "")
	if raw == "" {
		return nil
	}
	out := make(map[string]string, 4)
	for _, part := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		if k != "" && v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func envInt(key string, fallback int) int {
	if v, ok := os.LookupEnv(key); ok {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return fallback
}

func envBool(key string) bool {
	v, ok := os.LookupEnv(key)
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func parseDuration(raw string) time.Duration {
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	return 15 * time.Minute
}

func parseLevel(raw string) slog.Level {
	switch strings.ToLower(raw) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func splitAndTrim(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

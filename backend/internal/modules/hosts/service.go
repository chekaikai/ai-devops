package hosts

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/connectivity"
	"github.com/pcxx/ops-platform/internal/modules/metrics"
	"github.com/pcxx/ops-platform/internal/ports"
)

// ── 对外视图 ────────────────────────────────────────────────

// SSHView 是 SSH 配置的安全视图：只暴露「有没有密码」，绝不回传密码本身。
type SSHView struct {
	CredentialInvalid bool   `json:"credentialInvalid,omitempty"`
	User              string `json:"user"`
	HasPassword       bool   `json:"hasPassword"`
	Port              int    `json:"port"`
	CredentialSource  string `json:"credentialSource"`
	UserSet           bool   `json:"userSet"`
	PortSet           bool   `json:"portSet"`
}

// View 是列表/详情返回的主机结构。
type View struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	IP           string             `json:"ip"`
	Env          string             `json:"env"`
	Group        string             `json:"group"`
	OS           string             `json:"os"`
	CPUCores     int                `json:"cpuCores"`
	MemMB        int                `json:"memMb"`
	Status       string             `json:"status"`
	AgentVersion string             `json:"agentVersion"`
	SSH          SSHView            `json:"ssh"`
	LastSeen     *string            `json:"lastSeen"`
	Metrics      *ports.HostMetrics `json:"metrics"`
	// 最近一次探测结果（供界面与巡检识别真实失联）。
	LastProbe *ProbeView `json:"lastProbe,omitempty"`
}

// ProbeView 是主机最近一次探测结果的视图。
type ProbeView struct {
	At     string `json:"at"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// Summary 是总览页顶部的 KPI。
type Summary struct {
	Total     int     `json:"total"`
	Online    int     `json:"online"`
	Degraded  int     `json:"degraded"`
	Offline   int     `json:"offline"`
	AvgCPUPct float64 `json:"avgCpuPct"`
	AvgMemPct float64 `json:"avgMemPct"`
	Alerting  int     `json:"alerting"`
}

// Overview 是 GET /api/hosts 的完整响应。
type Overview struct {
	Items         []View  `json:"items"`
	Summary       Summary `json:"summary"`
	MetricsSource string  `json:"metricsSource"`
	Cached        bool    `json:"cached"`
}

// TCPResult 是一次端口探活结果。
type TCPResult struct {
	Reachable bool    `json:"reachable"`
	Error     *string `json:"error"`
	Port      int     `json:"port"`
}

// ProbeResult 是「测试连通」的结果。
// RemoteHostname 是关键：它是「我确实连到了这台机器」的证据，
// 只测端口通不通无法排除「IP 填成了另一台机器」。
type ProbeResult struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	IP             string    `json:"ip"`
	SSHPort        TCPResult `json:"sshPort"`
	RemoteHostname *string   `json:"remoteHostname"`
	SSHError       *string   `json:"sshError"`
	ExporterPort   TCPResult `json:"exporterPort"`
	CheckedAt      string    `json:"checkedAt"`
	// 探测到的真实规格（登录成功后直接读远端机器的系统信息），
	// 用来纠正「添加时手填 / 用了默认值」的规格，前端据此提示已同步。
	ActualOS       string `json:"actualOs,omitempty"`
	ActualCPUCores int    `json:"actualCpuCores,omitempty"`
	ActualMemMB    int    `json:"actualMemMb,omitempty"`
}

// ── 输入 ────────────────────────────────────────────────────

// CreateInput 是新增主机的入参（必填项由 handler 校验）。
type CreateInput struct {
	Name         string
	IP           string
	Env          string
	Group        string
	OS           string
	CPUCores     int
	MemMB        int
	AgentVersion string
	Status       string
	SSHUser      string
	SSHPassword  string
	SSHPort      int
}

// UpdateInput 全部用指针：nil 表示「这次不改这个字段」。
type UpdateInput struct {
	Name         *string
	IP           *string
	Env          *string
	Group        *string
	OS           *string
	CPUCores     *int
	MemMB        *int
	AgentVersion *string
	Status       *string
	SSHUser      *string
	SSHPassword  *string
	SSHPort      *int
}

// ── 服务 ────────────────────────────────────────────────────

type Service struct {
	repo    *Repository
	metrics *metrics.Service
	audit   *audit.Repository
	cipher  *cryptox.Cipher
	cfg     config.SSHCredential
	log     *slog.Logger
}

func NewService(
	repo *Repository,
	metricsSvc *metrics.Service,
	auditRepo *audit.Repository,
	cipher *cryptox.Cipher,
	sshDefaults config.SSHCredential,
	log *slog.Logger,
) *Service {
	return &Service{
		repo:    repo,
		metrics: metricsSvc,
		audit:   auditRepo,
		cipher:  cipher,
		cfg:     sshDefaults,
		log:     log,
	}
}

// Overview 返回主机列表与汇总。
func (s *Service) Overview(ctx context.Context, f Filter) (Overview, error) {
	rows, err := s.repo.List(ctx, f)
	if err != nil {
		return Overview{}, err
	}

	// 指标按「全量主机」采集再按过滤结果取用：
	// 只采当前环境会让其它环境的主机长期没有数据，切环境时又要等一轮采集。
	scope, err := s.metricScope(ctx, f, rows)
	if err != nil {
		return Overview{}, err
	}

	snapshot, cached, err := s.metrics.Snapshot(ctx, scope)
	if err != nil {
		// 指标采不到不该让整个列表失败：元数据还在，运维仍需要看到主机清单。
		s.log.Warn("指标快照获取失败，本次返回无指标数据", "error", err)
		snapshot = map[string]ports.HostMetrics{}
	}

	items := make([]View, 0, len(rows))
	for _, row := range rows {
		metric, ok := snapshot[row.Name]
		if ok {
			items = append(items, s.toView(row, &metric))
		} else {
			items = append(items, s.toView(row, nil))
		}
	}

	return Overview{
		Items:         items,
		Summary:       summarize(items),
		MetricsSource: s.metrics.Source(),
		Cached:        cached,
	}, nil
}

// OverviewCached 与 Overview 相同，但只使用未过期的指标缓存，绝不触发 SSH 采集。
//
// 对话助手、脚本这类「不能等几秒到几十秒」的调用方走这里：
// 清单与状态来自数据库，CPU/内存有缓存就带上，没有就留空。
func (s *Service) OverviewCached(ctx context.Context, f Filter) (Overview, error) {
	rows, err := s.repo.List(ctx, f)
	if err != nil {
		return Overview{}, err
	}
	snapshot, _ := s.metrics.Cached()

	items := make([]View, 0, len(rows))
	for _, row := range rows {
		if metric, ok := snapshot[row.Name]; ok {
			items = append(items, s.toView(row, &metric))
			continue
		}
		items = append(items, s.toView(row, nil))
	}

	return Overview{
		Items:         items,
		Summary:       summarize(items),
		MetricsSource: s.metrics.Source(),
		Cached:        true,
	}, nil
}

func (s *Service) Detail(ctx context.Context, id string) (View, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return View{}, err
	}
	if row == nil {
		return View{}, apperr.NotFound("主机")
	}

	snapshot, _, err := s.metrics.Snapshot(ctx, []ports.HostRef{s.toRef(*row)})
	if err != nil {
		s.log.Warn("单台主机指标获取失败", "host", row.Name, "error", err)
	}
	if metric, ok := snapshot[row.Name]; ok {
		return s.toView(*row, &metric), nil
	}
	return s.toView(*row, nil), nil
}

// Create 纳管一台主机。名称是幂等键，IP 冲突时拒绝。
func (s *Service) Create(ctx context.Context, in CreateInput, actor identity.User) (View, error) {
	name := normalizeName(in.Name)
	ip := strings.TrimSpace(in.IP)

	existing, err := s.repo.FindByName(ctx, name)
	if err != nil {
		return View{}, err
	}
	if existing != nil {
		return View{}, apperr.Conflict(fmt.Sprintf("主机名 %s 已存在", name))
	}

	sameIP, err := s.repo.FindByIP(ctx, ip)
	if err != nil {
		return View{}, err
	}
	if sameIP != nil {
		return View{}, apperr.Conflict(fmt.Sprintf("IP %s 已被主机 %s 占用", ip, sameIP.Name))
	}

	encrypted, err := s.cipher.Encrypt(in.SSHPassword)
	if err != nil {
		return View{}, apperr.Internal("加密 SSH 凭据失败", err)
	}

	row := Row{
		ID:           uuid.NewString(),
		Name:         name,
		IP:           ip,
		Env:          in.Env,
		GroupName:    fallback(strings.TrimSpace(in.Group), "default"),
		OS:           fallback(in.OS, "CentOS 7.9"),
		CPUCores:     defaultInt(in.CPUCores, 4),
		MemMB:        defaultInt(in.MemMB, 8192),
		Status:       fallback(in.Status, "online"),
		AgentVersion: fallback(in.AgentVersion, "node_exporter 1.7.0"),
		SSHUser:      strings.TrimSpace(in.SSHUser),
		SSHPassword:  encrypted,
		SSHPort:      in.SSHPort,
		CreatedAt:    clock.Now(),
	}
	if err := s.repo.Insert(ctx, row); err != nil {
		return View{}, err
	}

	// 新主机必须让缓存失效，否则最长要等一个 TTL 周期才会出现指标。
	s.metrics.Invalidate()

	s.record(ctx, actor, "host.create", row.ID,
		fmt.Sprintf("%s (%s) 加入 %s/%s", row.Name, row.IP, row.Env, row.GroupName))
	s.log.Info("主机已纳管", "hostId", row.ID, "name", row.Name, "ip", row.IP, "actor", actor.ID)

	return s.Detail(ctx, row.ID)
}

// Update 部分更新主机。只有真正变化的字段才写库并记审计，
// 避免「点了保存但什么都没改」也刷一条审计噪音。
func (s *Service) Update(ctx context.Context, id string, in UpdateInput, actor identity.User) (View, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return View{}, err
	}
	if row == nil {
		return View{}, apperr.NotFound("主机")
	}

	patch := Patch{}
	var changes []string

	if in.Name != nil {
		name := normalizeName(*in.Name)
		if name != row.Name {
			conflict, err := s.repo.FindByName(ctx, name)
			if err != nil {
				return View{}, err
			}
			if conflict != nil && conflict.ID != id {
				return View{}, apperr.Conflict(fmt.Sprintf("主机名 %s 已存在", name))
			}
			patch.Name = &name
			changes = append(changes, fmt.Sprintf("名称 %s → %s", row.Name, name))
		}
	}

	if in.IP != nil {
		ip := strings.TrimSpace(*in.IP)
		if ip != row.IP {
			conflict, err := s.repo.FindByIP(ctx, ip)
			if err != nil {
				return View{}, err
			}
			if conflict != nil && conflict.ID != id {
				return View{}, apperr.Conflict(fmt.Sprintf("IP %s 已被主机 %s 占用", ip, conflict.Name))
			}
			patch.IP = &ip
			changes = append(changes, fmt.Sprintf("IP %s → %s", row.IP, ip))
		}
	}

	if in.Env != nil && *in.Env != row.Env {
		patch.Env = in.Env
		changes = append(changes, fmt.Sprintf("环境 %s → %s", row.Env, *in.Env))
	}
	if in.Group != nil {
		group := strings.TrimSpace(*in.Group)
		if group != row.GroupName {
			patch.GroupName = &group
			changes = append(changes, fmt.Sprintf("分组 %s → %s", row.GroupName, group))
		}
	}
	if in.OS != nil {
		v := strings.TrimSpace(*in.OS)
		if v != row.OS {
			patch.OS = &v
			changes = append(changes, fmt.Sprintf("系统 %s → %s", row.OS, v))
		}
	}
	if in.CPUCores != nil && *in.CPUCores != row.CPUCores {
		patch.CPUCores = in.CPUCores
		changes = append(changes, fmt.Sprintf("CPU %d → %d", row.CPUCores, *in.CPUCores))
	}
	if in.MemMB != nil && *in.MemMB != row.MemMB {
		patch.MemMB = in.MemMB
		changes = append(changes, fmt.Sprintf("内存 %dMB → %dMB", row.MemMB, *in.MemMB))
	}
	if in.AgentVersion != nil {
		v := strings.TrimSpace(*in.AgentVersion)
		if v != row.AgentVersion {
			patch.AgentVersion = &v
			changes = append(changes, fmt.Sprintf("采集组件 %s → %s", row.AgentVersion, v))
		}
	}
	if in.Status != nil && *in.Status != row.Status {
		patch.Status = in.Status
		changes = append(changes, fmt.Sprintf("状态 %s → %s", row.Status, *in.Status))
	}

	// SSH 凭据：用户/端口空串表示「回退全局」；密码只在明确传非空值时更新。
	if in.SSHUser != nil {
		v := strings.TrimSpace(*in.SSHUser)
		if v != row.SSHUser {
			patch.SSHUser = &v
			changes = append(changes, fmt.Sprintf("SSH 用户 %s → %s", orGlobal(row.SSHUser), orGlobal(v)))
		}
	}
	if in.SSHPort != nil && *in.SSHPort != row.SSHPort {
		patch.SSHPort = in.SSHPort
		changes = append(changes, fmt.Sprintf("SSH 端口 %d → %d", row.SSHPort, *in.SSHPort))
	}
	if in.SSHPassword != nil && *in.SSHPassword != "" {
		encrypted, err := s.cipher.Encrypt(*in.SSHPassword)
		if err != nil {
			return View{}, apperr.Internal("加密 SSH 凭据失败", err)
		}
		patch.SSHPassword = &encrypted
		// 审计里绝不写密码本身，只写「已更新」。
		changes = append(changes, "SSH 密码 已更新")
	}

	if len(changes) == 0 {
		return s.Detail(ctx, id)
	}

	if err := s.repo.Update(ctx, id, patch); err != nil {
		return View{}, err
	}
	s.metrics.Invalidate()
	s.record(ctx, actor, "host.update", id, strings.Join(changes, "; "))
	s.log.Info("主机已更新", "hostId", id, "changes", changes, "actor", actor.ID)

	return s.Detail(ctx, id)
}

// Remove 只摘除元数据，不会动真实机器；历史发布记录保留。
func (s *Service) Remove(ctx context.Context, id string, actor identity.User) error {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if row == nil {
		return apperr.NotFound("主机")
	}

	if err := s.repo.Delete(ctx, id); err != nil {
		return err
	}
	s.metrics.Invalidate()
	s.record(ctx, actor, "host.delete", id,
		fmt.Sprintf("%s (%s) 从 %s/%s 摘除", row.Name, row.IP, row.Env, row.GroupName))
	s.log.Info("主机已摘除", "hostId", id, "name", row.Name, "actor", actor.ID)
	return nil
}

func (s *Service) Groups(ctx context.Context) ([]string, error) { return s.repo.ListGroups(ctx) }

// HostKey 查询主机当前已信任的 SSH 指纹；未登记或未开启 TOFU 时返回 nil。
func (s *Service) HostKey(ctx context.Context, id string) (*connectivity.KnownHost, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, apperr.NotFound("主机")
	}
	store := connectivity.HostKeys()
	if store == nil {
		return nil, nil
	}
	port := row.SSHPort
	if port <= 0 {
		port = s.cfg.Port
	}
	addr := net.JoinHostPort(row.IP, strconv.Itoa(port))
	known, ok, err := store.Lookup(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("查询主机指纹失败: %w", err)
	}
	if !ok {
		return nil, nil
	}
	return &known, nil
}

// ResetHostKey 清除主机的已信任 SSH 指纹，下一次连接重新走 TOFU 登记。
// 主机重装或 IP 复用后由管理员调用，操作会写入审计日志。
func (s *Service) ResetHostKey(ctx context.Context, id string, actor identity.User) error {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if row == nil {
		return apperr.NotFound("主机")
	}
	store := connectivity.HostKeys()
	if store == nil {
		return nil
	}
	port := row.SSHPort
	if port <= 0 {
		port = s.cfg.Port
	}
	addr := net.JoinHostPort(row.IP, strconv.Itoa(port))
	if err := store.Forget(ctx, addr); err != nil {
		return fmt.Errorf("重置主机指纹失败: %w", err)
	}
	s.record(ctx, actor, "host.reset_host_key", id,
		fmt.Sprintf("重置主机 %s (%s) 的 SSH 指纹记录", row.Name, addr))
	s.log.Info("已重置主机 SSH 指纹", "hostId", id, "address", addr, "actor", actor.ID)
	return nil
}

// Probe 探测连通性：SSH 端口 + exporter 端口，SSH 可达时再回读 hostname。
func (s *Service) Probe(ctx context.Context, id string) (ProbeResult, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return ProbeResult{}, err
	}
	if row == nil {
		return ProbeResult{}, apperr.NotFound("主机")
	}

	creds, credErr := s.credentials(*row)
	sshPort := s.cfg.Port
	if creds.Port > 0 {
		sshPort = creds.Port
	}

	sshProbe := probePort(ctx, row.IP, sshPort)
	exporterProbe := probePort(ctx, row.IP, 9100)

	result := ProbeResult{
		ID:           row.ID,
		Name:         row.Name,
		IP:           row.IP,
		SSHPort:      sshProbe,
		ExporterPort: exporterProbe,
		CheckedAt:    clock.Now(),
	}

	// 回写探测结果，让巡检引擎能感知「SSH 其实已失联」的主机。
	// 判定顺序与前端展示一致：SSH 端口不可达 / 凭据错误 / 命令执行失败都算 failed。
	probeStatus, probeErr := "ok", ""
	if !sshProbe.Reachable {
		probeStatus = "failed"
		if sshProbe.Error != nil {
			probeErr = *sshProbe.Error
		} else {
			probeErr = "SSH 端口不可达"
		}
	}
	if probeStatus == "ok" && credErr != nil {
		probeStatus, probeErr = "failed", credErr.Error()
	}
	if probeStatus == "ok" {
		out, execErr := connectivity.Exec(ctx, row.IP, creds, probeFactsScript)
		if execErr != nil {
			probeStatus, probeErr = "failed", execErr.Error()
		} else {
			hostname, osName, cpuCores, memMB := parseFacts(out)
			if hostname != "" {
				result.RemoteHostname = &hostname
			}
			result.ActualOS, result.ActualCPUCores, result.ActualMemMB = osName, cpuCores, memMB
			// 回写真实规格：列表页直接显示数据库值，探测一次就纠正了手填的错值。
			// 回写失败不影响探测结论，只记日志。
			if err := s.repo.UpdateFacts(ctx, row.ID, osName, cpuCores, memMB); err != nil {
				slog.Warn("回写主机实际规格失败", "host", row.ID, "err", err)
			}
		}
	}
	_ = s.repo.UpdateProbeStatus(ctx, row.ID, clock.Now(), probeStatus, probeErr)

	if probeStatus != "ok" {
		msg := probeErr
		result.SSHError = &msg
		return result, nil
	}

	return result, nil
}

// probeFactsScript 在远端一次性取回「这台机器到底是什么」：
// 主机名、发行版、CPU 核数、物理内存。
//
// 直接用 /etc/os-release 与 /proc，不依赖 lsb_release / hostnamectl 是否存在，
// 也不假设发行版是 Ubuntu——国产化环境（openEuler、麒麟等）同样适用。
// 每行都用 KEY=VALUE 输出，缺少某一项不影响其它项解析。
const probeFactsScript = `echo "HOST=$(hostname 2>/dev/null)"
if [ -r /etc/os-release ]; then . /etc/os-release 2>/dev/null; echo "OS=${PRETTY_NAME:-$NAME}"; fi
echo "CPU=$(nproc 2>/dev/null || getconf _NPROCESSORS_ONLN 2>/dev/null || echo 0)"
awk '/^MemTotal:/{printf "MEM=%d\n", $2/1024}' /proc/meminfo 2>/dev/null`

// parseFacts 解析 probeFactsScript 的输出。
// 缺失或非法的字段返回零值，由调用方决定是否回写（零值一律不覆盖已有数据）。
func parseFacts(out string) (hostname, osName string, cpuCores, memMB int) {
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		switch key {
		case "HOST":
			hostname = value
		case "OS":
			osName = value
		case "CPU":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				cpuCores = n
			}
		case "MEM":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				memMB = n
			}
		}
	}
	return hostname, osName, cpuCores, memMB
}

// TerminalTarget 是终端连接需要的目标信息。
type TerminalTarget struct {
	ID   string
	Name string
	IP   string
}

// SSHCredentials 是终端模块需要的连接参数（含明文密码，只在内存中用）。
// 密码来自加密列，这里解密后仅用于建立 SSH 连接，不会出现在任何响应里。
func (s *Service) SSHCredentials(ctx context.Context, id string) (connectivity.Credentials, TerminalTarget, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return connectivity.Credentials{}, TerminalTarget{}, err
	}
	if row == nil {
		return connectivity.Credentials{}, TerminalTarget{}, apperr.NotFound("主机")
	}
	creds, err := s.credentials(*row)
	if err != nil {
		return connectivity.Credentials{}, TerminalTarget{}, err
	}
	return creds, TerminalTarget{ID: row.ID, Name: row.Name, IP: row.IP}, nil
}

// DeployHost 给发布流水线提供一台纳管主机的连接参数。
// 与 SSHCredentials 共用同一套解密逻辑，避免「终端能连、发布连不上」的凭据漂移。
// 支持按 ID、主机名或 IP 解析，方便流水线 YAML / 表单用可读名称引用主机。
func (s *Service) DeployHost(ctx context.Context, idOrName string) (string, string, connectivity.Credentials, error) {
	row, err := s.findByRef(ctx, idOrName)
	if err != nil {
		return "", "", connectivity.Credentials{}, err
	}
	creds, err := s.credentials(*row)
	if err != nil {
		return "", "", connectivity.Credentials{}, err
	}
	return row.Name, row.IP, creds, nil
}

// findByRef 按 ID → 名称 → IP 依次解析主机。
func (s *Service) findByRef(ctx context.Context, ref string) (*Row, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, apperr.NotFound("主机")
	}
	if row, err := s.repo.FindByID(ctx, ref); err != nil {
		return nil, err
	} else if row != nil {
		return row, nil
	}
	if row, err := s.repo.FindByName(ctx, ref); err != nil {
		return nil, err
	} else if row != nil {
		return row, nil
	}
	if row, err := s.repo.FindByIP(ctx, ref); err != nil {
		return nil, err
	} else if row != nil {
		return row, nil
	}
	return nil, apperr.NotFound("主机 " + ref)
}

// HostsByGroup 返回某个主机组内全部可连接主机（含解密凭据），供配置下发 SSH 直连使用。
func (s *Service) HostsByGroup(ctx context.Context, group string) ([]connectivity.Host, error) {
	rows, err := s.repo.ListByGroup(ctx, group)
	if err != nil {
		return nil, err
	}
	out := make([]connectivity.Host, 0, len(rows))
	for _, row := range rows {
		creds, err := s.credentials(row)
		if err != nil {
			// 单台主机凭据缺失不阻断整组下发，但明确报出来让调用方知道漏了哪台。
			s.log.Warn("主机凭据缺失，跳过下发", "host", row.Name, "error", err)
			continue
		}
		out = append(out, connectivity.Host{Name: row.Name, IP: row.IP, Cred: creds})
	}
	return out, nil
}

// EncryptLegacyCredentials 在启动时把历史明文密码就地加密。
//
// 幂等：已经带 enc:v1: 前缀的行会被跳过，可以每次启动都跑。
// 不做这件事的话，「升级到 Go 版」之后旧数据仍然是明文躺在库里。
func (s *Service) EncryptLegacyCredentials(ctx context.Context, old ...*cryptox.Cipher) (int, error) {
	rows, err := s.repo.AllForCredentialMigration(ctx)
	if err != nil {
		return 0, err
	}

	migrated := 0
	for _, row := range rows {
		plain := row.SSHPassword
		if cryptox.IsEncrypted(plain) {
			if _, err := s.cipher.Decrypt(plain); err == nil {
				continue
			}
			if len(old) == 0 || old[0] == nil {
				s.log.Warn("SSH 凭据无法解密，请在主机管理更新或配置历史密钥", "host", row.Name)
				continue
			}
			prev, e := old[0].Decrypt(plain)
			if e != nil || prev == "" || cryptox.IsEncrypted(prev) {
				s.log.Warn("原密钥无法解密，未改动 SSH 凭据", "host", row.Name)
				continue
			}
			plain = prev
		}
		encrypted, err := s.cipher.Encrypt(plain)
		if err != nil {
			return migrated, fmt.Errorf("加密主机 %s 的凭据失败: %w", row.Name, err)
		}
		if err := s.repo.UpdateEncryptedPassword(ctx, row.ID, row.SSHPassword, encrypted); err != nil {
			return migrated, err
		}
		migrated++
	}
	return migrated, nil
}

// ── 内部 ────────────────────────────────────────────────────

// credentials 解析出实际可用的 SSH 连接参数。
// 规则与 metrics 侧完全一致：主机级优先，未配置的字段回退全局。
func (s *Service) credentials(row Row) (connectivity.Credentials, error) {
	creds := connectivity.Credentials{
		User:    s.cfg.User,
		Port:    s.cfg.Port,
		KeyPath: s.cfg.KeyPath,
		Timeout: s.cfg.Timeout,
	}

	if row.SSHUser != "" {
		creds.User = row.SSHUser
	}
	if row.SSHPort > 0 {
		creds.Port = row.SSHPort
	}

	if row.SSHPassword != "" {
		plain, err := s.cipher.Decrypt(row.SSHPassword)
		if err != nil {
			return creds, err
		}
		creds.Password = plain
	} else if s.cfg.Password != "" {
		creds.Password = s.cfg.Password
	}

	if creds.Password == "" && creds.KeyPath == "" {
		// 这是「资源前置条件不满足」而不是服务端故障，
		// 必须返回 4xx 并带上可操作的提示，否则前端只能显示「服务器内部错误」。
		return creds, apperr.Conflict(
			fmt.Sprintf("主机 %s 未配置 SSH 密码或私钥，请先在「编辑」里填写连接凭据", row.Name))
	}
	return creds, nil
}

// metricScope 决定这次采哪些主机的指标。
// 传入的是全量列表就直接用，否则补齐成全量——避免按环境过滤时其它环境的主机
// 长期停留在无数据状态。
func (s *Service) metricScope(ctx context.Context, f Filter, rows []Row) ([]ports.HostRef, error) {
	scope := rows
	if f.Env != "" || f.Status != "" || f.Keyword != "" {
		// 有过滤条件时 rows 只是子集，需要补齐；只查采集要用的几列。
		all, err := s.repo.ListScope(ctx)
		if err != nil {
			return nil, err
		}
		scope = all
	}

	refs := make([]ports.HostRef, 0, len(scope))
	for _, row := range scope {
		refs = append(refs, s.toRef(row))
	}
	return refs, nil
}

// toRef 供指标采集使用。密码在这里解密，注意不要把这个结构体打日志。
func (s *Service) toRef(row Row) ports.HostRef {
	ref := ports.HostRef{Name: row.Name, IP: row.IP, SSH: &ports.SSHOverride{
		User: row.SSHUser,
		Port: row.SSHPort,
	}}
	if row.SSHPassword != "" {
		if plain, err := s.cipher.Decrypt(row.SSHPassword); err == nil {
			ref.SSH.Password = plain
		} else {
			s.log.Warn("主机凭据解密失败，将回退全局凭据", "host", row.Name, "error", err)
		}
	}
	return ref
}

func (s *Service) toView(row Row, metric *ports.HostMetrics) View {
	_, credentialErr := s.cipher.Decrypt(row.SSHPassword)
	status := row.Status
	// 最近一次探测失败 → 展示为 offline：数据库里的 status 是纳管时写死的静态值，
	// 不会因为机器实际下线而自动变化，必须用探测结果覆盖，否则界面的绿点永远不红。
	if row.LastProbeStatus == "failed" {
		status = "offline"
	}
	// 线上但压力过高 → 展示为 degraded，便于一眼定位热点机。
	if status == "online" && metric != nil && (metric.CPUPct > 90 || metric.MemPct > 93) {
		status = "degraded"
	}

	sshUser := row.SSHUser
	if sshUser == "" {
		sshUser = s.cfg.User
	}
	sshPort := row.SSHPort
	if sshPort == 0 {
		sshPort = s.cfg.Port
	}

	var lastSeen *string
	if row.LastSeen.Valid && row.LastSeen.String != "" {
		v := row.LastSeen.String
		lastSeen = &v
	} else if metric != nil && metric.CollectedAt != "" {
		// 从未落过 last_seen 但刚采到指标时，用采集时间兜底，
		// 避免出现「有指标但显示从上未上报」的自相矛盾。
		v := metric.CollectedAt
		lastSeen = &v
	}

	view := View{
		ID:           row.ID,
		Name:         row.Name,
		IP:           row.IP,
		Env:          row.Env,
		Group:        row.GroupName,
		OS:           row.OS,
		CPUCores:     row.CPUCores,
		MemMB:        row.MemMB,
		Status:       status,
		AgentVersion: row.AgentVersion,
		SSH: SSHView{
			User:             sshUser,
			HasPassword:      row.SSHPassword != "" || s.cfg.Password != "",
			Port:             sshPort,
			CredentialSource: credentialSource(row), CredentialInvalid: credentialErr != nil,
			UserSet: row.SSHUser != "",
			PortSet: row.SSHPort > 0,
		},
		LastSeen: lastSeen,
		Metrics:  metric,
	}
	if row.LastProbeStatus != "" {
		view.LastProbe = &ProbeView{
			At:     row.LastProbeAt,
			Status: row.LastProbeStatus,
			Error:  row.LastProbeError,
		}
	}
	return view
}

func (s *Service) record(ctx context.Context, actor identity.User, action, targetID, detail string) {
	err := s.audit.Record(ctx, audit.Entry{
		ActorID:    actor.ID,
		ActorName:  actor.Name,
		Action:     action,
		TargetType: "host",
		TargetID:   targetID,
		Detail:     detail,
	})
	if err != nil {
		// 审计失败不回滚业务：主机已经建好了，记不下日志是次要问题，
		// 但要留下错误日志便于排查。
		s.log.Error("写审计失败", "action", action, "targetId", targetID, "error", err)
	}
}

func summarize(items []View) Summary {
	s := Summary{Total: len(items)}
	var cpuSum, memSum float64
	var withMetrics int

	for _, item := range items {
		switch item.Status {
		case "online":
			s.Online++
		case "degraded":
			s.Degraded++
		case "offline":
			s.Offline++
		}
		if item.Metrics == nil {
			continue
		}
		withMetrics++
		cpuSum += item.Metrics.CPUPct
		memSum += item.Metrics.MemPct
		if item.Metrics.CPUPct > 85 || item.Metrics.MemPct > 88 || item.Metrics.DiskPct > 90 {
			s.Alerting++
		}
	}

	if withMetrics > 0 {
		s.AvgCPUPct = round1(cpuSum / float64(withMetrics))
		s.AvgMemPct = round1(memSum / float64(withMetrics))
	}
	return s
}

func probePort(ctx context.Context, ip string, port int) TCPResult {
	address := net.JoinHostPort(ip, strconv.Itoa(port))
	if err := connectivity.ProbeTCP(ctx, address, 3*time.Second); err != nil {
		msg := friendlyProbeError(err)
		return TCPResult{Reachable: false, Error: &msg, Port: port}
	}
	return TCPResult{Reachable: true, Port: port}
}

func friendlyProbeError(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "connection refused"):
		return "端口未开放（连接被拒绝）"
	case strings.Contains(msg, "i/o timeout"), strings.Contains(msg, "deadline exceeded"):
		return "连接超时（检查网络策略或防火墙）"
	case strings.Contains(msg, "no route to host"):
		return "主机不可达（检查 IP 是否正确、是否同网段）"
	default:
		return msg
	}
}

func credentialSource(row Row) string {
	if row.SSHUser != "" || row.SSHPassword != "" || row.SSHPort > 0 {
		return "host"
	}
	return "global"
}

func normalizeName(name string) string {
	// 统一小写：K8s / Ansible 清单里出现同名不同大小写的两条记录是灾难。
	return strings.ToLower(strings.TrimSpace(name))
}

func fallback(value, def string) string {
	if v := strings.TrimSpace(value); v != "" {
		return v
	}
	return def
}

func defaultInt(value, def int) int {
	if value > 0 {
		return value
	}
	return def
}

func orGlobal(v string) string {
	if v == "" {
		return "(全局)"
	}
	return v
}

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10
}

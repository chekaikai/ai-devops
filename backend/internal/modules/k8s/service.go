package k8s

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
)

type ClusterView struct {
	ID               string  `json:"id"`
	Name             string  `json:"name"`
	Description      string  `json:"description"`
	APIServer        string  `json:"apiServer"`
	AuthType         string  `json:"authType"`
	HasCredential    bool    `json:"hasCredential"`
	SkipTLSVerify    bool    `json:"skipTlsVerify"`
	DefaultNamespace string  `json:"defaultNamespace"`
	Enabled          bool    `json:"enabled"`
	LastStatus       string  `json:"lastStatus"`
	LastCheckedAt    *string `json:"lastCheckedAt"`
	LastError        string  `json:"lastError"`
	CreatedAt        string  `json:"createdAt"`
}

type TestResult struct {
	OK        bool   `json:"ok"`
	Message   string `json:"message"`
	Version   string `json:"version"`
	LatencyMS int64  `json:"latencyMs"`
	CheckedAt string `json:"checkedAt"`
}

// ClusterConfigView 是编辑弹窗回显用的配置。
// 只有 admin / operator 能读，且读取会写审计；列表接口仍然不回显任何凭据。
type ClusterConfigView struct {
	ID            string `json:"id"`
	APIServer     string `json:"apiServer"`
	AuthType      string `json:"authType"`
	Kubeconfig    string `json:"kubeconfig"`
	CACert        string `json:"caCert"`
	HasToken      bool   `json:"hasToken"`
	HasKubeconfig bool   `json:"hasKubeconfig"`
}

type ClusterInput struct {
	Name             string
	Description      string
	APIServer        string
	AuthType         string
	Token            string
	Kubeconfig       string
	CACert           string
	SkipTLSVerify    bool
	DefaultNamespace string
	Enabled          bool
}

type Service struct {
	repo   *Repository
	cipher *cryptox.Cipher
	audit  *audit.Repository
	log    *slog.Logger

	// Pod 终端：一次性票据 + 每用户并发上限。
	// 票据在进程内存里，重启即失效，符合「点开即用、60 秒过期」的定位。
	execTickets *execTicketStore
	execMu      sync.Mutex
	execActive  map[string]int

	// CRD 发现结果按集群缓存 60 秒：资源浏览器每点一个类型都会解析 kind，
	// 每次都去列一遍 CRD 会让页面明显变慢。
	kindCacheMu sync.Mutex
	kindCache   map[string]kindCacheEntry

	// 按集群复用 Client：Client 内部持有 http.Transport 连接池，
	// 每次请求新建会让 TLS 握手与连接复用全部失效。
	// 缓存项带指纹，集群配置变更后自动重建。
	clientMu    sync.Mutex
	clientCache map[string]k8sClientEntry
}

func NewService(repo *Repository, cipher *cryptox.Cipher, auditRepo *audit.Repository, log *slog.Logger) *Service {
	return &Service{
		repo: repo, cipher: cipher, audit: auditRepo, log: log,
		execTickets: newExecTicketStore(),
		execActive:  make(map[string]int),
		kindCache:   make(map[string]kindCacheEntry),
		clientCache: make(map[string]k8sClientEntry),
	}
}

// k8sClientFingerprint 只包含决定连接方式的字段，配置未变时直接复用连接池。
type k8sClientFingerprint struct {
	apiServer        string
	authType         string
	token            string
	kubeconfig       string
	caCert           string
	skipTLS          bool
	defaultNamespace string
}

type k8sClientEntry struct {
	fingerprint k8sClientFingerprint
	client      *Client
}

func fingerprintOf(row ClusterRow) k8sClientFingerprint {
	return k8sClientFingerprint{
		apiServer: row.APIServer, authType: row.AuthType,
		token: row.Token, kubeconfig: row.Kubeconfig, caCert: row.CACert,
		skipTLS: row.SkipTLSVerify, defaultNamespace: row.DefaultNamespace,
	}
}

func (s *Service) List(ctx context.Context) ([]ClusterView, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ClusterView, 0, len(rows))
	for _, row := range rows {
		// 早期 kubeconfig 认证的集群没有落 api_server，读取时从 kubeconfig 里解析一次，
		// 列表和详情页就能显示真实地址，而不是“kubeconfig 内置地址”。
		if row.AuthType == "kubeconfig" && strings.TrimSpace(row.APIServer) == "" {
			if text, decErr := s.cipher.Decrypt(row.Kubeconfig); decErr == nil {
				if server, parseErr := kubeconfigServer(text); parseErr == nil && server != "" {
					row.APIServer = server
				}
			}
		}
		out = append(out, toView(row))
	}
	return out, nil
}

func (s *Service) Create(ctx context.Context, in ClusterInput, actor identity.User) (ClusterView, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.APIServer = strings.TrimRight(strings.TrimSpace(in.APIServer), "/")
	in.AuthType = defaultString(in.AuthType, "token")
	if in.Name == "" {
		return ClusterView{}, apperr.Validation("集群名称不能为空", nil)
	}
	if in.AuthType != "token" && in.AuthType != "kubeconfig" {
		return ClusterView{}, apperr.Validation("认证方式只能是 token 或 kubeconfig", nil)
	}
	if in.AuthType == "token" && in.APIServer == "" {
		return ClusterView{}, apperr.Validation("API Server 地址不能为空", nil)
	}
	if in.AuthType == "token" && strings.TrimSpace(in.Token) == "" {
		return ClusterView{}, apperr.Validation("ServiceAccount Token 不能为空", nil)
	}
	if in.AuthType == "kubeconfig" && strings.TrimSpace(in.Kubeconfig) == "" {
		return ClusterView{}, apperr.Validation("kubeconfig 内容不能为空", nil)
	}
	// kubeconfig 自带 server 时以它为准：落库一份 api_server，列表和详情页才有真实地址可显示。
	if in.AuthType == "kubeconfig" {
		if server, parseErr := kubeconfigServer(in.Kubeconfig); parseErr == nil {
			in.APIServer = server
		}
	}

	token, err := s.cipher.Encrypt(in.Token)
	if err != nil {
		return ClusterView{}, apperr.Internal("加密凭据失败", err)
	}
	kubeconfig, err := s.cipher.Encrypt(in.Kubeconfig)
	if err != nil {
		return ClusterView{}, apperr.Internal("加密 kubeconfig 失败", err)
	}
	row := ClusterRow{
		ID: uuid.NewString(), Name: in.Name, Description: strings.TrimSpace(in.Description),
		APIServer: in.APIServer, AuthType: in.AuthType,
		Token: token, Kubeconfig: kubeconfig, CACert: in.CACert,
		SkipTLSVerify: in.SkipTLSVerify, DefaultNamespace: defaultString(in.DefaultNamespace, "default"),
		Enabled: in.Enabled,
	}
	// kubeconfig 里可能自带 server，先做一次解析校验，避免存进去才发现 YAML 不合法。
	client, err := s.client(row)
	if err != nil {
		return ClusterView{}, apperr.Validation("集群配置不合法: "+err.Error(), nil)
	}
	_ = client

	if err := s.repo.Insert(ctx, row); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ClusterView{}, apperr.Conflict("已存在同名集群：" + row.Name)
		}
		return ClusterView{}, err
	}
	s.record(ctx, actor, "k8s.cluster.create", row.ID, row.Name)
	created, _ := s.repo.FindByID(ctx, row.ID)
	if created == nil {
		return ClusterView{}, apperr.Internal("读取新建集群失败", nil)
	}
	return toView(*created), nil
}

func (s *Service) Update(ctx context.Context, id string, in ClusterInput, actor identity.User) (ClusterView, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return ClusterView{}, err
	}
	if row == nil {
		return ClusterView{}, apperr.NotFound("集群")
	}
	row.Name = strings.TrimSpace(in.Name)
	row.Description = strings.TrimSpace(in.Description)
	row.APIServer = strings.TrimRight(strings.TrimSpace(in.APIServer), "/")
	row.AuthType = defaultString(in.AuthType, row.AuthType)
	row.CACert = in.CACert
	row.SkipTLSVerify = in.SkipTLSVerify
	row.DefaultNamespace = defaultString(in.DefaultNamespace, "default")
	row.Enabled = in.Enabled
	// 与 SSH 凭据、集成 Token 保持同一约定：留空即不修改。
	if strings.TrimSpace(in.Token) != "" {
		row.Token, err = s.cipher.Encrypt(in.Token)
		if err != nil {
			return ClusterView{}, apperr.Internal("加密凭据失败", err)
		}
	}
	if strings.TrimSpace(in.Kubeconfig) != "" {
		row.Kubeconfig, err = s.cipher.Encrypt(in.Kubeconfig)
		if err != nil {
			return ClusterView{}, apperr.Internal("加密 kubeconfig 失败", err)
		}
	}
	// kubeconfig 认证的集群以内容里的 server 为准。
	// 没有重新粘贴时，用已保存的 kubeconfig 回填 api_server，兼容早期没存地址的存量数据。
	if row.AuthType == "kubeconfig" {
		source := in.Kubeconfig
		if strings.TrimSpace(source) == "" {
			source, err = s.cipher.Decrypt(row.Kubeconfig)
			if err != nil {
				return ClusterView{}, apperr.Internal("解密 kubeconfig 失败，请重新录入", err)
			}
		}
		if server, parseErr := kubeconfigServer(source); parseErr == nil && server != "" {
			row.APIServer = server
		}
	}
	if _, err := s.client(*row); err != nil {
		return ClusterView{}, apperr.Validation("集群配置不合法: "+err.Error(), nil)
	}
	if err := s.repo.Update(ctx, *row); err != nil {
		return ClusterView{}, err
	}
	s.record(ctx, actor, "k8s.cluster.update", id, row.Name)
	updated, _ := s.repo.FindByID(ctx, id)
	if updated == nil {
		return ClusterView{}, apperr.Internal("读取更新后的集群失败", nil)
	}
	return toView(*updated), nil
}

func (s *Service) Delete(ctx context.Context, id string, actor identity.User) error {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if row == nil {
		return apperr.NotFound("集群")
	}
	if err := s.repo.Delete(ctx, id); err != nil {
		return err
	}
	s.dropClient(id)
	s.record(ctx, actor, "k8s.cluster.delete", id, row.Name)
	return nil
}

func (s *Service) Test(ctx context.Context, id string) (TestResult, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return TestResult{}, err
	}
	if row == nil {
		return TestResult{}, apperr.NotFound("集群")
	}
	start := time.Now()
	result := TestResult{CheckedAt: time.Now().UTC().Format("2006-01-02T15:04:05.000Z")}
	client, err := s.client(*row)
	if err == nil {
		result.Version, err = client.Ping(ctx)
	}
	result.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		_ = s.repo.MarkProbe(ctx, id, "failed", err.Error())
		return TestResult{OK: false, Message: connectHint(err.Error()), LatencyMS: result.LatencyMS, CheckedAt: result.CheckedAt}, nil
	}
	_ = s.repo.MarkProbe(ctx, id, "ok", "")
	result.OK = true
	result.Message = "集群连接正常"
	return result, nil
}

// Config 返回编辑表单需要回显的配置。kubeconfig 是整份长文本，不回显的话
// 用户每次编辑都得重新粘贴；token 仍然只返回「是否已保存」，留空即不修改。
func (s *Service) Config(ctx context.Context, id string, actor identity.User) (ClusterConfigView, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return ClusterConfigView{}, err
	}
	if row == nil {
		return ClusterConfigView{}, apperr.NotFound("集群")
	}
	kubeconfig, err := s.cipher.Decrypt(row.Kubeconfig)
	if err != nil {
		return ClusterConfigView{}, apperr.Internal("解密 kubeconfig 失败，请重新录入", err)
	}
	out := ClusterConfigView{
		ID: row.ID, APIServer: row.APIServer, AuthType: row.AuthType,
		Kubeconfig: kubeconfig, CACert: row.CACert,
		HasToken: row.Token != "", HasKubeconfig: strings.TrimSpace(kubeconfig) != "",
	}
	s.record(ctx, actor, "k8s.cluster.config.read", id, row.Name)
	return out, nil
}

// TestDraft 用表单里还没保存的值试连：不落库、不更新 last_status。
// 已保存的集群在凭据留空时会回退到库里的凭据，这样只改地址/跳过 TLS 也能先测再存。
func (s *Service) TestDraft(ctx context.Context, in ClusterInput, clusterID string) (TestResult, error) {
	effectiveAuth := defaultString(in.AuthType, "token")
	row := ClusterRow{
		AuthType:         effectiveAuth,
		APIServer:        strings.TrimRight(strings.TrimSpace(in.APIServer), "/"),
		Token:            strings.TrimSpace(in.Token),
		Kubeconfig:       in.Kubeconfig,
		CACert:           in.CACert,
		SkipTLSVerify:    in.SkipTLSVerify,
		DefaultNamespace: defaultString(in.DefaultNamespace, "default"),
	}
	if strings.TrimSpace(clusterID) != "" {
		saved, err := s.repo.FindByID(ctx, clusterID)
		if err != nil {
			return TestResult{}, err
		}
		if saved == nil {
			return TestResult{}, apperr.NotFound("集群")
		}
		// 认证方式没变时才回退旧凭据，避免「从 kubeconfig 切到 token」却拿旧 kubeconfig 去连。
		if effectiveAuth == saved.AuthType {
			if row.APIServer == "" {
				row.APIServer = saved.APIServer
			}
			if row.Token == "" {
				if row.Token, err = s.cipher.Decrypt(saved.Token); err != nil {
					return TestResult{}, apperr.Internal("解密集群 Token 失败，请重新录入", err)
				}
			}
			if strings.TrimSpace(row.Kubeconfig) == "" {
				if row.Kubeconfig, err = s.cipher.Decrypt(saved.Kubeconfig); err != nil {
					return TestResult{}, apperr.Internal("解密 kubeconfig 失败，请重新录入", err)
				}
			}
			if row.CACert == "" {
				row.CACert = saved.CACert
			}
		}
	}
	switch effectiveAuth {
	case "token":
		if row.APIServer == "" {
			return TestResult{}, apperr.Validation("API Server 地址不能为空", nil)
		}
		if row.Token == "" {
			return TestResult{}, apperr.Validation("ServiceAccount Token 不能为空", nil)
		}
	case "kubeconfig":
		if strings.TrimSpace(row.Kubeconfig) == "" {
			return TestResult{}, apperr.Validation("kubeconfig 内容不能为空", nil)
		}
	default:
		return TestResult{}, apperr.Validation("认证方式只能是 token 或 kubeconfig", nil)
	}

	start := time.Now()
	result := TestResult{CheckedAt: time.Now().UTC().Format("2006-01-02T15:04:05.000Z")}
	client, err := NewClient(row, row.Token)
	if err == nil {
		result.Version, err = client.Ping(ctx)
	}
	result.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		result.Message = connectHint(err.Error())
		return result, nil
	}
	result.OK = true
	result.Message = "连接正常（配置尚未保存）"
	return result, nil
}

// connectHint 针对容器里连宿主机 K8s 的常见坑，在原始错误后补一句可执行的建议。
func connectHint(message string) string {
	switch {
	case strings.Contains(message, "EOF"),
		strings.Contains(message, "connection reset by peer"),
		strings.Contains(message, "connection refused"):
		return message + "。如果平台运行在容器里，kubeconfig 里的 127.0.0.1、docker.hosts 这类宿主机别名在容器内不可达，请改成容器可达地址（如 https://host.docker.internal:26443）"
	case strings.Contains(message, "x509"), strings.Contains(message, "certificate"):
		return message + "。自签证书可在集群配置里打开「跳过 TLS 校验」，或把 CA 写进 kubeconfig 的 certificate-authority-data"
	case strings.Contains(message, "timeout"), strings.Contains(message, "deadline exceeded"):
		return message + "。请确认 API Server 地址与端口能从平台容器内访问"
	}
	return message
}

// Summary 是一次性拉取的大盘概览，前端集群详情页只要一个请求。
type Summary struct {
	Nodes       []NodeView      `json:"nodes"`
	Namespaces  []NamespaceView `json:"namespaces"`
	Deployments []WorkloadView  `json:"deployments"`
	Pods        []PodView       `json:"pods"`
	Events      []EventView     `json:"events"`
	Warnings    []string        `json:"warnings"`
	GeneratedAt string          `json:"generatedAt"`
}

func (s *Service) Summary(ctx context.Context, id, namespace string) (Summary, error) {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return Summary{}, err
	}
	out := Summary{
		Nodes: []NodeView{}, Namespaces: []NamespaceView{}, Deployments: []WorkloadView{},
		Pods: []PodView{}, Events: []EventView{}, Warnings: []string{},
		GeneratedAt: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	// 每个查询独立容错：RBAC 只给了 namespace 级权限时，
	// 节点列表会 403，但不该让整个集群详情页打不开。
	collect := func(name string, fn func() error) {
		if err := fn(); err != nil {
			out.Warnings = append(out.Warnings, name+"："+err.Error())
		}
	}
	collect("节点", func() (e error) { out.Nodes, e = client.Nodes(ctx); return })
	collect("命名空间", func() (e error) { out.Namespaces, e = client.Namespaces(ctx); return })
	collect("工作负载", func() (e error) { out.Deployments, e = client.Deployments(ctx, namespace); return })
	collect("Pod", func() (e error) { out.Pods, e = client.Pods(ctx, namespace); return })
	collect("事件", func() (e error) { out.Events, e = client.Events(ctx, namespace); return })

	// client 查询失败时会返回 nil slice，赋值后覆盖了上面的空数组；
	// nil slice 会被 JSON 编码成 null，前端在 .length / .map 上会直接崩。
	// 统一归一化为空数组：失败信息只走 warnings，数据结构始终保持可迭代。
	if out.Nodes == nil {
		out.Nodes = []NodeView{}
	}
	if out.Namespaces == nil {
		out.Namespaces = []NamespaceView{}
	}
	if out.Deployments == nil {
		out.Deployments = []WorkloadView{}
	}
	if out.Pods == nil {
		out.Pods = []PodView{}
	}
	if out.Events == nil {
		out.Events = []EventView{}
	}
	return out, nil
}

func (s *Service) Scale(ctx context.Context, id, namespace, name string, replicas int, actor identity.User) error {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return err
	}
	if namespace == "" {
		namespace = client.DefaultNamespace
	}
	if err := client.Scale(ctx, namespace, name, replicas); err != nil {
		return apperr.Upstream("扩缩容失败", err)
	}
	s.record(ctx, actor, "k8s.deployment.scale", fmt.Sprintf("%s/%s", namespace, name),
		fmt.Sprintf("副本数调整为 %d（集群 %s）", replicas, id))
	return nil
}

func (s *Service) Restart(ctx context.Context, id, namespace, name string, actor identity.User) error {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return err
	}
	if namespace == "" {
		namespace = client.DefaultNamespace
	}
	if err := client.Restart(ctx, namespace, name); err != nil {
		return apperr.Upstream("滚动重启失败", err)
	}
	s.record(ctx, actor, "k8s.deployment.restart", fmt.Sprintf("%s/%s", namespace, name), "触发滚动重启")
	return nil
}

// DeploymentYAML 返回 Deployment 的完整 YAML（已去掉 managedFields），供界面查看与复制。
func (s *Service) DeploymentYAML(ctx context.Context, id, namespace, name string) (string, error) {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = client.DefaultNamespace
	}
	if strings.TrimSpace(name) == "" {
		return "", apperr.Validation("Deployment 名称不能为空", nil)
	}
	out, err := client.DeploymentYAML(ctx, namespace, name)
	if err != nil {
		return "", apperr.Upstream("读取 Deployment YAML 失败", err)
	}
	return out, nil
}

// PodLogs 读取 Pod 容器最近 N 行日志。tailLines 在 client 层再次夹取，避免被超大值拖垮 API Server。
func (s *Service) PodLogs(ctx context.Context, id, namespace, pod, container string, tailLines int) (string, error) {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = client.DefaultNamespace
	}
	if strings.TrimSpace(pod) == "" {
		return "", apperr.Validation("Pod 名称不能为空", nil)
	}
	out, err := client.PodLogs(ctx, namespace, pod, container, tailLines)
	if err != nil {
		return "", apperr.Upstream("读取 Pod 日志失败", err)
	}
	return out, nil
}

// DeletePod 删除 Pod；归属 Deployment 的 Pod 会被控制器自动重建，等同于重启单个副本。
func (s *Service) DeletePod(ctx context.Context, id, namespace, pod string, actor identity.User) error {
	client, err := s.clientFor(ctx, id)
	if err != nil {
		return err
	}
	if strings.TrimSpace(namespace) == "" {
		namespace = client.DefaultNamespace
	}
	if strings.TrimSpace(pod) == "" {
		return apperr.Validation("Pod 名称不能为空", nil)
	}
	if err := client.DeletePod(ctx, namespace, pod); err != nil {
		return apperr.Upstream("删除 Pod 失败", err)
	}
	s.record(ctx, actor, "k8s.pod.delete", fmt.Sprintf("%s/%s", namespace, pod), "删除 Pod（集群 "+id+"）")
	return nil
}

// IssueExecTicket 校验集群状态后签发一次性终端票据。
// 真正的 WebSocket 连接走 /api/k8s-terminal，浏览器无法在 WS 握手时携带 Authorization，
// 所以先用普通 HTTP 鉴权换一个 60 秒内有效、只能用一次的 ticket。
func (s *Service) IssueExecTicket(ctx context.Context, id, namespace, pod, container string, actor identity.User) (ExecTicketView, error) {
	pod = strings.TrimSpace(pod)
	if pod == "" {
		return ExecTicketView{}, apperr.Validation("Pod 名称不能为空", nil)
	}
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return ExecTicketView{}, err
	}
	if row == nil {
		return ExecTicketView{}, apperr.NotFound("集群")
	}
	if !row.Enabled {
		return ExecTicketView{}, apperr.StateInvalid(fmt.Sprintf("集群 %q 已停用", row.Name))
	}
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		namespace = defaultString(row.DefaultNamespace, "default")
	}
	container = strings.TrimSpace(container)

	ticket, ttl := s.execTickets.Issue(id, namespace, pod, container, actor)
	view := ExecTicketView{Ticket: ticket, Path: execWSPath, ExpiresInSec: ttl}
	view.Pod.Name, view.Pod.Namespace, view.Pod.Container = pod, namespace, container
	return view, nil
}

// ConsumeExecTicket 校验并作废票据；WebSocket handler 在升级连接后调用。
func (s *Service) ConsumeExecTicket(token string) (ExecTicket, bool) {
	return s.execTickets.Consume(token)
}

// ClientFor 供发布流水线复用集群连接：凭据解密、停用校验都在这里统一完成，
// 返回集群名是为了让发布日志能显示「连的是哪个集群」而不是一串 ID。
func (s *Service) ClientFor(ctx context.Context, id string) (*Client, string, error) {
	row, err := s.findCluster(ctx, id)
	if err != nil {
		return nil, "", err
	}
	if row == nil {
		return nil, "", apperr.NotFound("集群")
	}
	if !row.Enabled {
		return nil, "", apperr.StateInvalid(fmt.Sprintf("集群 %q 已停用", row.Name))
	}
	client, err := s.client(*row)
	if err != nil {
		return nil, "", err
	}
	return client, row.Name, nil
}

// findCluster 按 ID 或集群名称解析集群。流水线步骤（构建/部署）的参数允许
// 直接写集群名，不必让用户去复制 UUID；写入 ID 的历史数据仍然优先按 ID 匹配。
func (s *Service) findCluster(ctx context.Context, idOrName string) (*ClusterRow, error) {
	key := strings.TrimSpace(idOrName)
	if key == "" {
		return nil, nil
	}
	if row, err := s.repo.FindByID(ctx, key); err != nil || row != nil {
		return row, err
	}
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if strings.EqualFold(strings.TrimSpace(rows[i].Name), key) {
			return &rows[i], nil
		}
	}
	return nil, nil
}

// Options 返回创建发布单时可选的命名空间与工作负载。
// 只读、不解密额外内容，失败时把错误原样交给调用方展示。
func (s *Service) Options(ctx context.Context, id string) ([]NamespaceView, []WorkloadView, string, error) {
	client, _, err := s.ClientFor(ctx, id)
	if err != nil {
		return nil, nil, "", err
	}
	namespaces, err := client.Namespaces(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	workloads, err := client.Workloads(ctx, "")
	if err != nil {
		return nil, nil, "", err
	}
	return namespaces, workloads, client.DefaultNamespace, nil
}

func (s *Service) clientFor(ctx context.Context, id string) (*Client, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, apperr.NotFound("集群")
	}
	if !row.Enabled {
		return nil, apperr.StateInvalid(fmt.Sprintf("集群 %q 已停用", row.Name))
	}
	return s.client(*row)
}

func (s *Service) client(row ClusterRow) (*Client, error) {
	fingerprint := fingerprintOf(row)
	if row.ID != "" {
		s.clientMu.Lock()
		entry, ok := s.clientCache[row.ID]
		s.clientMu.Unlock()
		if ok && entry.fingerprint == fingerprint {
			return entry.client, nil
		}
	}

	token, err := s.cipher.Decrypt(row.Token)
	if err != nil {
		return nil, apperr.Internal("解密集群 Token 失败，请重新录入", err)
	}
	kubeconfig, err := s.cipher.Decrypt(row.Kubeconfig)
	if err != nil {
		return nil, apperr.Internal("解密 kubeconfig 失败，请重新录入", err)
	}
	row.Token, row.Kubeconfig = token, kubeconfig
	client, err := NewClient(row, token)
	if err != nil {
		return nil, err
	}
	if row.ID != "" {
		s.clientMu.Lock()
		s.clientCache[row.ID] = k8sClientEntry{fingerprint: fingerprint, client: client}
		s.clientMu.Unlock()
	}
	return client, nil
}

func (s *Service) dropClient(id string) {
	s.clientMu.Lock()
	delete(s.clientCache, id)
	s.clientMu.Unlock()
}

// podExecAudit 描述一次 Pod 终端会话：谁、在哪个集群/命名空间/Pod 上打开的。
func podExecAudit(actor identity.User, clusterID, detail string) audit.Entry {
	return audit.Entry{
		ActorID: actor.ID, ActorName: actor.Name, Action: "k8s.pod.exec",
		TargetType: "k8s", TargetID: clusterID, Detail: detail,
	}
}

func (s *Service) record(ctx context.Context, actor identity.User, action, targetID, detail string) {
	if s.audit == nil {
		return
	}
	_ = s.audit.Record(ctx, audit.Entry{
		ActorID: actor.ID, ActorName: actor.Name, Action: action,
		TargetType: "k8s", TargetID: targetID, Detail: detail,
	})
}

func toView(r ClusterRow) ClusterView {
	return ClusterView{
		ID: r.ID, Name: r.Name, Description: r.Description, APIServer: r.APIServer, AuthType: r.AuthType,
		HasCredential: r.Token != "" || r.Kubeconfig != "",
		SkipTLSVerify: r.SkipTLSVerify, DefaultNamespace: r.DefaultNamespace,
		Enabled: r.Enabled, LastStatus: r.LastStatus, LastCheckedAt: r.LastCheckedAt,
		LastError: r.LastError, CreatedAt: r.CreatedAt,
	}
}

func defaultString(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

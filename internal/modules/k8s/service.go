package k8s

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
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

type ClusterInput struct {
	Name             string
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
}

func NewService(repo *Repository, cipher *cryptox.Cipher, auditRepo *audit.Repository, log *slog.Logger) *Service {
	return &Service{repo: repo, cipher: cipher, audit: auditRepo, log: log}
}

func (s *Service) List(ctx context.Context) ([]ClusterView, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ClusterView, 0, len(rows))
	for _, row := range rows {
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

	token, err := s.cipher.Encrypt(in.Token)
	if err != nil {
		return ClusterView{}, apperr.Internal("加密凭据失败", err)
	}
	kubeconfig, err := s.cipher.Encrypt(in.Kubeconfig)
	if err != nil {
		return ClusterView{}, apperr.Internal("加密 kubeconfig 失败", err)
	}
	row := ClusterRow{
		ID: uuid.NewString(), Name: in.Name, APIServer: in.APIServer, AuthType: in.AuthType,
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
		return TestResult{OK: false, Message: err.Error(), LatencyMS: result.LatencyMS, CheckedAt: result.CheckedAt}, nil
	}
	_ = s.repo.MarkProbe(ctx, id, "ok", "")
	result.OK = true
	result.Message = "集群连接正常"
	return result, nil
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

// ClientFor 供发布流水线复用集群连接：凭据解密、停用校验都在这里统一完成，
// 返回集群名是为了让发布日志能显示「连的是哪个集群」而不是一串 ID。
func (s *Service) ClientFor(ctx context.Context, id string) (*Client, string, error) {
	row, err := s.repo.FindByID(ctx, id)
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
	deployments, err := client.Deployments(ctx, "")
	if err != nil {
		return nil, nil, "", err
	}
	return namespaces, deployments, client.DefaultNamespace, nil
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
	return client, nil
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
		ID: r.ID, Name: r.Name, APIServer: r.APIServer, AuthType: r.AuthType,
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

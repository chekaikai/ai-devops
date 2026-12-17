package k8s

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/pcxx/ops-platform/internal/httpx"
)

// kubeConfig 只保留纳管需要用到的几块：server、CA、token、客户端证书。
type kubeConfig struct {
	Clusters []struct {
		Name    string `yaml:"name"`
		Cluster struct {
			Server                   string `yaml:"server"`
			CertificateAuthorityData string `yaml:"certificate-authority-data"`
			InsecureSkipTLSVerify    bool   `yaml:"insecure-skip-tls-verify"`
		} `yaml:"cluster"`
	} `yaml:"clusters"`
	Users []struct {
		Name string `yaml:"name"`
		User struct {
			Token                 string `yaml:"token"`
			ClientCertificateData string `yaml:"client-certificate-data"`
			ClientKeyData         string `yaml:"client-key-data"`
		} `yaml:"user"`
	} `yaml:"users"`
	CurrentContext string `yaml:"current-context"`
	Contexts       []struct {
		Name    string `yaml:"name"`
		Context struct {
			Cluster string `yaml:"cluster"`
			User    string `yaml:"user"`
		} `yaml:"context"`
	} `yaml:"contexts"`
}

// resolveAuth 把「token 直接填」与「粘贴 kubeconfig」统一成同一个连接参数结构。
func resolveAuth(row ClusterRow, token string) (baseURL, bearer, caPEM, clientCertPEM, clientKeyPEM string, skipTLS bool, err error) {
	baseURL, bearer, caPEM, skipTLS = row.APIServer, token, row.CACert, row.SkipTLSVerify
	if row.AuthType != "kubeconfig" {
		return
	}

	var cfg kubeConfig
	if err = yaml.Unmarshal([]byte(row.Kubeconfig), &cfg); err != nil {
		return "", "", "", "", "", false, fmt.Errorf("kubeconfig 不是合法 YAML: %w", err)
	}
	clusterName, userName := "", ""
	for _, c := range cfg.Contexts {
		if c.Name == cfg.CurrentContext || cfg.CurrentContext == "" {
			clusterName, userName = c.Context.Cluster, c.Context.User
			break
		}
	}
	for _, c := range cfg.Clusters {
		if c.Name == clusterName || clusterName == "" {
			if c.Cluster.Server != "" {
				baseURL = c.Cluster.Server
			}
			if c.Cluster.CertificateAuthorityData != "" {
				raw, decErr := base64.StdEncoding.DecodeString(c.Cluster.CertificateAuthorityData)
				if decErr != nil {
					return "", "", "", "", "", false, fmt.Errorf("kubeconfig 的 CA 证书不是合法 base64: %w", decErr)
				}
				caPEM = string(raw)
			}
			skipTLS = skipTLS || c.Cluster.InsecureSkipTLSVerify
			break
		}
	}
	for _, u := range cfg.Users {
		if u.Name == userName || userName == "" {
			if u.User.Token != "" {
				bearer = u.User.Token
			}
			// 客户端证书认证：cert 与 key 成对出现，解 base64 后交给 httpx 做 mTLS。
			if u.User.ClientCertificateData != "" || u.User.ClientKeyData != "" {
				if u.User.ClientCertificateData == "" || u.User.ClientKeyData == "" {
					return "", "", "", "", "", false, fmt.Errorf("该 kubeconfig 的客户端证书不完整（client-certificate-data 与 client-key-data 必须成对提供）")
				}
				certRaw, decErr := base64.StdEncoding.DecodeString(u.User.ClientCertificateData)
				if decErr != nil {
					return "", "", "", "", "", false, fmt.Errorf("kubeconfig 的客户端证书不是合法 base64: %w", decErr)
				}
				keyRaw, decErr := base64.StdEncoding.DecodeString(u.User.ClientKeyData)
				if decErr != nil {
					return "", "", "", "", "", false, fmt.Errorf("kubeconfig 的客户端私钥不是合法 base64: %w", decErr)
				}
				clientCertPEM, clientKeyPEM = string(certRaw), string(keyRaw)
			}
			break
		}
	}
	if strings.TrimSpace(baseURL) == "" {
		return "", "", "", "", "", false, fmt.Errorf("kubeconfig 里没有找到 API Server 地址")
	}
	if strings.TrimSpace(bearer) == "" && strings.TrimSpace(clientCertPEM) == "" {
		return "", "", "", "", "", false, fmt.Errorf("kubeconfig 里既没有 ServiceAccount Token，也没有客户端证书")
	}
	return
}

// kubeconfigServer 解析当前 context 指向的 API Server 地址。
// 列表页需要展示真实地址，而不是「kubeconfig 内置地址」这种占位文案。
func kubeconfigServer(text string) (string, error) {
	var cfg kubeConfig
	if err := yaml.Unmarshal([]byte(text), &cfg); err != nil {
		return "", fmt.Errorf("kubeconfig 不是合法 YAML: %w", err)
	}
	clusterName := ""
	for _, c := range cfg.Contexts {
		if c.Name == cfg.CurrentContext || cfg.CurrentContext == "" {
			clusterName = c.Context.Cluster
			break
		}
	}
	for _, c := range cfg.Clusters {
		if c.Name == clusterName || clusterName == "" {
			return strings.TrimRight(strings.TrimSpace(c.Cluster.Server), "/"), nil
		}
	}
	return "", nil
}

type Client struct {
	http             *httpx.Client
	DefaultNamespace string

	// 流式日志读取需要重放连接参数，因此保留解析后的认证信息。
	// 仅供 StreamLogs 内部使用，不对外暴露。
	baseURL    string
	bearer     string
	caPEM      string
	clientCert string
	clientKey  string
	skipTLS    bool
}

func NewClient(row ClusterRow, token string) (*Client, error) {
	base, bearer, caPEM, clientCert, clientKey, skipTLS, err := resolveAuth(row, token)
	if err != nil {
		return nil, err
	}
	httpClient, err := httpx.New(base, httpx.Options{
		Timeout:       20 * time.Second,
		InsecureTLS:   skipTLS,
		Bearer:        bearer,
		CACertPEM:     caPEM,
		ClientCertPEM: clientCert,
		ClientKeyPEM:  clientKey,
		MaxBodyBytes:  16 << 20,
		// 被管理的集群永远在内网：即便平台自己配了出网代理，这里也必须直连。
		DisableProxy: true,
	})
	if err != nil {
		return nil, err
	}
	ns := row.DefaultNamespace
	if ns == "" {
		ns = "default"
	}
	return &Client{http: httpClient, DefaultNamespace: ns,
		baseURL: base, bearer: bearer, caPEM: caPEM,
		clientCert: clientCert, clientKey: clientKey, skipTLS: skipTLS}, nil
}

// RawClusterConn 描述一个「不从数据库来」的集群连接参数，
// 用于独立构建集群这类由 .env 直接配置的场景。
// 与 ClusterRow 并存是为了避免把 .env 的明文凭据塞进加密落库的模型里。
type RawClusterConn struct {
	Kubeconfig string // 完整 kubeconfig（YAML），优先使用
	APIServer  string // 直接填 API Server 地址（配合 Token）
	Token      string // ServiceAccount Token
	CACert     string // CA 证书 PEM（可选）
	SkipTLS    bool
	Namespace  string // 默认命名空间，空串用 default
}

// NewClientFromRaw 从裸连接参数构造 Client，供独立构建集群使用。
// 凭据来自 .env 而非加密落库，因此直接透传，不做解密。
func NewClientFromRaw(conn RawClusterConn) (*Client, error) {
	row := ClusterRow{
		AuthType:         "token",
		APIServer:        conn.APIServer,
		Token:            conn.Token,
		CACert:           conn.CACert,
		SkipTLSVerify:    conn.SkipTLS,
		DefaultNamespace: conn.Namespace,
	}
	if strings.TrimSpace(conn.Kubeconfig) != "" {
		row.AuthType = "kubeconfig"
		row.Kubeconfig = conn.Kubeconfig
		row.APIServer = ""
	}
	return NewClient(row, conn.Token)
}

// Ping 用 /version 探活：它对所有认证用户开放，且能顺带把 K8s 版本显示出来。
func (c *Client) Ping(ctx context.Context) (string, error) {
	resp, err := c.http.Get(ctx, "/version")
	if err != nil {
		return "", err
	}
	if resp.Status == 401 || resp.Status == 403 {
		return "", fmt.Errorf("认证失败（HTTP %d）：Token 无效或 RBAC 权限不足，需要能读取 /version 与 nodes", resp.Status)
	}
	if err := resp.EnsureOK("连接 K8s API Server"); err != nil {
		return "", err
	}
	var payload struct {
		GitVersion string `json:"gitVersion"`
		Platform   string `json:"platform"`
	}
	_ = resp.JSON(&payload)
	return fmt.Sprintf("%s (%s)", payload.GitVersion, payload.Platform), nil
}

type NodeView struct {
	Name          string   `json:"name"`
	Status        string   `json:"status"`
	Roles         []string `json:"roles"`
	Version       string   `json:"version"`
	CPU           string   `json:"cpu"`
	Memory        string   `json:"memory"`
	InternalIP    string   `json:"internalIp"`
	Age           string   `json:"age"`
	Unschedulable bool     `json:"unschedulable"`
}

type NamespaceView struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Age    string `json:"age"`
}

type WorkloadView struct {
	Name              string `json:"name"`
	Namespace         string `json:"namespace"`
	Kind              string `json:"kind"`
	Image             string `json:"image"`
	Replicas          int    `json:"replicas"`
	ReadyReplicas     int    `json:"readyReplicas"`
	AvailableReplicas int    `json:"availableReplicas"`
	Status            string `json:"status"`
	Age               string `json:"age"`
}

type PodView struct {
	Name       string   `json:"name"`
	Namespace  string   `json:"namespace"`
	Node       string   `json:"node"`
	Phase      string   `json:"phase"`
	Ready      string   `json:"ready"`
	Restarts   int      `json:"restarts"`
	IP         string   `json:"ip"`
	Age        string   `json:"age"`
	Reason     string   `json:"reason"`
	Containers []string `json:"containers"`
}

type EventView struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Reason    string `json:"reason"`
	Message   string `json:"message"`
	Count     int    `json:"count"`
	LastSeen  string `json:"lastSeen"`
}

func (c *Client) Nodes(ctx context.Context) ([]NodeView, error) {
	resp, err := c.http.Get(ctx, "/api/v1/nodes")
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("读取节点列表"); err != nil {
		return nil, err
	}
	var payload struct {
		Items []struct {
			Metadata struct {
				Name              string            `json:"name"`
				Labels            map[string]string `json:"labels"`
				CreationTimestamp string            `json:"creationTimestamp"`
			} `json:"metadata"`
			Spec struct {
				Unschedulable bool `json:"unschedulable"`
			} `json:"spec"`
			Status struct {
				Addresses []struct {
					Type    string `json:"type"`
					Address string `json:"address"`
				} `json:"addresses"`
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
				Capacity struct {
					CPU    string `json:"cpu"`
					Memory string `json:"memory"`
				} `json:"capacity"`
				NodeInfo struct {
					KubeletVersion string `json:"kubeletVersion"`
				} `json:"nodeInfo"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	out := make([]NodeView, 0, len(payload.Items))
	for _, n := range payload.Items {
		ready := "NotReady"
		for _, cond := range n.Status.Conditions {
			if cond.Type == "Ready" && cond.Status == "True" {
				ready = "Ready"
			}
		}
		ip := ""
		for _, addr := range n.Status.Addresses {
			if addr.Type == "InternalIP" {
				ip = addr.Address
			}
		}
		roles := []string{}
		for k := range n.Metadata.Labels {
			if strings.HasPrefix(k, "node-role.kubernetes.io/") {
				role := strings.TrimPrefix(k, "node-role.kubernetes.io/")
				if role == "" {
					role = "control-plane"
				}
				roles = append(roles, role)
			}
		}
		if len(roles) == 0 {
			roles = append(roles, "worker")
		}
		out = append(out, NodeView{
			Name: n.Metadata.Name, Status: ready, Roles: roles,
			Version: n.Status.NodeInfo.KubeletVersion, CPU: n.Status.Capacity.CPU,
			Memory: n.Status.Capacity.Memory, InternalIP: ip,
			Age: n.Metadata.CreationTimestamp, Unschedulable: n.Spec.Unschedulable,
		})
	}
	return out, nil
}

func (c *Client) Namespaces(ctx context.Context) ([]NamespaceView, error) {
	resp, err := c.http.Get(ctx, "/api/v1/namespaces")
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("读取命名空间"); err != nil {
		return nil, err
	}
	var payload struct {
		Items []struct {
			Metadata struct {
				Name              string `json:"name"`
				CreationTimestamp string `json:"creationTimestamp"`
			} `json:"metadata"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	out := make([]NamespaceView, 0, len(payload.Items))
	for _, n := range payload.Items {
		out = append(out, NamespaceView{Name: n.Metadata.Name, Status: n.Status.Phase, Age: n.Metadata.CreationTimestamp})
	}
	return out, nil
}

func (c *Client) Deployments(ctx context.Context, namespace string) ([]WorkloadView, error) {
	return c.listWorkloads(ctx, namespace, "deployments", "Deployment")
}

func (c *Client) StatefulSets(ctx context.Context, namespace string) ([]WorkloadView, error) {
	return c.listWorkloads(ctx, namespace, "statefulsets", "StatefulSet")
}

// Workloads 返回命名空间内的 Deployment + StatefulSet，供发布表单选择目标。
func (c *Client) Workloads(ctx context.Context, namespace string) ([]WorkloadView, error) {
	deps, err := c.Deployments(ctx, namespace)
	if err != nil {
		return nil, err
	}
	sets, err := c.StatefulSets(ctx, namespace)
	if err != nil {
		return nil, err
	}
	return append(deps, sets...), nil
}

func (c *Client) listWorkloads(ctx context.Context, namespace, segment, kind string) ([]WorkloadView, error) {
	ns := namespace
	if ns == "" || ns == "_all" {
		ns = ""
	}
	path := "/apis/apps/v1/" + segment
	if ns != "" {
		path = "/apis/apps/v1/namespaces/" + url.PathEscape(ns) + "/" + segment
	}
	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("读取 " + kind + " 列表"); err != nil {
		return nil, err
	}
	var payload struct {
		Items []struct {
			Metadata struct {
				Name              string `json:"name"`
				Namespace         string `json:"namespace"`
				CreationTimestamp string `json:"creationTimestamp"`
			} `json:"metadata"`
			Spec struct {
				Replicas int `json:"replicas"`
				Template struct {
					Spec struct {
						Containers []struct {
							Image string `json:"image"`
						} `json:"containers"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
			Status struct {
				Replicas          int `json:"replicas"`
				ReadyReplicas     int `json:"readyReplicas"`
				AvailableReplicas int `json:"availableReplicas"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	out := make([]WorkloadView, 0, len(payload.Items))
	for _, d := range payload.Items {
		image := ""
		if len(d.Spec.Template.Spec.Containers) > 0 {
			image = d.Spec.Template.Spec.Containers[0].Image
		}
		status := "Progressing"
		if d.Spec.Replicas > 0 && d.Status.ReadyReplicas >= d.Spec.Replicas {
			status = "Available"
		} else if d.Status.ReadyReplicas == 0 {
			status = "Unavailable"
		}
		out = append(out, WorkloadView{
			Name: d.Metadata.Name, Namespace: d.Metadata.Namespace, Kind: kind, Image: image,
			Replicas: d.Spec.Replicas, ReadyReplicas: d.Status.ReadyReplicas,
			AvailableReplicas: d.Status.AvailableReplicas, Status: status,
			Age: d.Metadata.CreationTimestamp,
		})
	}
	return out, nil
}

func (c *Client) Pods(ctx context.Context, namespace string) ([]PodView, error) {
	ns := namespace
	if ns == "" || ns == "_all" {
		ns = ""
	}
	path := "/api/v1/pods"
	if ns != "" {
		path = "/api/v1/namespaces/" + url.PathEscape(ns) + "/pods"
	}
	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("读取 Pod 列表"); err != nil {
		return nil, err
	}
	var payload struct {
		Items []struct {
			Metadata struct {
				Name              string `json:"name"`
				Namespace         string `json:"namespace"`
				CreationTimestamp string `json:"creationTimestamp"`
			} `json:"metadata"`
			Spec struct {
				NodeName   string `json:"nodeName"`
				Containers []struct {
					Name string `json:"name"`
				} `json:"containers"`
			} `json:"spec"`
			Status struct {
				Phase             string `json:"phase"`
				PodIP             string `json:"podIP"`
				Reason            string `json:"reason"`
				ContainerStatuses []struct {
					Ready        bool `json:"ready"`
					RestartCount int  `json:"restartCount"`
				} `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	out := make([]PodView, 0, len(payload.Items))
	for _, p := range payload.Items {
		ready, total := 0, len(p.Status.ContainerStatuses)
		restarts := 0
		for _, cs := range p.Status.ContainerStatuses {
			if cs.Ready {
				ready++
			}
			restarts += cs.RestartCount
		}
		containers := make([]string, 0, len(p.Spec.Containers))
		for _, c := range p.Spec.Containers {
			containers = append(containers, c.Name)
		}
		out = append(out, PodView{
			Name: p.Metadata.Name, Namespace: p.Metadata.Namespace, Node: p.Spec.NodeName,
			Phase: p.Status.Phase, Ready: fmt.Sprintf("%d/%d", ready, total),
			Restarts: restarts, IP: p.Status.PodIP, Age: p.Metadata.CreationTimestamp,
			Reason: p.Status.Reason, Containers: containers,
		})
	}
	return out, nil
}

func (c *Client) Events(ctx context.Context, namespace string) ([]EventView, error) {
	ns := namespace
	if ns == "" {
		ns = c.DefaultNamespace
	}
	path := "/api/v1/namespaces/" + url.PathEscape(ns) + "/events?limit=100"
	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("读取集群事件"); err != nil {
		return nil, err
	}
	var payload struct {
		Items []struct {
			Metadata struct {
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			InvolvedObject struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"involvedObject"`
			Type          string `json:"type"`
			Reason        string `json:"reason"`
			Message       string `json:"message"`
			Count         int    `json:"count"`
			LastTimestamp string `json:"lastTimestamp"`
		} `json:"items"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	out := make([]EventView, 0, len(payload.Items))
	for _, e := range payload.Items {
		out = append(out, EventView{
			Namespace: e.Metadata.Namespace, Kind: e.InvolvedObject.Kind,
			Name: e.InvolvedObject.Name, Type: e.Type, Reason: e.Reason,
			Message: e.Message, Count: e.Count, LastSeen: e.LastTimestamp,
		})
	}
	return out, nil
}

// Scale 走 merge patch 改 replicas，是 K8s 官方 kubectl scale 的等价调用。
// ScaleWorkload 按工作负载类型扩缩容（Deployment / StatefulSet 通用）。
// 用 merge patch 直接改 spec.replicas，不依赖 scale 子资源的 RBAC。
func (c *Client) ScaleWorkload(ctx context.Context, kind, namespace, name string, replicas int) error {
	if replicas < 0 || replicas > 200 {
		return fmt.Errorf("副本数必须在 0-200 之间")
	}
	path, err := workloadPath(kind, namespace, name)
	if err != nil {
		return err
	}
	body := map[string]any{"spec": map[string]any{"replicas": replicas}}
	resp, err := c.http.DoWithContentType(ctx, "PATCH", path, body, "application/merge-patch+json")
	if err != nil {
		return err
	}
	if resp.Status == 403 {
		return fmt.Errorf("RBAC 权限不足：当前 Token 不能 patch %s 的副本数", workloadKindLabel(kind))
	}
	if err := resp.EnsureOK("调整副本数"); err != nil {
		return err
	}
	return nil
}

func (c *Client) Scale(ctx context.Context, namespace, name string, replicas int) error {
	if replicas < 0 || replicas > 200 {
		return fmt.Errorf("副本数必须在 0-200 之间")
	}
	path := "/apis/apps/v1/namespaces/" + url.PathEscape(namespace) + "/deployments/" + url.PathEscape(name)
	body := map[string]any{"spec": map[string]any{"replicas": replicas}}
	resp, err := c.http.DoWithContentType(ctx, "PATCH", path, body, "application/merge-patch+json")
	if err != nil {
		return err
	}
	if resp.Status == 403 {
		return fmt.Errorf("RBAC 权限不足：当前 Token 不能 patch deployments/scale")
	}
	return resp.EnsureOK("调整副本数")
}

// RolloutStatus 是发布流水线判断「新版本是否已经接管流量」的依据。
// 比只看 readyReplicas 更严格：还要确认控制器已观察到这次变更（observedGeneration）。
type RolloutStatus struct {
	UID            string
	ActualReplicas int
	ContainerIndex int
	Generation     int `json:"generation"`
	// SpecReplicas 是 spec.replicas（期望副本数），用来识别「被缩到 0 的服务」。
	SpecReplicas       int      `json:"specReplicas"`
	ObservedGeneration int      `json:"observedGeneration"`
	Replicas           int      `json:"replicas"`
	UpdatedReplicas    int      `json:"updatedReplicas"`
	ReadyReplicas      int      `json:"readyReplicas"`
	AvailableReplicas  int      `json:"availableReplicas"`
	Image              string   `json:"image"`
	Container          string   `json:"container"`
	Conditions         []string `json:"conditions"`
}

func deploymentPath(namespace, name string) string {
	return "/apis/apps/v1/namespaces/" + url.PathEscape(namespace) + "/deployments/" + url.PathEscape(name)
}

// workloadKind 把前端/历史数据里的类型统一成 API 路径段。
// 空串按 Deployment 解释，保证老 target_json 仍可发布。
func workloadKind(kind string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "deployment", "deployments":
		return "deployments", nil
	case "statefulset", "statefulsets":
		return "statefulsets", nil
	default:
		return "", fmt.Errorf("未知的工作负载类型 %q（只能是 Deployment / StatefulSet）", kind)
	}
}

func workloadKindLabel(kind string) string {
	segment, err := workloadKind(kind)
	if err == nil && segment == "statefulsets" {
		return "StatefulSet"
	}
	return "Deployment"
}

func workloadPath(kind, namespace, name string) (string, error) {
	segment, err := workloadKind(kind)
	if err != nil {
		return "", err
	}
	return "/apis/apps/v1/namespaces/" + url.PathEscape(namespace) + "/" + segment + "/" + url.PathEscape(name), nil
}

func workloadCollectionPath(kind, namespace string) (string, error) {
	segment, err := workloadKind(kind)
	if err != nil {
		return "", err
	}
	return "/apis/apps/v1/namespaces/" + url.PathEscape(namespace) + "/" + segment, nil
}

var ErrWorkloadMissing = errors.New("工作负载不存在")

// RolloutStatus 读取单个 Deployment / StatefulSet 的实时状态。container 为空时取第一个容器，
// 指定了容器名则只返回该容器的镜像，供多容器工作负载做精确校验。
func (c *Client) RolloutStatus(ctx context.Context, kind, namespace, name, container string) (RolloutStatus, error) {
	path, err := workloadPath(kind, namespace, name)
	if err != nil {
		return RolloutStatus{}, err
	}
	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return RolloutStatus{}, err
	}
	if resp.Status == 404 {
		return RolloutStatus{}, fmt.Errorf("%s %s/%s: %w", workloadKindLabel(kind), namespace, name, ErrWorkloadMissing)
	}
	if err := resp.EnsureOK("读取工作负载状态"); err != nil {
		return RolloutStatus{}, err
	}
	var payload struct {
		Metadata struct {
			UID        string `json:"uid"`
			Generation int    `json:"generation"`
		} `json:"metadata"`
		Spec struct {
			Replicas int `json:"replicas"`
			Template struct {
				Spec struct {
					Containers []struct {
						Name  string `json:"name"`
						Image string `json:"image"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
		Status struct {
			ObservedGeneration int `json:"observedGeneration"`
			Replicas           int `json:"replicas"`
			UpdatedReplicas    int `json:"updatedReplicas"`
			ReadyReplicas      int `json:"readyReplicas"`
			AvailableReplicas  int `json:"availableReplicas"`
			Conditions         []struct {
				Type    string `json:"type"`
				Status  string `json:"status"`
				Reason  string `json:"reason"`
				Message string `json:"message"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if err := resp.JSON(&payload); err != nil {
		return RolloutStatus{}, err
	}
	specReplicas := payload.Spec.Replicas
	image, first := "", ""
	index := -1
	for i, ct := range payload.Spec.Template.Spec.Containers {
		if first == "" {
			first = ct.Name
		}
		if container == "" {
			if image == "" {
				index = i
				image = ct.Image
			}
		} else if ct.Name == container {
			index = i
			image = ct.Image
		}
	}
	conditions := make([]string, 0, len(payload.Status.Conditions))
	for _, cond := range payload.Status.Conditions {
		conditions = append(conditions, fmt.Sprintf("%s=%s(%s) %s", cond.Type, cond.Status, cond.Reason, cond.Message))
	}
	replicas := payload.Spec.Replicas
	if replicas == 0 {
		replicas = payload.Status.Replicas
	}
	return RolloutStatus{
		UID: payload.Metadata.UID, ActualReplicas: payload.Status.Replicas, ContainerIndex: index,
		Generation: payload.Metadata.Generation, ObservedGeneration: payload.Status.ObservedGeneration,
		SpecReplicas: specReplicas,
		Replicas:     replicas, UpdatedReplicas: payload.Status.UpdatedReplicas,
		ReadyReplicas: payload.Status.ReadyReplicas, AvailableReplicas: payload.Status.AvailableReplicas,
		Image: image, Container: first, Conditions: conditions,
	}, nil
}

// PodIssue 描述工作负载里某个未就绪容器的直接原因。
// 发布流水线用它把 CrashLoopBackOff / ImagePullBackOff 这类问题
// 直接写进发布日志，而不是只重复「就绪 0/1」。
type PodIssue struct {
	Pod        string   `json:"pod"`
	Container  string   `json:"container"`
	Phase      string   `json:"phase"`
	Reason     string   `json:"reason"`
	Message    string   `json:"message"`
	Restarts   int      `json:"restarts"`
	LastReason string   `json:"lastReason"`
	ExitCode   int      `json:"exitCode"`
	Logs       []string `json:"logs"`
}

// WorkloadDiagnosis 是 rollout 卡住时能给用户看的最小诊断集合。
type WorkloadDiagnosis struct {
	Issues []PodIssue `json:"issues"`
	Events []string   `json:"events"`
}

// Empty 表示暂时没有可解释的异常（Pod 可能还在调度/拉镜像）。
func (d WorkloadDiagnosis) Empty() bool { return len(d.Issues) == 0 && len(d.Events) == 0 }

type podContainerState struct {
	Waiting *struct {
		Reason  string `json:"reason"`
		Message string `json:"message"`
	} `json:"waiting"`
	Terminated *struct {
		Reason   string `json:"reason"`
		Message  string `json:"message"`
		ExitCode int    `json:"exitCode"`
	} `json:"terminated"`
}

type podContainerStatus struct {
	Name         string            `json:"name"`
	Ready        bool              `json:"ready"`
	RestartCount int               `json:"restartCount"`
	State        podContainerState `json:"state"`
	LastState    podContainerState `json:"lastState"`
}

type podCondition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

func crashLikeReason(reason string) bool {
	switch reason {
	case "CrashLoopBackOff", "Error", "RunContainerError", "CreateContainerError",
		"ContainerCannotRun", "OOMKilled", "StartError":
		return true
	}
	return false
}

// DiagnoseWorkload 读取工作负载下未就绪 Pod 的容器状态、Warning 事件和崩溃前日志。
// 只做只读查询，任何一项失败都不阻断发布主流程。
func (c *Client) DiagnoseWorkload(ctx context.Context, kind, namespace, name string) (WorkloadDiagnosis, error) {
	var out WorkloadDiagnosis
	ns := strings.TrimSpace(namespace)
	if ns == "" {
		ns = "default"
	}
	path, err := workloadPath(kind, ns, name)
	if err != nil {
		return out, err
	}
	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return out, err
	}
	if resp.Status == 404 {
		return out, fmt.Errorf("%s %s/%s 不存在", workloadKindLabel(kind), ns, name)
	}
	if err := resp.EnsureOK("读取工作负载诊断信息"); err != nil {
		return out, err
	}
	var workload struct {
		Spec struct {
			Selector struct {
				MatchLabels map[string]string `json:"matchLabels"`
			} `json:"selector"`
			Template struct {
				Metadata struct {
					Labels map[string]string `json:"labels"`
				} `json:"metadata"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := resp.JSON(&workload); err != nil {
		return out, err
	}
	labels := workload.Spec.Selector.MatchLabels
	if len(labels) == 0 {
		labels = workload.Spec.Template.Metadata.Labels
	}
	params := url.Values{}
	if len(labels) > 0 {
		keys := make([]string, 0, len(labels))
		for k := range labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		pairs := make([]string, 0, len(keys))
		for _, k := range keys {
			pairs = append(pairs, k+"="+labels[k])
		}
		params.Set("labelSelector", strings.Join(pairs, ","))
	}
	podsPath := "/api/v1/namespaces/" + url.PathEscape(ns) + "/pods"
	if encoded := params.Encode(); encoded != "" {
		podsPath += "?" + encoded
	}
	podsResp, err := c.http.Get(ctx, podsPath)
	if err != nil {
		return out, err
	}
	if err := podsResp.EnsureOK("读取工作负载 Pod"); err != nil {
		return out, err
	}
	var pods struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				Phase             string               `json:"phase"`
				Reason            string               `json:"reason"`
				Message           string               `json:"message"`
				Conditions        []podCondition       `json:"conditions"`
				InitStatus        []podContainerStatus `json:"initContainerStatuses"`
				ContainerStatuses []podContainerStatus `json:"containerStatuses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := podsResp.JSON(&pods); err != nil {
		return out, err
	}
	popProblem := func(conds []podCondition) (string, string) {
		for _, cond := range conds {
			if cond.Type == "PodScheduled" && cond.Status == "False" {
				return cond.Reason, cond.Message
			}
		}
		for _, cond := range conds {
			if cond.Status == "False" && (cond.Type == "Ready" || cond.Type == "ContainersReady") {
				return cond.Reason, cond.Message
			}
		}
		return "", ""
	}
	podNames := make(map[string]bool, len(pods.Items))
	for _, p := range pods.Items {
		podNames[p.Metadata.Name] = true
		if p.Status.Phase == "Succeeded" {
			continue
		}
		statuses := append(append([]podContainerStatus{}, p.Status.InitStatus...), p.Status.ContainerStatuses...)
		before := len(out.Issues)
		for _, cs := range statuses {
			if cs.Ready {
				continue
			}
			issue := PodIssue{Pod: p.Metadata.Name, Container: cs.Name, Phase: p.Status.Phase, Restarts: cs.RestartCount}
			if cs.State.Waiting != nil {
				issue.Reason = cs.State.Waiting.Reason
				issue.Message = cs.State.Waiting.Message
			}
			if cs.State.Terminated != nil {
				if issue.Reason == "" {
					issue.Reason = cs.State.Terminated.Reason
					issue.Message = cs.State.Terminated.Message
				}
				issue.LastReason = cs.State.Terminated.Reason
				issue.ExitCode = cs.State.Terminated.ExitCode
			}
			if cs.LastState.Terminated != nil {
				issue.LastReason = cs.LastState.Terminated.Reason
				issue.ExitCode = cs.LastState.Terminated.ExitCode
			}
			if issue.Reason == "" {
				issue.Reason, issue.Message = popProblem(p.Status.Conditions)
			}
			if issue.Reason == "" {
				issue.Reason = p.Status.Reason
				issue.Message = p.Status.Message
			}
			if issue.Reason == "" {
				issue.Reason = p.Status.Phase
			}
			// 崩溃类问题把容器最后几行日志带上，用户不用再切到集群页面排查。
			if len(out.Issues) < 3 && (crashLikeReason(issue.Reason) || crashLikeReason(issue.LastReason)) && cs.Name != "" {
				logCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				text, logErr := c.PodLogsPrevious(logCtx, ns, p.Metadata.Name, cs.Name, 8)
				// kubelet 有时返回 200 但正文是 "unable to retrieve container logs"，
				// 这不算有效日志，退回到当前实例的日志再试一次。
				broken := strings.Contains(text, "unable to retrieve container logs")
				if logErr != nil || strings.TrimSpace(text) == "" || broken {
					text, logErr = c.PodLogs(logCtx, ns, p.Metadata.Name, cs.Name, 8)
				}
				cancel()
				if logErr == nil && !strings.Contains(text, "unable to retrieve container logs") {
					issue.Logs = tailNonEmptyLines(text, 8)
				}
			}
			out.Issues = append(out.Issues, issue)
		}
		// 只有 Pending、没有任何容器状态时，通常是调度/配额问题。
		if before == len(out.Issues) && p.Status.Phase != "Running" {
			reason, message := popProblem(p.Status.Conditions)
			if reason == "" {
				reason, message = p.Status.Reason, p.Status.Message
			}
			if reason == "" {
				reason = p.Status.Phase
			}
			out.Issues = append(out.Issues, PodIssue{
				Pod: p.Metadata.Name, Phase: p.Status.Phase, Reason: reason, Message: message,
			})
		}
	}

	// 事件：只看与本次工作负载/Pod 相关的 Warning 或失败类事件。
	known := map[string]bool{
		"BackOff": true, "Failed": true, "FailedScheduling": true, "FailedMount": true,
		"FailedCreate": true, "Unhealthy": true, "ErrImagePull": true, "ImagePullBackOff": true,
	}
	type eventLine struct {
		lastSeen string
		text     string
	}
	var picked []eventLine
	seen := make(map[string]bool)
	if events, eventErr := c.Events(ctx, ns); eventErr == nil {
		for _, e := range events {
			if e.Kind != "Pod" && e.Kind != "ReplicaSet" && e.Kind != "Deployment" && e.Kind != "StatefulSet" {
				continue
			}
			if !podNames[e.Name] && !strings.HasPrefix(e.Name, name+"-") {
				continue
			}
			if e.Type != "Warning" && !known[e.Reason] {
				continue
			}
			key := e.Reason + "|" + e.Message
			if seen[key] || strings.TrimSpace(e.Message) == "" {
				continue
			}
			seen[key] = true
			text := fmt.Sprintf("%s %s", e.Type, e.Reason)
			if e.Count > 1 {
				text += fmt.Sprintf("（%d 次）", e.Count)
			}
			text += "：" + e.Message
			picked = append(picked, eventLine{lastSeen: e.LastSeen, text: text})
		}
	}
	sort.SliceStable(picked, func(i, j int) bool { return picked[i].lastSeen > picked[j].lastSeen })
	for i, e := range picked {
		if i >= 5 {
			break
		}
		out.Events = append(out.Events, e.text)
	}
	return out, nil
}

func tailNonEmptyLines(text string, limit int) []string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]string, 0, limit)
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if len(line) > 300 {
			line = line[:300] + "…"
		}
		out = append([]string{line}, out...)
	}
	return out
}

// SetImage 用 strategic merge patch 改指定容器的镜像，等价于 kubectl set image。
// 未指定容器名时先读取工作负载，避免把镜像写到错误的容器上。
//
// 工作负载不存在时按本次发布参数自动创建（replicas=1，单容器）。
// 若用户在表单里提供了 YAML，则走 ApplyManifest，而不是这里的兜底创建。
func (c *Client) SetImage(ctx context.Context, kind, namespace, name, container, image string) (created bool, err error) {
	namespace = strings.TrimSpace(namespace)
	name = strings.TrimSpace(name)
	container = strings.TrimSpace(container)
	image = strings.TrimSpace(image)
	if image == "" {
		return false, fmt.Errorf("镜像地址不能为空")
	}
	if name == "" {
		return false, fmt.Errorf("工作负载名称不能为空")
	}
	if namespace == "" {
		namespace = "default"
	}
	label := workloadKindLabel(kind)
	path, err := workloadPath(kind, namespace, name)
	if err != nil {
		return false, err
	}

	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return false, err
	}
	switch {
	case resp.Status == 404:
		if container == "" {
			container = defaultContainerName(name)
		}
		created, err := c.createWorkload(ctx, kind, namespace, name, container, image)
		if err != nil {
			return false, fmt.Errorf("%s %s/%s 不存在，自动创建失败：%w", label, namespace, name, err)
		}
		if created {
			return true, nil
		}
		// 409：并发下已被别人创建，继续走更新路径。
	case resp.Status == 403:
		return false, fmt.Errorf("RBAC 权限不足：当前 Token 不能读取工作负载（需要 get 权限）")
	default:
		if err := resp.EnsureOK("读取工作负载"); err != nil {
			return false, err
		}
		if container == "" {
			container, err = firstContainerName(resp)
			if err != nil {
				return false, err
			}
			if container == "" {
				return false, fmt.Errorf("%s %s/%s 中没有容器", label, namespace, name)
			}
		}
	}

	body := map[string]any{
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []map[string]string{{"name": container, "image": image}},
				},
			},
		},
	}
	patchResp, err := c.http.DoWithContentType(ctx, "PATCH", path, body,
		"application/strategic-merge-patch+json")
	if err != nil {
		return false, err
	}
	if patchResp.Status == 403 {
		return false, fmt.Errorf("RBAC 权限不足：当前 Token 不能 patch 工作负载（需要 update 权限）")
	}
	if patchResp.Status == 404 {
		return false, fmt.Errorf("%s %s/%s 不存在", label, namespace, name)
	}
	if err := patchResp.EnsureOK("更新容器镜像"); err != nil {
		return false, err
	}
	return false, nil
}

// createWorkload 创建一个最小可运行的工作负载：单副本、单容器、无 Service。
// StatefulSet 额外写入 serviceName（K8s 必填字段）。已存在（409）时返回 created=false。
func (c *Client) createWorkload(ctx context.Context, kind, namespace, name, container, image string) (bool, error) {
	label := workloadKindLabel(kind)
	labels := map[string]string{
		"app":                          defaultContainerName(name),
		"app.kubernetes.io/managed-by": "ops-platform",
	}
	spec := map[string]any{
		"replicas": 1,
		"selector": map[string]any{"matchLabels": labels},
		"template": map[string]any{
			"metadata": map[string]any{"labels": labels},
			"spec": map[string]any{
				"containers": []map[string]any{{"name": container, "image": image}},
			},
		},
	}
	if workloadKindLabel(kind) == "StatefulSet" {
		spec["serviceName"] = name
	}
	body := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       label,
		"metadata": map[string]any{
			"name":   name,
			"labels": labels,
		},
		"spec": spec,
	}
	collection, err := workloadCollectionPath(kind, namespace)
	if err != nil {
		return false, err
	}
	resp, err := c.http.PostJSON(ctx, collection, body)
	if err != nil {
		return false, err
	}
	if resp.Status == http.StatusConflict {
		return false, nil
	}
	if resp.Status == 403 {
		return false, fmt.Errorf("RBAC 权限不足：当前 Token 不能创建 %s（需要 create 权限）", label)
	}
	if err := resp.EnsureOK("创建 " + label); err != nil {
		return false, err
	}
	return true, nil
}

// decodeManifestDocs 解析 kubectl 风格的「---」多文档 YAML。
// 发布表单现在会同时生成 Deployment 和 Service，单文档解析会直接失败。
func decodeManifestDocs(manifest string) ([]map[string]any, error) {
	dec := yaml.NewDecoder(strings.NewReader(manifest))
	var docs []map[string]any
	for {
		var obj map[string]any
		err := dec.Decode(&obj)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("工作负载 YAML 解析失败：%w", err)
		}
		// 空文档（连续的 ---）跳过，不当作错误。
		if len(obj) == 0 {
			continue
		}
		docs = append(docs, obj)
	}
	if len(docs) == 0 {
		return nil, fmt.Errorf("工作负载 YAML 为空")
	}
	return docs, nil
}

// pickWorkloadDocs 从多文档 YAML 里挑出唯一的 Deployment / StatefulSet，
// 其余文档作为附加资源返回，由 applyExtraManifest 逐个下发。
func pickWorkloadDocs(docs []map[string]any) (map[string]any, []map[string]any, error) {
	var workload map[string]any
	extras := make([]map[string]any, 0, len(docs))
	for _, obj := range docs {
		rawKind, _ := obj["kind"].(string)
		switch strings.ToLower(strings.TrimSpace(rawKind)) {
		case "deployment", "deployments", "statefulset", "statefulsets":
			if workload != nil {
				return nil, nil, fmt.Errorf("工作负载 YAML 中只能定义一个 Deployment / StatefulSet")
			}
			workload = obj
		default:
			extras = append(extras, obj)
		}
	}
	if workload == nil {
		return nil, nil, fmt.Errorf("工作负载 YAML 缺少 kind（只能是 Deployment / StatefulSet）")
	}
	return workload, extras, nil
}

// ApplyManifest 按用户编辑的 YAML 创建 Deployment / StatefulSet，
// 并一并下发同文档里的 Service 等附加资源。
// 容器镜像始终用本次发布算出的 image 覆盖，保证构建产物与运行镜像一致；
// 其余字段（副本数、端口、env、resources、探针等）完全按 YAML 生效。
func (c *Client) ApplyManifest(ctx context.Context, namespace, manifest, image, container string) (bool, error) {
	docs, err := decodeManifestDocs(manifest)
	if err != nil {
		return false, err
	}
	obj, extras, err := pickWorkloadDocs(docs)
	if err != nil {
		return false, err
	}
	// 先校验附加资源的类型，避免工作负载已经创建后才发现 YAML 里有不支持的资源。
	for _, extra := range extras {
		rawKind, _ := extra["kind"].(string)
		if !strings.EqualFold(strings.TrimSpace(rawKind), "Service") {
			return false, fmt.Errorf("发布 YAML 暂不支持 %q，只支持 Deployment / StatefulSet 和 Service", rawKind)
		}
	}
	rawKind, _ := obj["kind"].(string)
	kind, err := workloadKind(rawKind)
	if err != nil {
		return false, err
	}
	label := workloadKindLabel(kind)
	// K8s 的 kind 区分大小写：用户写成 deployment 时在此归一，
	// 避免 API Server 直接返回「no matches for kind」。
	obj["kind"] = label
	if av, _ := obj["apiVersion"].(string); strings.TrimSpace(av) == "" {
		obj["apiVersion"] = "apps/v1"
	}
	metadata, ok := obj["metadata"].(map[string]any)
	if !ok {
		return false, fmt.Errorf("工作负载 YAML 缺少 metadata")
	}
	name, _ := metadata["name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return false, fmt.Errorf("工作负载 YAML 缺少 metadata.name")
	}
	if ns, _ := metadata["namespace"].(string); strings.TrimSpace(ns) == "" {
		metadata["namespace"] = namespace
	}
	if label == "StatefulSet" {
		spec, _ := obj["spec"].(map[string]any)
		if spec == nil {
			spec = map[string]any{}
			obj["spec"] = spec
		}
		if svc, _ := spec["serviceName"].(string); strings.TrimSpace(svc) == "" {
			spec["serviceName"] = name
		}
	}
	if strings.TrimSpace(image) != "" {
		if err := overrideManifestImage(obj, container, image); err != nil {
			return false, err
		}
	}
	collection, err := workloadCollectionPath(kind, namespace)
	if err != nil {
		return false, err
	}
	resp, err := c.http.PostJSON(ctx, collection, obj)
	if err != nil {
		return false, err
	}
	if resp.Status == 403 {
		return false, fmt.Errorf("RBAC 权限不足：当前 Token 不能创建 %s（需要 create 权限）", label)
	}
	created := true
	if resp.Status == http.StatusConflict {
		// 工作负载在提单后已被别人创建：回退到只更新镜像，避免覆盖对方的配置。
		var err error
		created, err = c.SetImage(ctx, kind, namespace, name, container, image)
		if err != nil {
			return created, err
		}
	} else if err := resp.EnsureOK("创建工作负载"); err != nil {
		return false, err
	}
	// 工作负载已就位后再应用 Service 等附加资源，避免 Service 先于后端 Pod 出现。
	for _, extra := range extras {
		if err := c.applyExtraManifest(ctx, namespace, extra); err != nil {
			return created, err
		}
	}
	return created, nil
}

// applyExtraManifest 下发发布 YAML 中的附加资源。
// 目前支持 Service：不存在则创建，已存在则按 YAML 的 spec 合并，
// 这样重复首次发布不会因为 Service 已存在而失败。
func (c *Client) applyExtraManifest(ctx context.Context, namespace string, obj map[string]any) error {
	rawKind, _ := obj["kind"].(string)
	if !strings.EqualFold(strings.TrimSpace(rawKind), "Service") {
		return fmt.Errorf("发布 YAML 暂不支持 %q，只支持 Deployment / StatefulSet 和 Service", rawKind)
	}
	if av, _ := obj["apiVersion"].(string); strings.TrimSpace(av) == "" {
		obj["apiVersion"] = "v1"
	}
	obj["kind"] = "Service"
	metadata, ok := obj["metadata"].(map[string]any)
	if !ok {
		return fmt.Errorf("Service YAML 缺少 metadata")
	}
	name, _ := metadata["name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("Service YAML 缺少 metadata.name")
	}
	if ns, _ := metadata["namespace"].(string); strings.TrimSpace(ns) == "" {
		metadata["namespace"] = namespace
	}
	collection := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/services"
	resp, err := c.http.PostJSON(ctx, collection, obj)
	if err != nil {
		return fmt.Errorf("创建 Service 失败：%w", err)
	}
	if resp.Status == http.StatusConflict {
		// 已存在：只合并 spec，clusterIP / clusterIPs 等不可变字段不会被覆盖。
		patch := map[string]any{"spec": obj["spec"]}
		patched, err := c.http.DoWithContentType(ctx, http.MethodPatch,
			collection+"/"+url.PathEscape(name), patch, "application/strategic-merge-patch+json")
		if err != nil {
			return fmt.Errorf("更新 Service 失败：%w", err)
		}
		return patched.EnsureOK("更新 Service")
	}
	if resp.Status == http.StatusForbidden {
		return fmt.Errorf("RBAC 权限不足：当前 Token 不能创建 Service（需要 create 权限）")
	}
	if err := resp.EnsureOK("创建 Service"); err != nil {
		return err
	}
	return nil
}

// overrideManifestImage 把 YAML 里目标容器的镜像替换成本次发布镜像。
// container 为空时取第一个容器；找不到指定容器时按名称补一个。
func overrideManifestImage(obj map[string]any, container, image string) error {
	spec, _ := obj["spec"].(map[string]any)
	if spec == nil {
		return fmt.Errorf("工作负载 YAML 缺少 spec")
	}
	template, _ := spec["template"].(map[string]any)
	if template == nil {
		return fmt.Errorf("工作负载 YAML 缺少 spec.template")
	}
	podSpec, _ := template["spec"].(map[string]any)
	if podSpec == nil {
		return fmt.Errorf("工作负载 YAML 缺少 spec.template.spec")
	}
	containers, _ := podSpec["containers"].([]any)
	container = strings.TrimSpace(container)
	for _, item := range containers {
		ct, _ := item.(map[string]any)
		if ct == nil {
			continue
		}
		name, _ := ct["name"].(string)
		if container == "" || name == container {
			ct["image"] = image
			return nil
		}
	}
	if len(containers) > 0 {
		if ct, ok := containers[0].(map[string]any); ok {
			ct["image"] = image
			return nil
		}
	}
	return fmt.Errorf("工作负载 YAML 中没有可用的容器")
}

// firstContainerName 从已读取的 Deployment JSON 里取第一个容器名。
func firstContainerName(resp *httpx.Response) (string, error) {
	var payload struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Name string `json:"name"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := resp.JSON(&payload); err != nil {
		return "", err
	}
	for _, ct := range payload.Spec.Template.Spec.Containers {
		if ct.Name != "" {
			return ct.Name, nil
		}
	}
	return "", nil
}

// defaultContainerName 由 Deployment 名推导容器名：K8s 容器名要求 DNS-1123
// 标签格式（小写字母/数字/短横线，最长 63），不合法字符折叠成短横线。
func defaultContainerName(name string) string {
	var b strings.Builder
	lastDash := true
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case !lastDash:
			b.WriteByte('-')
			lastDash = true
		}
		if b.Len() >= 63 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "app"
	}
	return out
}

// Restart 通过改 template annotation 触发滚动重启，效果等同 kubectl rollout restart。
func (c *Client) Restart(ctx context.Context, namespace, name string) error {
	path := "/apis/apps/v1/namespaces/" + url.PathEscape(namespace) + "/deployments/" + url.PathEscape(name)
	body := map[string]any{
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{
					"annotations": map[string]string{
						"devops.pcxx/restartedAt": time.Now().UTC().Format(time.RFC3339),
					},
				},
			},
		},
	}
	resp, err := c.http.DoWithContentType(ctx, "PATCH", path, body, "application/strategic-merge-patch+json")
	if err != nil {
		return err
	}
	if resp.Status == 403 {
		return fmt.Errorf("RBAC 权限不足：当前 Token 不能 patch deployments")
	}
	return resp.EnsureOK("触发滚动重启")
}

// DeploymentYAML 返回 Deployment 的 YAML 文本，供界面查看/复制。
// 去掉 managedFields：它通常占 YAML 一半以上篇幅，对排障没有帮助。
func (c *Client) DeploymentYAML(ctx context.Context, namespace, name string) (string, error) {
	resp, err := c.http.Get(ctx, deploymentPath(namespace, name))
	if err != nil {
		return "", err
	}
	if resp.Status == 404 {
		return "", fmt.Errorf("deployment %s/%s 不存在", namespace, name)
	}
	if err := resp.EnsureOK("读取 Deployment YAML"); err != nil {
		return "", err
	}
	var raw map[string]any
	if err := resp.JSON(&raw); err != nil {
		return "", err
	}
	if meta, ok := raw["metadata"].(map[string]any); ok {
		delete(meta, "managedFields")
	}
	out, err := yaml.Marshal(raw)
	if err != nil {
		return "", fmt.Errorf("序列化 YAML 失败: %w", err)
	}
	return string(out), nil
}

// PodLogs 读取 Pod 最近若干行日志。tailLines 由调用方限制，避免一次拉全量。
func (c *Client) PodLogs(ctx context.Context, namespace, pod, container string, tailLines int) (string, error) {
	return c.podLogs(ctx, namespace, pod, container, tailLines, false)
}

// PodLogsPrevious 读取上一次退出的容器日志，用于 CrashLoopBackOff 排障。
func (c *Client) PodLogsPrevious(ctx context.Context, namespace, pod, container string, tailLines int) (string, error) {
	return c.podLogs(ctx, namespace, pod, container, tailLines, true)
}

func (c *Client) podLogs(ctx context.Context, namespace, pod, container string, tailLines int, previous bool) (string, error) {
	if tailLines <= 0 {
		tailLines = 300
	}
	if tailLines > execMaxTailLine {
		tailLines = execMaxTailLine
	}
	q := url.Values{}
	q.Set("tailLines", strconv.Itoa(tailLines))
	if previous {
		q.Set("previous", "true")
	}
	if strings.TrimSpace(container) != "" {
		q.Set("container", container)
	}
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/pods/" + url.PathEscape(pod) +
		"/log?" + q.Encode()
	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return "", err
	}
	if resp.Status == 400 {
		return "", fmt.Errorf("读取日志失败：请确认 Pod 名称与容器名（多容器 Pod 必须指定容器）")
	}
	if resp.Status == 404 {
		return "", fmt.Errorf("pod %s/%s 不存在", namespace, pod)
	}
	if err := resp.EnsureOK("读取 Pod 日志"); err != nil {
		return "", err
	}
	return string(resp.Body), nil
}

// DeletePod 删除一个 Pod。控制器（Deployment/StatefulSet）通常会立即重建，
// 因此这是「重启单个副本」之外的另一种排障手段。
func (c *Client) DeletePod(ctx context.Context, namespace, pod string) error {
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/pods/" + url.PathEscape(pod)
	resp, err := c.http.Do(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return err
	}
	if resp.Status == 404 {
		return nil // 已经被删除，视为成功。
	}
	if resp.Status == 403 {
		return fmt.Errorf("RBAC 权限不足：当前身份不能删除 pods")
	}
	return resp.EnsureOK("删除 Pod")
}

// ── 平台内构建：创建/跟踪/清理构建 Job ─────────────────────────────

// JobSpec 描述一个平台内构建 Job 的最小结构。
// 用 map 而非强类型 struct：Job 的字段组合随构建方式变化，
// 平台内构建只关心 initContainer(clone) + 主容器(kaniko)。
type Toleration struct {
	Key               string `json:"key,omitempty"`
	Operator          string `json:"operator,omitempty"`
	Value             string `json:"value,omitempty"`
	Effect            string `json:"effect,omitempty"`
	TolerationSeconds *int64 `json:"tolerationSeconds,omitempty"`
}

type JobSpec struct {
	FSGroup                      int64
	NodeSelector                 map[string]string
	Tolerations                  []Toleration
	AutomountServiceAccountToken *bool
	ImagePullSecrets             []string
	Name                         string
	Namespace                    string
	Labels                       map[string]string
	// InitContainers 与 Containers 是完整容器描述（含 image/command/args/env/volumeMounts）。
	InitContainers []map[string]any
	Containers     []map[string]any
	Volumes        []map[string]any
	// ServiceAccount 构建 Pod 使用的 RBAC 身份。
	ServiceAccount string
	// TTLSecondsAfterFinished 构建完成后自动回收。
	TTLSecondsAfterFinished int
	RestartPolicy           string
	// BackoffLimit 是失败后的重试次数；nil 表示沿用 K8s 默认值（6）。
	// 构建 Job 设为 0：同样的源码失败一次就够了，重试只会拖长排障时间。
	ActiveDeadlineSeconds int64
	BackoffLimit          *int
}

// CreateJob 创建一次构建 Job，等价于 kubectl apply 一个 batch/v1 Job。
func (c *Client) CreateJob(ctx context.Context, spec JobSpec) (string, error) {
	namespace := spec.Namespace
	if namespace == "" {
		namespace = c.DefaultNamespace
	}
	restartPolicy := spec.RestartPolicy
	if restartPolicy == "" {
		restartPolicy = "Never"
	}
	ttl := spec.TTLSecondsAfterFinished
	if ttl <= 0 {
		ttl = 600
	}

	job := map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]any{
			"name":   spec.Name,
			"labels": spec.Labels,
		},
		"spec": map[string]any{
			"ttlSecondsAfterFinished": ttl,
			"template": map[string]any{
				"metadata": map[string]any{
					"labels": spec.Labels,
				},
				"spec": map[string]any{
					"restartPolicy":  restartPolicy,
					"initContainers": spec.InitContainers,
					"containers":     spec.Containers,
					"volumes":        spec.Volumes,
				},
			},
		},
	}
	podSpec := job["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	if spec.FSGroup > 0 {
		podSpec["securityContext"] = map[string]any{"fsGroup": spec.FSGroup, "seccompProfile": map[string]string{"type": "RuntimeDefault"}}
	}
	if len(spec.NodeSelector) > 0 {
		podSpec["nodeSelector"] = spec.NodeSelector
	}
	if len(spec.Tolerations) > 0 {
		podSpec["tolerations"] = spec.Tolerations
	}
	if len(spec.ImagePullSecrets) > 0 {
		secrets := make([]map[string]string, 0, len(spec.ImagePullSecrets))
		for _, name := range spec.ImagePullSecrets {
			secrets = append(secrets, map[string]string{"name": name})
		}
		podSpec["imagePullSecrets"] = secrets
	}
	if spec.AutomountServiceAccountToken != nil {
		podSpec["automountServiceAccountToken"] = *spec.AutomountServiceAccountToken
	}
	if spec.ServiceAccount != "" {
		podSpec["serviceAccountName"] = spec.ServiceAccount
	}
	if spec.ActiveDeadlineSeconds > 0 {
		job["spec"].(map[string]any)["activeDeadlineSeconds"] = spec.ActiveDeadlineSeconds
	}
	if spec.BackoffLimit != nil {
		job["spec"].(map[string]any)["backoffLimit"] = *spec.BackoffLimit
	}

	path := "/apis/batch/v1/namespaces/" + url.PathEscape(namespace) + "/jobs"
	resp, err := c.http.DoWithContentType(ctx, "POST", path, job, "application/json")
	if err != nil {
		return "", err
	}
	if resp.Status == 403 {
		return "", fmt.Errorf("RBAC 权限不足：当前 Token 不能创建 Job（需要 create jobs 权限）")
	}
	if resp.Status == 409 {
		return "", fmt.Errorf("job %s 已存在（同名构建可能正在运行）", spec.Name)
	}
	if err := resp.EnsureOK("创建构建 Job"); err != nil {
		return "", err
	}
	var obj struct{ Metadata struct{ UID string } }
	if err := resp.JSON(&obj); err != nil {
		return "", err
	}
	if obj.Metadata.UID == "" {
		return "", fmt.Errorf("创建 Job 未返回 UID")
	}
	return obj.Metadata.UID, nil
}

// JobStatus 返回 Job 是否完成以及成功与否。
type JobStatus struct {
	Active    int
	Succeeded int
	Failed    int
	Complete  bool
	Reason    string
}

func (c *Client) JobStatus(ctx context.Context, namespace, name string) (JobStatus, error) {
	path := "/apis/batch/v1/namespaces/" + url.PathEscape(namespace) + "/jobs/" + url.PathEscape(name)
	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return JobStatus{}, err
	}
	if resp.Status == 404 {
		return JobStatus{}, fmt.Errorf("构建 Job %s/%s 不存在", namespace, name)
	}
	if err := resp.EnsureOK("读取构建 Job 状态"); err != nil {
		return JobStatus{}, err
	}
	var payload struct {
		Status struct {
			Active     int `json:"active"`
			Succeeded  int `json:"succeeded"`
			Failed     int `json:"failed"`
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"conditions"`
		} `json:"status"`
	}
	if err := resp.JSON(&payload); err != nil {
		return JobStatus{}, err
	}
	out := JobStatus{
		Active: payload.Status.Active, Succeeded: payload.Status.Succeeded, Failed: payload.Status.Failed,
	}
	for _, cond := range payload.Status.Conditions {
		if cond.Type == "Failed" && cond.Status == "True" {
			out.Complete, out.Reason = true, cond.Reason
			return out, nil
		}
	}
	out.Complete = payload.Status.Succeeded > 0
	return out, nil
}

// JobPods 返回属于某 Job 的 Pod 名列表（用于读取构建日志）。
func (c *Client) JobPods(ctx context.Context, namespace, jobName string) ([]string, error) {
	label := "job-name=" + jobName
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/pods?labelSelector=" + url.QueryEscape(label)
	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("读取构建 Pod 列表"); err != nil {
		return nil, err
	}
	var payload struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(payload.Items))
	for _, it := range payload.Items {
		out = append(out, it.Metadata.Name)
	}
	return out, nil
}

// StreamLogs 流式读取 Pod 日志（follow=true），逐行回调 sink。
// 这是平台内构建的实时日志来源：Kaniko 的构建输出按行回传，前端 SSE 直接透传。
// 不走 httpx：httpx 是一次性读全 body 且限长，不适合长日志流。
func (c *Client) StreamLogs(ctx context.Context, namespace, pod, container string, sink func(line string)) error {
	return c.streamPodLogs(ctx, namespace, pod, container, "follow=true&tailLines=200", sink)
}

// StreamJobLogs follows a Job container from its first available line.
func (c *Client) StreamJobLogs(ctx context.Context, namespace, pod, container string, sink func(string)) error {
	return c.streamPodLogs(ctx, namespace, pod, container, "follow=true", sink)
}

func (c *Client) streamPodLogs(ctx context.Context, namespace, pod, container, query string, sink func(string)) error {
	if container == "" {
		container = "kaniko"
	}
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/pods/" + url.PathEscape(pod) +
		"/log?container=" + url.QueryEscape(container) + "&" + query

	httpClient, err := c.streamClient()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == 404 {
		return fmt.Errorf("pod %s/%s 尚未就绪或不存在", namespace, pod)
	}
	// 204 = 容器已创建但还没有输出（构建刚启动时很常见）。
	// 必须当成「尚未就绪」让上层重试，否则一次 204 就会让整个构建判定为失败。
	if resp.StatusCode == http.StatusNoContent {
		return fmt.Errorf("pod %s/%s 尚未就绪：容器还没有输出日志", namespace, pod)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("读取构建日志失败（HTTP %d）：%s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		line := scanner.Text()
		if line != "" {
			sink(line)
		}
	}
	return scanner.Err()
}

// streamClient 构造用于流式日志的独立 http.Client（无整体超时，连接建立有超时）。
func (c *Client) streamClient() (*http.Client, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.skipTLS {
		tlsConfig.InsecureSkipVerify = true
	}
	if strings.TrimSpace(c.caPEM) != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(c.caPEM)) {
			return nil, fmt.Errorf("CA 证书不是合法的 PEM")
		}
		tlsConfig.RootCAs = pool
	}
	if strings.TrimSpace(c.clientCert) != "" || strings.TrimSpace(c.clientKey) != "" {
		cert, err := tls.X509KeyPair([]byte(c.clientCert), []byte(c.clientKey))
		if err != nil {
			return nil, fmt.Errorf("客户端证书或私钥不是合法的 PEM: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}
	transport := &http.Transport{TLSClientConfig: tlsConfig}
	return &http.Client{Transport: transport, Timeout: 0}, nil
}

// DeleteJob 删除构建 Job（级联删除其 Pod）。
// CreateSecret 创建（或更新）一个 Opaque Secret，用于给构建 Pod 挂载凭据文件。
// 只供平台内构建链路使用，内容通过 stringData 传输，不在本地/日志里落明文。
func (c *Client) CreateSecret(ctx context.Context, namespace, name, jobName, jobUID string, data map[string]string) error {
	if namespace == "" {
		namespace = c.DefaultNamespace
	}
	secret := map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"type":       "Opaque",
		"metadata": map[string]any{
			"name":            name,
			"ownerReferences": []map[string]string{{"apiVersion": "batch/v1", "kind": "Job", "name": jobName, "uid": jobUID}},
			"labels": map[string]string{
				"app.kubernetes.io/managed-by": "ops-platform",
			},
		},
		"stringData": data,
	}
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/secrets"
	resp, err := c.http.DoWithContentType(ctx, "POST", path, secret, "application/json")
	if err != nil {
		return err
	}
	if resp.Status == 403 {
		return fmt.Errorf("RBAC 权限不足：当前 Token 不能创建 Secret（需要 create secrets 权限）")
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return fmt.Errorf("创建构建凭据 Secret 失败（HTTP %d）", resp.Status)
	}
	return nil
}

// DeleteSecret 删除构建凭据。Secret 不存在视为清理完成。
func (c *Client) DeleteSecret(ctx context.Context, namespace, name string) error {
	if namespace == "" {
		namespace = c.DefaultNamespace
	}
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/secrets/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	httpClient, err := c.streamClient()
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("删除构建凭据 Secret 失败（HTTP %d）", resp.StatusCode)
	}
	return nil
}

func (c *Client) DeleteJob(ctx context.Context, namespace, name string) error {
	// 必须显式 Background 传播：Job 的默认删除策略会留下 Pod，
	// 构建 Pod（尤其 Node 项目的完整 rootfs）会一直占着节点磁盘。
	path := "/apis/batch/v1/namespaces/" + url.PathEscape(namespace) + "/jobs/" + url.PathEscape(name) +
		"?propagationPolicy=Background"
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	httpClient, err := c.streamClient()
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == 404 {
		return nil // 已不存在，视为清理完成
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != 202 {
		return fmt.Errorf("删除构建 Job 失败（HTTP %d）", resp.StatusCode)
	}
	return nil
}

// BuildResult reads messages written by the clone init container and Kaniko itself.
func (c *Client) BuildResult(ctx context.Context, ns, pod string) (string, string, error) {
	resp, err := c.http.Get(ctx, "/api/v1/namespaces/"+url.PathEscape(ns)+"/pods/"+url.PathEscape(pod))
	if err != nil {
		return "", "", err
	}
	if err := resp.EnsureOK("读取构建结果"); err != nil {
		return "", "", err
	}
	type status struct {
		Name  string
		State struct{ Terminated struct{ Message string } }
	}
	var obj struct {
		Status struct{ InitContainerStatuses, ContainerStatuses []status }
	}
	if err := resp.JSON(&obj); err != nil {
		return "", "", err
	}
	var sha, digest string
	for _, s := range obj.Status.InitContainerStatuses {
		if s.Name == "clone" {
			sha = strings.TrimSpace(s.State.Terminated.Message)
		}
	}
	for _, s := range obj.Status.ContainerStatuses {
		if s.Name == "kaniko" {
			digest = strings.TrimSpace(s.State.Terminated.Message)
		}
	}
	return sha, digest, nil
}

// SwitchServiceSelector changes a Service only if its current selector still matches.
func (c *Client) SwitchServiceSelector(ctx context.Context, namespace, name string, expected, next map[string]string) error {
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/services/" + url.PathEscape(name)
	patch := []map[string]any{
		{"op": "test", "path": "/spec/selector", "value": expected},
		{"op": "replace", "path": "/spec/selector", "value": next},
	}
	resp, err := c.http.DoWithContentType(ctx, "PATCH", path, patch, "application/json-patch+json")
	if err != nil {
		return err
	}
	return resp.EnsureOK("切换 Service selector")
}

// DeleteJobInstance requests foreground deletion of the exact job created by the caller.
func (c *Client) DeleteJobInstance(ctx context.Context, namespace, name, uid string) error {
	if namespace == "" {
		namespace = c.DefaultNamespace
	}
	path := "/apis/batch/v1/namespaces/" + url.PathEscape(namespace) + "/jobs/" + url.PathEscape(name)
	options := map[string]any{
		"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Foreground",
		"preconditions": map[string]string{"uid": uid},
	}
	resp, err := c.http.DoWithContentType(ctx, http.MethodDelete, path, options, "application/json")
	if err != nil {
		return err
	}
	if resp.Status == http.StatusNotFound {
		return nil
	}
	return resp.EnsureOK("清理流水线 Job")
}

// PatchDeploymentRevision changes image and scale together. A concurrent rollout,
// HPA update or recreation invalidates the generation/UID captured by the caller.
func (c *Client) PatchDeploymentRevision(ctx context.Context, ns, name string, before RolloutStatus, image string, replicas int) (int, error) {
	if before.UID == "" || before.ContainerIndex < 0 || before.Image == "" || replicas < 0 {
		return 0, fmt.Errorf("缺少 Deployment 修订信息或容器不存在")
	}
	field := fmt.Sprintf("/spec/template/spec/containers/%d/image", before.ContainerIndex)
	patch := []map[string]any{
		{"op": "test", "path": "/metadata/uid", "value": before.UID},
		{"op": "test", "path": "/metadata/generation", "value": before.Generation},
		{"op": "test", "path": field, "value": before.Image},
		{"op": "replace", "path": field, "value": image},
		{"op": "add", "path": "/spec/replicas", "value": replicas},
	}
	resp, err := c.http.DoWithContentType(ctx, http.MethodPatch, deploymentPath(ns, name), patch, "application/json-patch+json")
	if err != nil {
		return 0, err
	}
	if err = resp.EnsureOK("更新 Deployment 修订（请检查是否有并发变更）"); err != nil {
		return 0, err
	}
	var result struct{ Metadata struct{ Generation int } }
	if err = resp.JSON(&result); err != nil {
		return 0, err
	}
	if result.Metadata.Generation < 1 {
		return 0, fmt.Errorf("缺少更新后的修订号")
	}
	return result.Metadata.Generation, nil
}

// RunnerClient issues a short-lived, namespace-scoped manager identity.
// Never pass the registered cluster's credentials into a build Pod.
func (c *Client) RunnerClient(ctx context.Context, namespace string) (*Client, error) {
	path := "/api/v1/namespaces/" + url.PathEscape(namespace) + "/serviceaccounts/pipeline-job-manager/token"
	payload := map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "TokenRequest", "spec": map[string]int{"expirationSeconds": 1200}}
	resp, err := c.http.DoWithContentType(ctx, http.MethodPost, path, payload, "application/json")
	if err != nil {
		return nil, err
	}
	if resp.Status != 200 && resp.Status != 201 {
		return nil, fmt.Errorf("无法签发 Runner 临时凭据（HTTP %d），请检查命名空间及 RBAC", resp.Status)
	}
	var result struct{ Status struct{ Token string } }
	if err = resp.JSON(&result); err != nil || result.Status.Token == "" {
		return nil, fmt.Errorf("Runner 临时凭据响应无效")
	}
	return NewClientFromRaw(RawClusterConn{APIServer: c.baseURL, Namespace: namespace, Token: result.Status.Token, CACert: c.caPEM, SkipTLS: c.skipTLS})
}

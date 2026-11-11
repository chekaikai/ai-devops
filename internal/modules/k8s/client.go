package k8s

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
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

type Client struct {
	http             *httpx.Client
	DefaultNamespace string

	// 流式日志读取需要重放连接参数，因此保留解析后的认证信息。
	// 仅供 StreamLogs 内部使用，不对外暴露。
	baseURL      string
	bearer       string
	caPEM        string
	clientCert   string
	clientKey    string
	skipTLS      bool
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
	Kubeconfig   string // 完整 kubeconfig（YAML），优先使用
	APIServer    string // 直接填 API Server 地址（配合 Token）
	Token        string // ServiceAccount Token
	CACert       string // CA 证书 PEM（可选）
	SkipTLS      bool
	Namespace    string // 默认命名空间，空串用 default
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
	Image             string `json:"image"`
	Replicas          int    `json:"replicas"`
	ReadyReplicas     int    `json:"readyReplicas"`
	AvailableReplicas int    `json:"availableReplicas"`
	Status            string `json:"status"`
	Age               string `json:"age"`
}

type PodView struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Node      string `json:"node"`
	Phase     string `json:"phase"`
	Ready     string `json:"ready"`
	Restarts  int    `json:"restarts"`
	IP        string `json:"ip"`
	Age       string `json:"age"`
	Reason    string `json:"reason"`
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
	ns := namespace
	if ns == "" || ns == "_all" {
		ns = ""
	}
	path := "/apis/apps/v1/deployments"
	if ns != "" {
		path = "/apis/apps/v1/namespaces/" + url.PathEscape(ns) + "/deployments"
	}
	resp, err := c.http.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("读取 Deployment 列表"); err != nil {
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
			Name: d.Metadata.Name, Namespace: d.Metadata.Namespace, Image: image,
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
				NodeName string `json:"nodeName"`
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
		out = append(out, PodView{
			Name: p.Metadata.Name, Namespace: p.Metadata.Namespace, Node: p.Spec.NodeName,
			Phase: p.Status.Phase, Ready: fmt.Sprintf("%d/%d", ready, total),
			Restarts: restarts, IP: p.Status.PodIP, Age: p.Metadata.CreationTimestamp,
			Reason: p.Status.Reason,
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
	Generation         int      `json:"generation"`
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

// RolloutStatus 读取单个 Deployment 的实时状态。container 为空时取第一个容器，
// 指定了容器名则只返回该容器的镜像，供多容器工作负载做精确校验。
func (c *Client) RolloutStatus(ctx context.Context, namespace, name, container string) (RolloutStatus, error) {
	resp, err := c.http.Get(ctx, deploymentPath(namespace, name))
	if err != nil {
		return RolloutStatus{}, err
	}
	if resp.Status == 404 {
		return RolloutStatus{}, fmt.Errorf("Deployment %s/%s 不存在", namespace, name)
	}
	if err := resp.EnsureOK("读取 Deployment 状态"); err != nil {
		return RolloutStatus{}, err
	}
	var payload struct {
		Metadata struct {
			Generation int `json:"generation"`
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
	image, first := "", ""
	for _, ct := range payload.Spec.Template.Spec.Containers {
		if first == "" {
			first = ct.Name
		}
		if container == "" {
			if image == "" {
				image = ct.Image
			}
		} else if ct.Name == container {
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
		Generation: payload.Metadata.Generation, ObservedGeneration: payload.Status.ObservedGeneration,
		Replicas: replicas, UpdatedReplicas: payload.Status.UpdatedReplicas,
		ReadyReplicas: payload.Status.ReadyReplicas, AvailableReplicas: payload.Status.AvailableReplicas,
		Image: image, Container: first, Conditions: conditions,
	}, nil
}

// SetImage 用 strategic merge patch 改指定容器的镜像，等价于 kubectl set image。
// 未指定容器名时先读取 Deployment，避免把镜像写到错误的容器上。
func (c *Client) SetImage(ctx context.Context, namespace, name, container, image string) error {
	if strings.TrimSpace(image) == "" {
		return fmt.Errorf("镜像地址不能为空")
	}
	if strings.TrimSpace(container) == "" {
		st, err := c.RolloutStatus(ctx, namespace, name, "")
		if err != nil {
			return fmt.Errorf("读取容器名失败：%w", err)
		}
		container = st.Container
		if container == "" {
			return fmt.Errorf("Deployment %s/%s 中没有容器", namespace, name)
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
	resp, err := c.http.DoWithContentType(ctx, "PATCH", deploymentPath(namespace, name), body,
		"application/strategic-merge-patch+json")
	if err != nil {
		return err
	}
	if resp.Status == 403 {
		return fmt.Errorf("RBAC 权限不足：当前 Token 不能 patch deployments（需要 update 权限）")
	}
	if resp.Status == 404 {
		return fmt.Errorf("Deployment %s/%s 不存在", namespace, name)
	}
	return resp.EnsureOK("更新容器镜像")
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

// ── 平台内构建：创建/跟踪/清理构建 Job ─────────────────────────────

// JobSpec 描述一个平台内构建 Job 的最小结构。
// 用 map 而非强类型 struct：Job 的字段组合随构建方式变化，
// 平台内构建只关心 initContainer(clone) + 主容器(kaniko)。
type JobSpec struct {
	Name       string
	Namespace  string
	Labels     map[string]string
	// InitContainers 与 Containers 是完整容器描述（含 image/command/args/env/volumeMounts）。
	InitContainers []map[string]any
	Containers     []map[string]any
	Volumes        []map[string]any
	// ServiceAccount 构建 Pod 使用的 RBAC 身份。
	ServiceAccount string
	// TTLSecondsAfterFinished 构建完成后自动回收。
	TTLSecondsAfterFinished int
	RestartPolicy           string
}

// CreateJob 创建一次构建 Job，等价于 kubectl apply 一个 batch/v1 Job。
func (c *Client) CreateJob(ctx context.Context, spec JobSpec) error {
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
	if spec.ServiceAccount != "" {
		job["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["serviceAccountName"] = spec.ServiceAccount
	}

	path := "/apis/batch/v1/namespaces/" + url.PathEscape(namespace) + "/jobs"
	resp, err := c.http.DoWithContentType(ctx, "POST", path, job, "application/json")
	if err != nil {
		return err
	}
	if resp.Status == 403 {
		return fmt.Errorf("RBAC 权限不足：当前 Token 不能创建 Job（需要 create jobs 权限）")
	}
	if resp.Status == 409 {
		return fmt.Errorf("Job %s 已存在（同名构建可能正在运行）", spec.Name)
	}
	return resp.EnsureOK("创建构建 Job")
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
			Active    int `json:"active"`
			Succeeded int `json:"succeeded"`
			Failed    int `json:"failed"`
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
	if container == "" {
		container = "kaniko"
	}
	query := "follow=true&tailLines=200"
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
		return fmt.Errorf("Pod %s/%s 尚未就绪或不存在", namespace, pod)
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
func (c *Client) DeleteJob(ctx context.Context, namespace, name string) error {
	path := "/apis/batch/v1/namespaces/" + url.PathEscape(namespace) + "/jobs/" + url.PathEscape(name)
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

package k8s

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/moby/spdystream"

	"github.com/pcxx/ops-platform/internal/identity"
)

// SPDY 流类型。Kubernetes 的 exec 子资源通过不同 streamType 复用一条连接：
// error 先建立用于回传退出原因，stdin/stdout/resize 各自是一条独立流。
const (
	execStreamTypeHeader = "streamType"
	execStreamError      = "error"
	execStreamStdin      = "stdin"
	execStreamStdout     = "stdout"
	execStreamResize     = "resize"

	execTicketTTL   = 60 * time.Second
	execMaxPerUser  = 3
	execMaxTailLine = 2000
	execWSPath      = "/api/k8s-terminal"
)

// 按客户端支持度从高到低协商。v4 的 error 流是 metav1.Status JSON，
// v3 增加了 resize，v2 起支持 stdin/stdout 分流；K8s 1.27 至少会说 v4。
var execProtocols = []string{
	"v4.channel.k8s.io",
	"v3.channel.k8s.io",
	"v2.channel.k8s.io",
	"channel.k8s.io",
}

// ExecTicket 是浏览器建 WebSocket 前换取的一次性凭证。
// 与 SSH 终端一致：浏览器 WS API 不能带 Authorization 头，票据只进 URL、60 秒失效。
type ExecTicket struct {
	ClusterID string
	Namespace string
	Pod       string
	Container string
	User      identity.User
	ExpiresAt time.Time
}

type execTicketStore struct {
	mu    sync.Mutex
	items map[string]ExecTicket
}

func newExecTicketStore() *execTicketStore {
	return &execTicketStore{items: make(map[string]ExecTicket)}
}

func (s *execTicketStore) Issue(clusterID, namespace, pod, container string, user identity.User) (string, int) {
	s.prune()

	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	token := base64.RawURLEncoding.EncodeToString(buf)

	s.mu.Lock()
	s.items[token] = ExecTicket{
		ClusterID: clusterID, Namespace: namespace, Pod: pod, Container: container,
		User: user, ExpiresAt: time.Now().Add(execTicketTTL),
	}
	s.mu.Unlock()

	return token, int(execTicketTTL.Seconds())
}

func (s *execTicketStore) Consume(token string) (ExecTicket, bool) {
	s.mu.Lock()
	entry, ok := s.items[token]
	if ok {
		delete(s.items, token)
	}
	s.mu.Unlock()

	if !ok || time.Now().After(entry.ExpiresAt) {
		return ExecTicket{}, false
	}
	return entry, true
}

func (s *execTicketStore) prune() {
	now := time.Now()
	s.mu.Lock()
	for key, entry := range s.items {
		if now.After(entry.ExpiresAt) {
			delete(s.items, key)
		}
	}
	s.mu.Unlock()
}

// ExecTicketView 是发放票据接口的响应。
type ExecTicketView struct {
	Ticket       string `json:"ticket"`
	Path         string `json:"path"`
	ExpiresInSec int    `json:"expiresInSec"`
	Pod          struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
		Container string `json:"container"`
	} `json:"pod"`
}

// ExecSession 是一条已建立的多路复用 exec 连接。
type ExecSession struct {
	conn   *spdystream.Connection
	stdin  *spdystream.Stream
	stdout *spdystream.Stream
	resize *spdystream.Stream
	errors *spdystream.Stream
}

func (s *ExecSession) Close() error {
	if s == nil || s.conn == nil {
		return nil
	}
	return s.conn.Close()
}

func (s *ExecSession) WriteInput(p []byte) error {
	if s.stdin == nil {
		return fmt.Errorf("stdin 通道未建立")
	}
	_, err := s.stdin.Write(p)
	return err
}

func (s *ExecSession) Resize(cols, rows int) error {
	if s.resize == nil {
		return nil
	}
	if cols <= 0 {
		cols = 120
	}
	if rows <= 0 {
		rows = 32
	}
	// client-go 的 TerminalSize 结构就是 Width/Height，服务端按 JSON 解码。
	return json.NewEncoder(s.resize).Encode(struct {
		Width  uint16
		Height uint16
	}{uint16(cols), uint16(rows)})
}

func (s *ExecSession) Stdout() io.Reader { return s.stdout }
func (s *ExecSession) Errors() io.Reader { return s.errors }

func (s *ExecSession) newStream(kind string) (*spdystream.Stream, error) {
	h := http.Header{}
	h.Set(execStreamTypeHeader, kind)
	return s.conn.CreateStream(h, nil, false)
}

// OpenExec 与 K8s API Server 协商 SPDY/3.1 并建立 exec 流。
//
// 这里没有引入 client-go：它依赖 Go 1.24，而本项目当前工具链是 1.21。
// SPDY 握手本身只有一步 HTTP Upgrade，流复用交给 moby/spdystream，
// 与 client-go 的 remotecommand 实现保持同一套协议。
func (c *Client) OpenExec(ctx context.Context, namespace, pod, container string) (*ExecSession, error) {
	namespace = strings.TrimSpace(namespace)
	pod = strings.TrimSpace(pod)
	if namespace == "" || pod == "" {
		return nil, fmt.Errorf("命名空间和 Pod 名称不能为空")
	}

	base, err := url.Parse(c.baseURL)
	if err != nil {
		return nil, fmt.Errorf("API Server 地址不合法: %w", err)
	}
	q := url.Values{}
	q.Set("stdin", "true")
	q.Set("stdout", "true")
	q.Set("stderr", "true")
	q.Set("tty", "true")
	q.Add("command", "/bin/sh")
	if container = strings.TrimSpace(container); container != "" {
		q.Set("container", container)
	}
	target := *base
	target.Path = strings.TrimRight(base.Path, "/") +
		"/api/v1/namespaces/" + url.PathEscape(namespace) +
		"/pods/" + url.PathEscape(pod) + "/exec"
	target.RawQuery = q.Encode()

	conn, err := c.dialSPDY(ctx, &target)
	if err != nil {
		return nil, fmt.Errorf("连接 K8s exec 端点失败: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), nil)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("构造 exec 请求失败: %w", err)
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "SPDY/3.1")
	for _, protocol := range execProtocols {
		req.Header.Add("X-Stream-Protocol-Version", protocol)
	}
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}

	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("发送 SPDY 升级请求失败: %w", err)
	}

	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("读取 SPDY 升级响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		_ = resp.Body.Close()
		_ = conn.Close()
		msg := strings.TrimSpace(string(body))
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("K8s 拒绝 exec 升级（HTTP %d）：%s", resp.StatusCode, msg)
	}
	if !strings.Contains(strings.ToLower(resp.Header.Get("Upgrade")), "spdy/3.1") {
		_ = conn.Close()
		return nil, fmt.Errorf("服务端未协商 SPDY/3.1（Upgrade=%q）", resp.Header.Get("Upgrade"))
	}

	spdyConn, err := spdystream.NewConnection(&bufferedConn{Conn: conn, r: reader}, false)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("初始化 SPDY 连接失败: %w", err)
	}
	go spdyConn.Serve(spdystream.NoOpStreamHandler)

	session := &ExecSession{conn: spdyConn}
	// 建立顺序与 client-go 一致：error 必须最先创建，服务端据此上报 exec 失败原因。
	if session.errors, err = session.newStream(execStreamError); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("创建 error 流失败: %w", err)
	}
	if session.stdin, err = session.newStream(execStreamStdin); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("创建 stdin 流失败: %w", err)
	}
	if session.stdout, err = session.newStream(execStreamStdout); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("创建 stdout 流失败: %w", err)
	}
	if session.resize, err = session.newStream(execStreamResize); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("创建 resize 流失败: %w", err)
	}
	return session, nil
}

// bufferedConn 让 SPDY 复用 http.ReadResponse 已经读进 bufio 的字节，
// 否则升级响应之后紧跟着的帧会丢。
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func (c *Client) dialSPDY(ctx context.Context, u *url.URL) (net.Conn, error) {
	port := u.Port()
	if port == "" {
		if u.Scheme == "http" {
			port = "80"
		} else {
			port = "443"
		}
	}
	addr := net.JoinHostPort(u.Hostname(), port)
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	if u.Scheme == "http" {
		return dialer.DialContext(ctx, "tcp", addr)
	}

	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}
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
	return tls.DialWithDialer(dialer, "tcp", addr, tlsConfig)
}

// ── 浏览器 WebSocket 桥接 ─────────────────────────────────────

type execClientMessage struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

type execServerMessage struct {
	Type    string `json:"type"`
	Data    string `json:"data,omitempty"`
	State   string `json:"state,omitempty"`
	Message string `json:"message,omitempty"`
}

// RunExecSession 把浏览器的 WebSocket 与 K8s 的 SPDY 流对接起来，
// 直到任一侧断开。协议与 SSH 终端保持一致：input / resize / data / status / error。
func (s *Service) RunExecSession(parent context.Context, conn *websocket.Conn, ticket ExecTicket) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	var writeMu sync.Mutex
	send := func(msg execServerMessage) {
		raw, _ := json.Marshal(msg)
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = conn.Write(ctx, websocket.MessageText, raw)
	}

	if !s.acquireExec(ticket.User.ID) {
		send(execServerMessage{Type: "error", Message: fmt.Sprintf("同时打开的 Pod 终端不能超过 %d 个", execMaxPerUser)})
		_ = conn.Close(websocket.StatusPolicyViolation, "too many sessions")
		return
	}
	defer s.releaseExec(ticket.User.ID)

	client, err := s.clientFor(ctx, ticket.ClusterID)
	if err != nil {
		send(execServerMessage{Type: "error", Message: "集群不可用：" + err.Error()})
		_ = conn.Close(websocket.StatusPolicyViolation, "cluster unavailable")
		return
	}

	session, err := client.OpenExec(ctx, ticket.Namespace, ticket.Pod, ticket.Container)
	if err != nil {
		send(execServerMessage{Type: "error", Message: "进入 Pod 失败：" + err.Error()})
		_ = conn.Close(websocket.StatusInternalError, "exec failed")
		return
	}
	defer func() { _ = session.Close() }()

	if s.audit != nil {
		detail := fmt.Sprintf("%s/%s 容器 %s 打开终端", ticket.Namespace, ticket.Pod, ticket.Container)
		if err := s.audit.Record(ctx, podExecAudit(ticket.User, ticket.ClusterID, detail)); err != nil {
			s.log.Error("Pod 终端审计写入失败", "error", err)
		}
	}
	send(execServerMessage{Type: "status", State: "ready"})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 4096)
		for {
			n, err := session.Stdout().Read(buf)
			if n > 0 {
				send(execServerMessage{Type: "data", Data: string(buf[:n])})
			}
			if err != nil {
				// stdout 关闭意味着 shell 退出（输入 exit、容器重启或连接断开）。
				// 主动结束整个会话，别让前端停在一个「已连接」但没有任何输出的终端上。
				send(execServerMessage{Type: "status", State: "closed"})
				cancel()
				_ = session.Close()
				return
			}
		}
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		// error 流在命令退出或失败时写入一段状态文本；读到就转成 error 消息。
		raw, _ := io.ReadAll(io.LimitReader(session.Errors(), 8192))
		text := strings.TrimSpace(string(raw))
		if text == "" {
			return
		}
		// v4 协议是 metav1.Status：正常退出时也会写 status=Success。
		// 只有带 message/reason 或 status=Failure 才当成错误，否则会误报。
		var status struct {
			Status  string `json:"status"`
			Message string `json:"message"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal(raw, &status) == nil {
			if status.Message == "" && status.Reason == "" {
				if status.Status != "Failure" {
					return
				}
				status.Message = "命令执行失败"
			}
			text = status.Message
			if text == "" {
				text = status.Reason
			}
		}
		send(execServerMessage{Type: "error", Message: text})
		// 带文本的 error 流意味着命令异常结束，主动收尾让读循环退出。
		cancel()
		_ = session.Close()
	}()

	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			break
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg execClientMessage
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "input":
			if msg.Data != "" {
				if err := session.WriteInput([]byte(msg.Data)); err != nil {
					send(execServerMessage{Type: "error", Message: "写入 Pod 失败：" + err.Error()})
					cancel()
					goto done
				}
			}
		case "resize":
			_ = session.Resize(msg.Cols, msg.Rows)
		}
	}

done:
	cancel()
	_ = session.Close()
	wg.Wait()
	send(execServerMessage{Type: "status", State: "closed"})
}

func (s *Service) acquireExec(userID string) bool {
	s.execMu.Lock()
	defer s.execMu.Unlock()
	if s.execActive[userID] >= execMaxPerUser {
		return false
	}
	s.execActive[userID]++
	return true
}

func (s *Service) releaseExec(userID string) {
	s.execMu.Lock()
	defer s.execMu.Unlock()
	if s.execActive[userID] <= 1 {
		delete(s.execActive, userID)
		return
	}
	s.execActive[userID]--
}

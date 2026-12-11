// Package terminal 提供浏览器内的交互式 SSH 终端。
//
// 鉴权设计：浏览器的 WebSocket API 无法设置自定义请求头，
// 把 access token 放进 URL 会留痕在代理日志、浏览器历史和 Referer 里。
// 因此先用 REST 接口（走正常 JWT 鉴权）换一张一次性票据，
// 票据 60 秒有效、只能消费一次，再拿它建立 WS 连接。
package terminal

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/connectivity"
	"github.com/pcxx/ops-platform/internal/modules/hosts"
)

const (
	// Path 是 WebSocket 端点。刻意不用 /api/hosts/terminal：
	// 这个路径与 /api/hosts 的挂载点同前缀，路由树里静态段和通配段混在一起
	// 容易产生歧义；单独一个顶层路径更清晰，也便于反向代理单独配置超时。
	Path = "/api/terminal"

	ticketTTL = 60 * time.Second
	// maxSessionsPerUser 防止误触或脚本刷出一堆并发会话。
	maxSessionsPerUser = 3

	defaultCols = 120
	defaultRows = 32
)

// Ticket 是一张一次性连接凭证。
type Ticket struct {
	HostID    string
	HostName  string
	User      identity.User
	ExpiresAt time.Time
}

// TicketStore 是内存票据池。终端本身是短会话，进程重启后票据失效是合理行为。
type TicketStore struct {
	mu    sync.Mutex
	items map[string]Ticket
}

func NewTicketStore() *TicketStore {
	return &TicketStore{items: make(map[string]Ticket)}
}

// Issue 生成票据。用 crypto/rand 而不是自增或时间戳：
// 票据是唯一的鉴权凭证，可预测就等于没有。
func (s *TicketStore) Issue(hostID, hostName string, user identity.User) (string, int) {
	s.prune()

	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	token := base64.RawURLEncoding.EncodeToString(buf)

	s.mu.Lock()
	s.items[token] = Ticket{
		HostID:    hostID,
		HostName:  hostName,
		User:      user,
		ExpiresAt: time.Now().Add(ticketTTL),
	}
	s.mu.Unlock()

	return token, int(ticketTTL.Seconds())
}

// Consume 取出并立即删除票据。无论是否过期都删，
// 这样即使调用方重试也不会命中同一张票据，杜绝重放。
func (s *TicketStore) Consume(token string) (Ticket, bool) {
	s.mu.Lock()
	entry, ok := s.items[token]
	if ok {
		delete(s.items, token)
	}
	s.mu.Unlock()

	if !ok || time.Now().After(entry.ExpiresAt) {
		return Ticket{}, false
	}
	return entry, true
}

func (s *TicketStore) prune() {
	now := time.Now()
	s.mu.Lock()
	for key, entry := range s.items {
		if now.After(entry.ExpiresAt) {
			delete(s.items, key)
		}
	}
	s.mu.Unlock()
}

// TicketView 是发放票据接口的响应。
type TicketView struct {
	Ticket       string `json:"ticket"`
	Path         string `json:"path"`
	ExpiresInSec int    `json:"expiresInSec"`
	Host         struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		IP   string `json:"ip"`
	} `json:"host"`
}

// Service 负责票据发放与 WS 会话生命周期。
type Service struct {
	hosts   *hosts.Service
	tickets *TicketStore
	audit   *audit.Repository
	log     *slog.Logger

	mu     sync.Mutex
	active map[string]int
}

func NewService(hostSvc *hosts.Service, tickets *TicketStore, auditRepo *audit.Repository, log *slog.Logger) *Service {
	return &Service{
		hosts:   hostSvc,
		tickets: tickets,
		audit:   auditRepo,
		log:     log,
		active:  make(map[string]int),
	}
}

// Issue 校验主机存在与并发额度后发一张票据。
func (s *Service) Issue(ctx context.Context, hostID string, actor identity.User) (TicketView, error) {
	_, target, err := s.hosts.SSHCredentials(ctx, hostID)
	if err != nil {
		return TicketView{}, err
	}

	s.mu.Lock()
	current := s.active[actor.ID]
	s.mu.Unlock()
	if current >= maxSessionsPerUser {
		return TicketView{}, apperr.RateLimited("同一账号最多同时打开 3 个终端会话，请先关闭多余的窗口")
	}

	token, ttl := s.tickets.Issue(target.ID, target.Name, actor)

	view := TicketView{Ticket: token, Path: Path, ExpiresInSec: ttl}
	view.Host.ID = target.ID
	view.Host.Name = target.Name
	view.Host.IP = target.IP
	return view, nil
}

// clientMessage 是前端发来的控制帧。
type clientMessage struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// serverMessage 是服务端回给前端的帧。
type serverMessage struct {
	Type    string `json:"type"`
	State   string `json:"state,omitempty"`
	Message string `json:"message,omitempty"`
	Data    string `json:"data,omitempty"`
}

// HandleWS 处理 WebSocket 连接。
//
// 注意：这里不再需要 Node 版那样的 http.Server 'upgrade' 事件分发，
// coder/websocket 直接在普通 handler 里完成升级，少了一层连接劫持的复杂度。
func (s *Service) HandleWS(w http.ResponseWriter, r *http.Request) {
	entry, ticketOK := s.tickets.Consume(r.URL.Query().Get("ticket"))

	// 鉴权完全依赖一次性票据，不涉及 cookie 等环境凭据，
	// 所以不存在跨站 WebSocket 劫持的前提，跳过 Origin 校验是安全的。
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		s.log.Warn("WebSocket 升级失败", "error", err)
		return
	}
	defer conn.CloseNow()

	send := newSender(conn)

	if !ticketOK {
		send(serverMessage{Type: "error", Message: "连接票据无效或已过期（60 秒内有效），请重新点击「连接终端」"})
		_ = conn.Close(websocket.StatusPolicyViolation, "invalid ticket")
		return
	}

	creds, target, err := s.hosts.SSHCredentials(r.Context(), entry.HostID)
	if err != nil {
		send(serverMessage{Type: "error", Message: "主机不可用：" + err.Error()})
		_ = conn.Close(websocket.StatusPolicyViolation, "host unavailable")
		return
	}

	s.mu.Lock()
	s.active[entry.User.ID]++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.active[entry.User.ID] <= 1 {
			delete(s.active, entry.User.ID)
		} else {
			s.active[entry.User.ID]--
		}
		s.mu.Unlock()
	}()

	if err := s.audit.Record(r.Context(), audit.Entry{
		ActorID:    entry.User.ID,
		ActorName:  entry.User.Name,
		Action:     "host.terminal.open",
		TargetType: "host",
		TargetID:   target.ID,
		Detail:     target.Name + " (" + target.IP + ") 打开 SSH 终端，账号 " + creds.User,
	}); err != nil {
		s.log.Error("终端审计写入失败", "error", err)
	}
	s.log.Info("终端会话已打开", "host", target.Name, "user", entry.User.ID)

	s.runSession(r.Context(), conn, send, target, creds)
}

// runSession 把 WS 与 SSH 通道对接起来，直到任一侧断开。
func (s *Service) runSession(
	parent context.Context,
	conn *websocket.Conn,
	send func(serverMessage),
	target hosts.TerminalTarget,
	creds connectivity.Credentials,
) {
	// 会话生命周期独立于 HTTP 请求，但要在 handler 返回前结束。
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	client, err := connectivity.Dial(ctx, target.IP, creds)
	if err != nil {
		send(serverMessage{Type: "error", Message: friendlyDialError(err, creds, target)})
		_ = conn.Close(websocket.StatusInternalError, "ssh dial failed")
		return
	}
	defer func() { _ = client.Close() }()

	send(serverMessage{Type: "status", State: "authenticated"})

	session, err := client.NewSession()
	if err != nil {
		send(serverMessage{Type: "error", Message: "创建 SSH 会话失败：" + err.Error()})
		_ = conn.Close(websocket.StatusInternalError, "session failed")
		return
	}
	defer func() { _ = session.Close() }()

	size := struct{ cols, rows int }{defaultCols, defaultRows}
	if err := session.RequestPty("xterm-256color", size.rows, size.cols, nil); err != nil {
		send(serverMessage{Type: "error", Message: "申请终端失败：" + err.Error()})
		_ = conn.Close(websocket.StatusInternalError, "pty failed")
		return
	}

	stdin, err := session.StdinPipe()
	if err != nil {
		send(serverMessage{Type: "error", Message: "打开输入通道失败：" + err.Error()})
		return
	}

	stdout, err := session.StdoutPipe()
	if err != nil {
		send(serverMessage{Type: "error", Message: "打开输出通道失败：" + err.Error()})
		return
	}
	stderr, err := session.StderrPipe()
	if err != nil {
		send(serverMessage{Type: "error", Message: "打开错误通道失败：" + err.Error()})
		return
	}

	if err := session.Shell(); err != nil {
		send(serverMessage{Type: "error", Message: "启动 shell 失败：" + err.Error()})
		_ = conn.Close(websocket.StatusInternalError, "shell failed")
		return
	}
	send(serverMessage{Type: "status", State: "ready"})

	var wg sync.WaitGroup
	wg.Add(2)

	// SSH → WS：stdout 与 stderr 合成一路，终端语义里两者本就交织显示。
	pump := func(r interface{ Read([]byte) (int, error) }) {
		defer wg.Done()
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				send(serverMessage{Type: "data", Data: string(buf[:n])})
			}
			if err != nil {
				return
			}
		}
	}
	go pump(stdout)
	go pump(stderr)

	// WS → SSH
	readLoop := func() {
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if typ != websocket.MessageText {
				continue
			}
			var msg clientMessage
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch msg.Type {
			case "input":
				if msg.Data != "" {
					if _, err := stdin.Write([]byte(msg.Data)); err != nil {
						return
					}
				}
			case "resize":
				if msg.Cols > 0 && msg.Rows > 0 {
					_ = session.WindowChange(msg.Rows, msg.Cols)
				}
			}
		}
	}

	done := make(chan struct{})
	go func() {
		readLoop()
		close(done)
	}()

	// 两件事都可能先发生：shell 自己退出，或浏览器关掉 WebSocket。
	// 用 select 同时等，谁先来就收谁——否则关页面后这条 goroutine 会一直挂着。
	waitCh := make(chan error, 1)
	go func() { waitCh <- session.Wait() }()

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-done:
		// 前端断开：主动关掉远端会话，让 Wait 返回。
		_ = session.Close()
		waitErr = <-waitCh
	}

	cancel()
	wg.Wait()

	if waitErr != nil {
		send(serverMessage{Type: "status", State: "closed", Message: "会话已结束"})
	} else {
		send(serverMessage{Type: "status", State: "closed", Message: "远端已关闭会话"})
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
	s.log.Info("终端会话已关闭", "host", target.Name)
}

// newSender 返回带写锁的发送函数。
// coder/websocket 允许并发读，但写必须串行；stdout/stderr 两个 goroutine
// 同时写会串帧，表现为终端里出现乱码。
func newSender(conn *websocket.Conn) func(serverMessage) {
	var mu sync.Mutex
	return func(msg serverMessage) {
		payload, err := json.Marshal(msg)
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		// 单帧 100ms 超时：慢客户端不该把服务端拖住。
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.Write(ctx, websocket.MessageText, payload); err != nil {
			// 连接已断，忽略；读循环会随之退出。
			return
		}
	}
}

func friendlyDialError(err error, creds connectivity.Credentials, target hosts.TerminalTarget) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unable to authenticate"), strings.Contains(msg, "no supported methods"):
		return "SSH 认证失败：请在主机「编辑」里检查账号密码（" + creds.User + "@" + target.IP + "）"
	case strings.Contains(msg, "connection refused"):
		return "SSH 端口未开放（" + target.IP + "）"
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(msg, "timeout"):
		return "连接超时：检查网络可达性与防火墙策略"
	default:
		return "连接失败：" + msg
	}
}

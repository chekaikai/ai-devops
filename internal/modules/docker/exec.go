package docker

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/connectivity"
)

const (
	execTicketTTL = 60 * time.Second
	dockerWSPath  = "/api/docker-terminal"
	defaultShell  = "command -v bash >/dev/null 2>&1 && exec bash || exec sh"
)

// ExecTicket 是浏览器建 WebSocket 前换取的一次性凭证。
// 与 SSH / Pod 终端一致：浏览器 WS API 不能带 Authorization 头，票据只进 URL、60 秒失效。
type ExecTicket struct {
	HostID      string
	ContainerID string
	HostName    string
	User        identity.User
	ExpiresAt   time.Time
}

type execTicketStore struct {
	mu    sync.Mutex
	items map[string]ExecTicket
}

func newExecTicketStore() *execTicketStore {
	return &execTicketStore{items: make(map[string]ExecTicket)}
}

func (s *execTicketStore) Issue(hostID, containerID, hostName string, user identity.User) (string, int) {
	s.prune()
	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	token := base64.RawURLEncoding.EncodeToString(buf)

	s.mu.Lock()
	s.items[token] = ExecTicket{
		HostID: hostID, ContainerID: containerID, HostName: hostName,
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
	Container    struct {
		ID   string `json:"id"`
		Host string `json:"host"`
	} `json:"container"`
}

// IssueExecTicket 校验环境与容器后签发一次性票据。
func (s *Service) IssueExecTicket(ctx context.Context, hostID, containerID string, actor identity.User) (ExecTicketView, error) {
	if err := validateIdentifier(containerID); err != nil {
		return ExecTicketView{}, err
	}
	row, err := s.repo.FindByID(ctx, hostID)
	if err != nil {
		return ExecTicketView{}, mapRepoError(err)
	}
	token, ttl := s.tickets.Issue(row.ID, containerID, row.Name, actor)

	view := ExecTicketView{Ticket: token, Path: dockerWSPath, ExpiresInSec: ttl}
	view.Container.ID = containerID
	view.Container.Host = row.Name
	return view, nil
}

type execServerMessage struct {
	Type    string `json:"type"`
	Data    string `json:"data,omitempty"`
	State   string `json:"state,omitempty"`
	Message string `json:"message,omitempty"`
}

type execClientMessage struct {
	Type string `json:"type"`
	Data string `json:"data"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// RunExecSession 把 WebSocket 与「SSH PTY + docker exec」桥接起来。
//
// 协议与 Pod 终端完全一致（input/resize 上行，data/status/error 下行），
// 前端可以复用同一套终端逻辑。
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
		send(execServerMessage{Type: "error", Message: fmt.Sprintf("同时打开的容器终端不能超过 %d 个", maxExecPerUser)})
		_ = conn.Close(websocket.StatusPolicyViolation, "too many sessions")
		return
	}
	defer s.releaseExec(ticket.User.ID)

	row, err := s.repo.FindByID(ctx, ticket.HostID)
	if err != nil {
		send(execServerMessage{Type: "error", Message: "Docker 环境不可用：" + err.Error()})
		_ = conn.Close(websocket.StatusPolicyViolation, "host unavailable")
		return
	}
	creds, err := s.credentials(row)
	if err != nil {
		send(execServerMessage{Type: "error", Message: err.Error()})
		_ = conn.Close(websocket.StatusPolicyViolation, "credentials missing")
		return
	}

	client, err := connectivity.Dial(ctx, row.IP, creds)
	if err != nil {
		send(execServerMessage{Type: "error", Message: "SSH 连接失败：" + friendlyError(err)})
		_ = conn.Close(websocket.StatusInternalError, "ssh failed")
		return
	}
	defer func() { _ = client.Close() }()

	session, err := client.NewSession()
	if err != nil {
		send(execServerMessage{Type: "error", Message: "创建 SSH 会话失败：" + friendlyError(err)})
		_ = conn.Close(websocket.StatusInternalError, "session failed")
		return
	}
	defer func() { _ = session.Close() }()

	cols, rows := 120, 32
	if err := session.RequestPty("xterm-256color", rows, cols, ssh.TerminalModes{
		ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 14400, ssh.TTY_OP_OSPEED: 14400,
	}); err != nil {
		send(execServerMessage{Type: "error", Message: "申请 PTY 失败：" + friendlyError(err)})
		_ = conn.Close(websocket.StatusInternalError, "pty failed")
		return
	}

	stdin, err := session.StdinPipe()
	if err != nil {
		send(execServerMessage{Type: "error", Message: "打开输入通道失败：" + friendlyError(err)})
		_ = conn.Close(websocket.StatusInternalError, "stdin failed")
		return
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		send(execServerMessage{Type: "error", Message: "打开输出通道失败：" + friendlyError(err)})
		_ = conn.Close(websocket.StatusInternalError, "stdout failed")
		return
	}

	command := fmt.Sprintf("docker exec -it %s sh -c %s", quote(ticket.ContainerID), quote(defaultShell))
	if err := session.Start(command); err != nil {
		send(execServerMessage{Type: "error", Message: "进入容器失败：" + friendlyError(err)})
		_ = conn.Close(websocket.StatusInternalError, "exec failed")
		return
	}

	if s.audit != nil {
		detail := fmt.Sprintf("环境 %s 进入容器 %s 终端", row.Name, ticket.ContainerID)
		if err := s.audit.Record(ctx, audit.Entry{
			ActorID: ticket.User.ID, ActorName: ticket.User.Name,
			Action: "docker.container.exec", TargetType: "docker_host", TargetID: row.ID, Detail: detail,
		}); err != nil {
			s.log.Error("容器终端审计写入失败", "error", err)
		}
	}
	send(execServerMessage{Type: "status", State: "ready"})

	// stdout 读循环：容器内 shell 退出或 SSH 断开都会走到 EOF。
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 4096)
		for {
			n, readErr := stdout.Read(buf)
			if n > 0 {
				send(execServerMessage{Type: "data", Data: string(buf[:n])})
			}
			if readErr != nil {
				if readErr != io.EOF {
					send(execServerMessage{Type: "error", Message: friendlyError(readErr)})
				}
				send(execServerMessage{Type: "status", State: "closed"})
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			default:
			}
		}
	}()

	for {
		typ, data, readErr := conn.Read(ctx)
		if readErr != nil {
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
				if _, err := io.WriteString(stdin, msg.Data); err != nil {
					send(execServerMessage{Type: "error", Message: "写入容器失败：" + friendlyError(err)})
					cancel()
					goto done
				}
			}
		case "resize":
			if msg.Cols > 0 && msg.Rows > 0 {
				_ = session.WindowChange(msg.Rows, msg.Cols)
			}
		}
	}

done:
	cancel()
	_ = session.Signal(ssh.SIGTERM)
	_ = session.Close()
	wg.Wait()
	send(execServerMessage{Type: "status", State: "closed"})
}

func (s *Service) acquireExec(userID string) bool {
	s.execMu.Lock()
	defer s.execMu.Unlock()
	if s.execCount[userID] >= maxExecPerUser {
		return false
	}
	s.execCount[userID]++
	return true
}

func (s *Service) releaseExec(userID string) {
	s.execMu.Lock()
	defer s.execMu.Unlock()
	if s.execCount[userID] > 0 {
		s.execCount[userID]--
	}
	if s.execCount[userID] == 0 {
		delete(s.execCount, userID)
	}
}

// HandleExecWS 由 handler 注册在鉴权中间件之外：鉴权靠一次性票据。
func (s *Service) HandleExecWS(w http.ResponseWriter, r *http.Request) {
	entry, ticketOK := s.tickets.Consume(r.URL.Query().Get("ticket"))

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		s.log.Warn("容器终端 WebSocket 升级失败", "error", err)
		return
	}
	defer conn.CloseNow()

	if !ticketOK {
		raw, _ := json.Marshal(map[string]string{
			"type": "error", "message": "连接票据无效或已过期（60 秒内有效），请重新点击「进入容器」",
		})
		_ = conn.Write(r.Context(), websocket.MessageText, raw)
		_ = conn.Close(websocket.StatusPolicyViolation, "invalid ticket")
		return
	}
	s.RunExecSession(r.Context(), conn, entry)
}

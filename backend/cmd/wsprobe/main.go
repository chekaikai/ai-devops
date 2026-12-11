// Command wsprobe 是终端链路的端到端冒烟工具。
//
// 为什么单独写一个 Go 程序而不是用 curl：WebSocket 握手与帧收发用 shell 很难验证，
// 而这里正好可以复用服务端同一个 websocket 库，行为一致。
//
// 用法：
//
//	go run ./cmd/wsprobe -base http://localhost:8081 -host 10.211.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
)

type hostItem struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	IP      string          `json:"ip"`
	Metrics json.RawMessage `json:"metrics"`
}

func main() {
	base := flag.String("base", "http://localhost:8081", "API 基地址")
	email := flag.String("email", "admin@pcxx.local", "登录邮箱")
	password := flag.String("password", "Admin@12345", "登录密码")
	ipPrefix := flag.String("host", "10.211.", "按 IP 前缀挑选目标主机")
	flag.Parse()

	if err := run(*base, *email, *password, *ipPrefix); err != nil {
		fmt.Fprintf(os.Stderr, "FAIL: %v\n", err)
		os.Exit(1)
	}
}

func run(base, email, password, ipPrefix string) error {
	client := &http.Client{Timeout: 30 * time.Second}

	// 1. 登录
	var login struct {
		AccessToken string `json:"accessToken"`
	}
	if err := postJSON(client, base+"/api/auth/login", "", map[string]string{
		"email": email, "password": password,
	}, &login); err != nil {
		return fmt.Errorf("登录失败: %w", err)
	}
	if login.AccessToken == "" {
		return fmt.Errorf("登录未返回 accessToken")
	}

	// 2. 找目标主机
	var overview struct {
		Items []hostItem `json:"items"`
	}
	if err := getJSON(client, base+"/api/hosts", login.AccessToken, &overview); err != nil {
		return fmt.Errorf("获取主机列表失败: %w", err)
	}
	// 优先选「已采到指标」的主机：能采到指标说明凭据和网络都是通的，
	// 用它验证终端链路才有意义（没凭据的主机必然连不上）。
	var target *hostItem
	for i := range overview.Items {
		item := &overview.Items[i]
		if !strings.HasPrefix(item.IP, ipPrefix) {
			continue
		}
		if item.Metrics != nil && string(item.Metrics) != "null" {
			target = item
			break
		}
		if target == nil {
			target = item
		}
	}
	if target == nil {
		return fmt.Errorf("没有找到 IP 前缀为 %s 的主机", ipPrefix)
	}
	fmt.Printf("目标主机: %s (%s)\n", target.Name, target.IP)

	// 3. 换票据
	var ticket struct {
		Ticket string `json:"ticket"`
		Path   string `json:"path"`
	}
	url := fmt.Sprintf("%s/api/hosts/%s/terminal-ticket", base, target.ID)
	if err := postJSON(client, url, login.AccessToken, map[string]any{}, &ticket); err != nil {
		return fmt.Errorf("获取终端票据失败: %w", err)
	}
	if ticket.Ticket == "" {
		return fmt.Errorf("未返回票据")
	}
	fmt.Printf("票据已获取，路径 %s\n", ticket.Path)

	// 4. 建立 WebSocket
	wsURL := "ws" + strings.TrimPrefix(base, "http") + ticket.Path + "?ticket=" + ticket.Ticket
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return fmt.Errorf("WebSocket 连接失败: %w", err)
	}
	defer conn.CloseNow()

	// 5. 等 ready，然后执行命令
	sent := false
	var output strings.Builder

	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return fmt.Errorf("读取消息失败: %w (已收到输出 %q)", err, output.String())
		}
		if typ != websocket.MessageText {
			continue
		}

		var msg struct {
			Type    string `json:"type"`
			State   string `json:"state"`
			Message string `json:"message"`
			Data    string `json:"data"`
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}

		switch msg.Type {
		case "error":
			return fmt.Errorf("服务端返回错误: %s", msg.Message)
		case "status":
			if msg.State == "ready" && !sent {
				sent = true
				payload, _ := json.Marshal(map[string]string{"type": "input", "data": "echo SMOKE_OK_42\n"})
				if err := conn.Write(ctx, websocket.MessageText, payload); err != nil {
					return fmt.Errorf("发送命令失败: %w", err)
				}
			}
			if msg.State == "closed" {
				return fmt.Errorf("会话提前关闭: %s", msg.Message)
			}
		case "data":
			output.WriteString(msg.Data)
			// 标记至少要出现两次：一次是终端回显的输入命令本身，
			// 另一次才是命令真正的输出。只出现一次说明 shell 没执行。
			if strings.Count(output.String(), "SMOKE_OK_42") >= 2 {
				fmt.Println("PASS: 终端回显正确（命令已执行）")
				fmt.Printf("  输出片段: %q\n", tail(output.String(), 160))
				return nil
			}
		}
	}
}

func tail(s string, n int) string {
	s = strings.ReplaceAll(s, "\r", "")
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func postJSON(client *http.Client, url, token string, body any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func getJSON(client *http.Client, url, token string, out any) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

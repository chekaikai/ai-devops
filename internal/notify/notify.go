// Package notify 把平台里产生的事件（目前是 AIOps 告警）推送到外部通知渠道。
//
// 与 settings 模块解耦：通知渠道的配置（webhook / SMTP / 企业微信机器人）由组装层
// 通过 ConfigFunc 注入，本包不认识 settings 表结构，只约定键名常量。
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/smtp"
	"strings"
	"sync"
	"time"
)

// 配置键名，与 settings 模块里的 KeyWebhookURL / KeySMTP* / KeyWecomBot 保持一致。
const (
	KeyWebhookURL = "webhook_url"
	KeySMTPHost   = "smtp_host"
	KeySMTPPort   = "smtp_port"
	KeySMTPUser   = "smtp_user"
	KeySMTPPass   = "smtp_pass"
	KeySMTPFrom   = "smtp_from"
	KeySMTPTo     = "smtp_to"
	KeyWecomBot   = "wecom_bot_key"
)

// ConfigFunc 返回当前全部通知配置（键 → 值）。由组装层注入，实时读库。
type ConfigFunc func(ctx context.Context) (map[string]string, error)

// Event 是一条待推送的告警通知。
type Event struct {
	Title      string
	Severity   string
	Target     string
	Evidence   string
	Suggestion string
}

// Notifier 负责把事件推送到已配置的渠道。并发安全，推送失败只记日志，不影响主流程。
type Notifier struct {
	cfg  ConfigFunc
	log  *slog.Logger
	http *http.Client
	mu   sync.Mutex
}

func New(cfg ConfigFunc, log *slog.Logger) *Notifier {
	return &Notifier{
		cfg:  cfg,
		log:  log,
		http: &http.Client{Timeout: 10 * time.Second},
	}
}

// Send 把一条事件推送到所有已配置的渠道。任何渠道失败都不会影响其它渠道。
func (n *Notifier) Send(ctx context.Context, ev Event) {
	if n.cfg == nil {
		return
	}
	values, err := n.cfg(ctx)
	if err != nil {
		n.log.Warn("读取通知配置失败，跳过推送", "reason", err)
		return
	}

	// 三种渠道各自独立 goroutine，互不阻塞、互不影响。
	var wg sync.WaitGroup
	if url := strings.TrimSpace(values[KeyWebhookURL]); url != "" {
		wg.Add(1)
		go func() { defer wg.Done(); n.sendWebhook(url, ev) }()
	}
	if key := strings.TrimSpace(values[KeyWecomBot]); key != "" {
		wg.Add(1)
		go func() { defer wg.Done(); n.sendWecom(key, ev) }()
	}
	if host := strings.TrimSpace(values[KeySMTPHost]); host != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n.sendMail(values, ev)
		}()
	}
	wg.Wait()
}

// sendWebhook 向通用 HTTP 回调 POST 一条 JSON。适合接告警平台 / 自建机器人。
func (n *Notifier) sendWebhook(url string, ev Event) {
	body, _ := json.Marshal(map[string]any{
		"severity":   ev.Severity,
		"title":      ev.Title,
		"target":     ev.Target,
		"evidence":   ev.Evidence,
		"suggestion": ev.Suggestion,
		"at":         time.Now().Format(time.RFC3339),
	})
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		n.log.Warn("构造 webhook 请求失败", "reason", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		n.log.Warn("webhook 推送失败", "reason", err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		n.log.Warn("webhook 返回非 2xx", "status", resp.StatusCode)
	}
}

// sendWecom 推送企业微信群机器人（markdown 消息）。
func (n *Notifier) sendWecom(key string, ev Event) {
	url := "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=" + key
	content := fmt.Sprintf("### ⚠️ %s\n> **严重级别**：%s\n> **目标**：%s\n> **证据**：%s\n> **建议**：%s",
		ev.Title, ev.Severity, ev.Target, ev.Evidence, ev.Suggestion)
	body, _ := json.Marshal(map[string]any{
		"msgtype":  "markdown",
		"markdown": map[string]any{"content": content},
	})
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		n.log.Warn("企业微信机器人推送失败", "reason", err)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		n.log.Warn("企业微信机器人返回非 2xx", "status", resp.StatusCode)
	}
}

// sendMail 用 SMTP 发送告警邮件。
func (n *Notifier) sendMail(values map[string]string, ev Event) {
	host := values[KeySMTPHost]
	port := values[KeySMTPPort]
	if port == "" {
		port = "587"
	}
	from := values[KeySMTPFrom]
	if from == "" {
		from = values[KeySMTPUser]
	}
	if from == "" {
		n.log.Warn("SMTP 发件人未配置，跳过邮件")
		return
	}
	to := strings.TrimSpace(values[KeySMTPTo]) // 收件人，未配置时告警到发件人自身
	if to == "" {
		to = from
	}
	recipients := []string{}
	for _, r := range strings.Split(to, ",") {
		if r = strings.TrimSpace(r); r != "" {
			recipients = append(recipients, r)
		}
	}
	if len(recipients) == 0 {
		n.log.Warn("SMTP 收件人为空，跳过邮件")
		return
	}

	subject := fmt.Sprintf("[%s] %s", ev.Severity, ev.Title)
	body := fmt.Sprintf("严重级别: %s\n目标: %s\n证据: %s\n建议: %s\n",
		ev.Severity, ev.Target, ev.Evidence, ev.Suggestion)

	msg := []byte("From: " + from + "\r\n" +
		"To: " + strings.Join(recipients, ", ") + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=UTF-8\r\n\r\n" +
		body)

	addr := host + ":" + port
	auth := smtp.PlainAuth("", values[KeySMTPUser], values[KeySMTPPass], host)
	if err := smtp.SendMail(addr, auth, from, recipients, msg); err != nil {
		n.log.Warn("SMTP 邮件发送失败", "reason", err)
	}
}

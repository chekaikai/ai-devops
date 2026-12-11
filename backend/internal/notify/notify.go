// Package notify 把平台里产生的事件（目前是 AIOps 告警）推送到外部通知渠道。
//
// 与 settings 模块解耦：通知渠道的配置（webhook / SMTP / 企业微信机器人）由组装层
// 通过 ConfigFunc 注入，本包不认识 settings 表结构，只约定键名常量。
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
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
	KeyWecomHook  = "wecom_webhook"
	KeyDingHook   = "dingtalk_webhook"
	KeyDingSecret = "dingtalk_secret"
	KeyFeishuHook = "feishu_webhook"
)

// Report 是一次巡检的汇总报告，用于发邮件 / 飞书 / 企业微信 / 钉钉。
type Report struct {
	GeneratedAt string
	Engine      string
	Scanned     int
	NewCount    int
	Resolved    int64
	DurationMS  int64
	Findings    []Event
}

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

	// mu 保护 lastSent。企业微信 / 钉钉群机器人都有「每分钟 20 条」的频控，
	// 一次巡检发现几十个新告警时，逐条推送会让后半部分直接被对方拒掉。
	mu       sync.Mutex
	lastSent map[string]time.Time
}

// channelMinInterval 是同一渠道两条单条告警之间的最小间隔（20 条/分钟）。
// 被限速跳过的单条告警不会丢信息：巡检结束时还会推送一份汇总报告。
const channelMinInterval = 3 * time.Second

func New(cfg ConfigFunc, log *slog.Logger) *Notifier {
	return &Notifier{
		cfg:      cfg,
		log:      log,
		http:     &http.Client{Timeout: 10 * time.Second},
		lastSent: make(map[string]time.Time),
	}
}

// allow 判断某个渠道此刻是否还能再发一条单条告警，并占用这个时隙。
func (n *Notifier) allow(channel string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()

	now := time.Now()
	if last, ok := n.lastSent[channel]; ok && now.Sub(last) < channelMinInterval {
		return false
	}
	n.lastSent[channel] = now
	return true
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
		go func() {
			defer wg.Done()
			if !n.allow("webhook") {
				n.log.Debug("webhook 触发限速，跳过单条告警", "title", ev.Title)
				return
			}
			if err := n.sendWebhook(url, ev); err != nil {
				n.log.Warn("webhook 推送失败", "reason", err)
			}
		}()
	}
	wecom := strings.TrimSpace(values[KeyWecomHook])
	if wecom == "" {
		wecom = strings.TrimSpace(values[KeyWecomBot])
	}
	if wecom != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !n.allow("wecom") {
				n.log.Debug("企业微信触发限速，跳过单条告警", "title", ev.Title)
				return
			}
			if err := n.sendWecom(wecom, ev); err != nil {
				n.log.Warn("企业微信推送失败", "reason", err)
			}
		}()
	}
	if hook := strings.TrimSpace(values[KeyDingHook]); hook != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !n.allow("dingtalk") {
				n.log.Debug("钉钉触发限速，跳过单条告警", "title", ev.Title)
				return
			}
			if err := n.sendDingtalk(hook, strings.TrimSpace(values[KeyDingSecret]), ev); err != nil {
				n.log.Warn("钉钉推送失败", "reason", err)
			}
		}()
	}
	if hook := strings.TrimSpace(values[KeyFeishuHook]); hook != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !n.allow("feishu") {
				n.log.Debug("飞书触发限速，跳过单条告警", "title", ev.Title)
				return
			}
			if err := n.sendFeishu(hook, ev); err != nil {
				n.log.Warn("飞书推送失败", "reason", err)
			}
		}()
	}
	if host := strings.TrimSpace(values[KeySMTPHost]); host != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := n.sendMail(values, ev); err != nil {
				n.log.Warn("邮件推送失败", "reason", err)
			}
		}()
	}
	wg.Wait()
}

// SendReport 把巡检汇总报告推送到已配置的邮件 / 飞书 / 企业微信 / 钉钉。
// 各渠道独立发送，失败只记日志。
func (n *Notifier) SendReport(ctx context.Context, rep Report) {
	if n.cfg == nil {
		return
	}
	values, err := n.cfg(ctx)
	if err != nil {
		n.log.Warn("读取通知配置失败，跳过巡检报告", "reason", err)
		return
	}
	subject := fmt.Sprintf("[巡检报告] %s · %d 项发现", rep.GeneratedAt, len(rep.Findings))
	var wg sync.WaitGroup

	if strings.TrimSpace(values[KeySMTPHost]) != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := n.sendMailReport(values, subject, reportHTML(rep)); err != nil {
				n.log.Warn("巡检报告邮件发送失败", "reason", err)
			}
		}()
	}
	if hook := strings.TrimSpace(values[KeyFeishuHook]); hook != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := n.sendFeishu(hook, Event{Title: subject, Evidence: reportText(rep)}); err != nil {
				n.log.Warn("巡检报告飞书发送失败", "reason", err)
			}
		}()
	}
	wecom := strings.TrimSpace(values[KeyWecomHook])
	if wecom == "" {
		wecom = strings.TrimSpace(values[KeyWecomBot])
	}
	if wecom != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := n.sendWecom(wecom, Event{Title: subject, Evidence: reportText(rep)}); err != nil {
				n.log.Warn("巡检报告企业微信发送失败", "reason", err)
			}
		}()
	}
	if hook := strings.TrimSpace(values[KeyDingHook]); hook != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := n.sendDingtalk(hook, strings.TrimSpace(values[KeyDingSecret]), Event{Title: subject, Evidence: reportText(rep)}); err != nil {
				n.log.Warn("巡检报告钉钉发送失败", "reason", err)
			}
		}()
	}
	wg.Wait()
}

func reportText(rep Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "扫描 %d 项，新增 %d，恢复 %d，耗时 %dms\n", rep.Scanned, rep.NewCount, rep.Resolved, rep.DurationMS)
	for i, f := range rep.Findings {
		if i >= 20 {
			b.WriteString("...\n")
			break
		}
		fmt.Fprintf(&b, "- [%s] %s（%s）\n", f.Severity, f.Title, f.Target)
	}
	return b.String()
}

func reportHTML(rep Report) string {
	rows := ""
	for _, f := range rep.Findings {
		rows += fmt.Sprintf("<tr><td>%s</td><td>%s</td><td>%s</td><td>%s</td></tr>",
			htmlEscape(f.Severity), htmlEscape(f.Title), htmlEscape(f.Target), htmlEscape(f.Suggestion))
	}
	if rows == "" {
		rows = `<tr><td colspan="4">本次巡检没有发现异常。</td></tr>`
	}
	return fmt.Sprintf(`<!doctype html><html><head><meta charset="utf-8"><style>
body{font:13px/1.6 -apple-system,"PingFang SC","Microsoft YaHei",sans-serif;color:#1f2937}
h1{font-size:20px}table{width:100%%;border-collapse:collapse;margin-top:12px}
th,td{border-bottom:1px solid #e5e7eb;padding:8px;text-align:left;font-size:12px}
th{background:#f8fafc}.muted{color:#6b7280}</style></head><body>
<h1>运维平台巡检报告</h1>
<p class="muted">生成时间：%s · 引擎：%s</p>
<p>扫描 %d 项 · 新增 %d · 恢复 %d · 耗时 %dms</p>
<table><thead><tr><th>级别</th><th>发现项</th><th>对象</th><th>建议</th></tr></thead><tbody>%s</tbody></table>
<p class="muted">本报告由运维管理平台 AIOps 自动生成。</p></body></html>`,
		htmlEscape(rep.GeneratedAt), htmlEscape(rep.Engine), rep.Scanned, rep.NewCount, rep.Resolved, rep.DurationMS, rows)
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

// sendMailReport 发送 HTML 巡检报告邮件。
func (n *Notifier) sendMailReport(values map[string]string, subject, html string) error {
	return n.deliverMail(values, subject, html, "text/html; charset=UTF-8")
}

// sendWebhook 向通用 HTTP 回调 POST 一条 JSON。适合接告警平台 / 自建机器人。
func (n *Notifier) sendWebhook(url string, ev Event) error {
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
		return fmt.Errorf("构造 webhook 请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		return fmt.Errorf("webhook 请求失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook 返回状态码 %d", resp.StatusCode)
	}
	return nil
}

// sendWecom 推送企业微信群机器人（markdown 消息）。
// target 可以是完整 Webhook，也可以只是旧配置里的 key。
func (n *Notifier) sendWecom(target string, ev Event) error {
	url := target
	if !strings.HasPrefix(target, "http") {
		url = "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=" + target
	}
	content := fmt.Sprintf("### ⚠️ %s\n> **严重级别**：%s\n> **目标**：%s\n> **证据**：%s\n> **建议**：%s",
		ev.Title, ev.Severity, ev.Target, ev.Evidence, ev.Suggestion)
	body, _ := json.Marshal(map[string]any{
		"msgtype":  "markdown",
		"markdown": map[string]any{"content": content},
	})
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("构造企业微信请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		return fmt.Errorf("企业微信推送失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("企业微信返回状态码 %d", resp.StatusCode)
	}
	// 企业微信即使 HTTP 200 也可能业务失败（errcode != 0）。
	var r struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&r)
	if r.ErrCode != 0 {
		return fmt.Errorf("企业微信返回错误 %d: %s", r.ErrCode, r.ErrMsg)
	}
	return nil
}

// sendDingtalk 推送钉钉群机器人；secret 非空时按钉钉加签规则签名。
func (n *Notifier) sendDingtalk(hook, secret string, ev Event) error {
	endpoint := hook
	if secret != "" {
		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(ts + "\n" + secret))
		sign := url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		sep := "?"
		if strings.Contains(endpoint, "?") {
			sep = "&"
		}
		endpoint = endpoint + sep + "timestamp=" + ts + "&sign=" + sign
	}
	content := fmt.Sprintf("### ⚠️ %s\n\n> **级别**：%s\n\n> **目标**：%s\n\n> **证据**：%s\n\n> **建议**：%s",
		ev.Title, ev.Severity, ev.Target, ev.Evidence, ev.Suggestion)
	body, _ := json.Marshal(map[string]any{
		"msgtype":  "markdown",
		"markdown": map[string]any{"title": ev.Title, "text": content},
	})
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("构造钉钉请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		return fmt.Errorf("钉钉推送失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("钉钉返回状态码 %d", resp.StatusCode)
	}
	var r struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&r)
	if r.ErrCode != 0 {
		return fmt.Errorf("钉钉返回错误 %d: %s", r.ErrCode, r.ErrMsg)
	}
	return nil
}

// sendFeishu 推送飞书群机器人文本消息。
func (n *Notifier) sendFeishu(hook string, ev Event) error {
	text := fmt.Sprintf("【%s】%s\n目标：%s\n证据：%s\n建议：%s", ev.Severity, ev.Title, ev.Target, ev.Evidence, ev.Suggestion)
	body, _ := json.Marshal(map[string]any{
		"msg_type": "text",
		"content":  map[string]any{"text": text},
	})
	req, err := http.NewRequest(http.MethodPost, hook, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("构造飞书请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		return fmt.Errorf("飞书推送失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("飞书返回状态码 %d", resp.StatusCode)
	}
	return nil
}

// sendMail 用 SMTP 发送告警邮件。
func (n *Notifier) sendMail(values map[string]string, ev Event) error {
	subject := fmt.Sprintf("[%s] %s", ev.Severity, ev.Title)
	body := fmt.Sprintf("严重级别: %s\n目标: %s\n证据: %s\n建议: %s\n",
		ev.Severity, ev.Target, ev.Evidence, ev.Suggestion)
	return n.deliverMail(values, subject, body, "text/plain; charset=UTF-8")
}

// deliverMail 负责 SMTP 连接与投递，正文可以是纯文本或 HTML。
func (n *Notifier) deliverMail(values map[string]string, subject, body, contentType string) error {
	host := strings.TrimSpace(values[KeySMTPHost])
	if host == "" {
		return fmt.Errorf("SMTP 服务器未配置")
	}
	port := values[KeySMTPPort]
	if port == "" {
		port = "465"
	}
	from := values[KeySMTPFrom]
	if from == "" {
		from = values[KeySMTPUser]
	}
	if from == "" {
		return fmt.Errorf("SMTP 发件人未配置")
	}
	to := strings.TrimSpace(values[KeySMTPTo])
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
		return fmt.Errorf("SMTP 收件人为空")
	}
	msg := []byte("From: " + from + "\r\n" +
		"To: " + strings.Join(recipients, ", ") + "\r\n" +
		"Subject: " + subject + "\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: " + contentType + "\r\n\r\n" +
		body)

	addr := host + ":" + port
	if port == "465" {
		return sendMailTLS(addr, host, values[KeySMTPUser], values[KeySMTPPass], from, recipients, msg)
	}
	auth := smtp.PlainAuth("", values[KeySMTPUser], values[KeySMTPPass], host)
	if err := smtp.SendMail(addr, auth, from, recipients, msg); err != nil {
		return fmt.Errorf("SMTP 发送失败: %w", err)
	}
	return nil
}

// sendMailTLS 用隐式 TLS（SMTPS，常见于 QQ/163 的 465 端口）发送邮件。
func sendMailTLS(addr, host, user, pass, from string, to []string, msg []byte) error {
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", addr, &tls.Config{ServerName: host})
	if err != nil {
		return fmt.Errorf("SMTP TLS 连接失败: %w", err)
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return fmt.Errorf("SMTP 客户端初始化失败: %w", err)
	}
	defer func() { _ = client.Close() }()
	if err := client.Auth(smtp.PlainAuth("", user, pass, host)); err != nil {
		return fmt.Errorf("SMTP 认证失败: %w", err)
	}
	if err := client.Mail(from); err != nil {
		return fmt.Errorf("SMTP MAIL FROM 失败: %w", err)
	}
	for _, rcpt := range to {
		if err := client.Rcpt(rcpt); err != nil {
			return fmt.Errorf("SMTP RCPT %s 失败: %w", rcpt, err)
		}
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("SMTP DATA 失败: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		_ = w.Close()
		return fmt.Errorf("SMTP 写入正文失败: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("SMTP 结束正文失败: %w", err)
	}
	return client.Quit()
}

// TestChannel 向指定渠道发送一条测试消息，返回明确错误供界面展示。
// channel 取值：webhook / wecom / smtp。
func (n *Notifier) TestChannel(ctx context.Context, channel string) error {
	if n.cfg == nil {
		return fmt.Errorf("通知器未初始化")
	}
	values, err := n.cfg(ctx)
	if err != nil {
		return fmt.Errorf("读取通知配置失败: %w", err)
	}

	ev := Event{
		Title:      "测试通知",
		Severity:   "info",
		Target:     "devops 平台",
		Evidence:   "这是一条测试消息，用于验证通知渠道连通性。",
		Suggestion: "若收到此消息，说明该渠道配置正确。",
	}

	switch channel {
	case "webhook":
		url := strings.TrimSpace(values[KeyWebhookURL])
		if url == "" {
			return fmt.Errorf("webhook 地址未配置")
		}
		return n.sendWebhook(url, ev)
	case "wecom":
		target := strings.TrimSpace(values[KeyWecomHook])
		if target == "" {
			target = strings.TrimSpace(values[KeyWecomBot])
		}
		if target == "" {
			return fmt.Errorf("企业微信机器人 Webhook 未配置")
		}
		return n.sendWecom(target, ev)
	case "dingtalk":
		hook := strings.TrimSpace(values[KeyDingHook])
		if hook == "" {
			return fmt.Errorf("钉钉机器人 Webhook 未配置")
		}
		return n.sendDingtalk(hook, strings.TrimSpace(values[KeyDingSecret]), ev)
	case "feishu":
		hook := strings.TrimSpace(values[KeyFeishuHook])
		if hook == "" {
			return fmt.Errorf("飞书机器人 Webhook 未配置")
		}
		return n.sendFeishu(hook, ev)
	case "smtp":
		return n.sendMail(values, ev)
	default:
		return fmt.Errorf("未知渠道：%s", channel)
	}
}

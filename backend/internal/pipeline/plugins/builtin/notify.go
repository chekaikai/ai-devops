package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/notify"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

// NotifyFunc 发送一条平台通知（对接 settings 里的邮件 / 飞书 / 钉钉 / 企业微信 / Webhook）。
type NotifyFunc func(ctx context.Context, ev notify.Event)

type notifyPlugin struct {
	send NotifyFunc
}

// RegisterNotify 注册内置通知插件（notify），直接复用平台通知通道，无需额外 Runner 镜像。
func RegisterNotify(reg *plugins.Registry, send NotifyFunc) error {
	p := notifyPlugin{send: send}
	if err := reg.Register(p); err != nil {
		return err
	}
	return reg.Describe(p.Name(), p.Version(), "通过平台已配置的邮件 / 飞书 / 企微 / Webhook 渠道发送通知", "通知")
}

func (notifyPlugin) Name() string    { return "notify" }
func (notifyPlugin) Version() string { return "v1" }

func (p notifyPlugin) Execute(ctx context.Context, input map[string]any) (map[string]any, error) {
	return p.ExecuteStream(ctx, input, func(string) {})
}

func (p notifyPlugin) ExecuteStream(ctx context.Context, input map[string]any, log func(string)) (map[string]any, error) {
	if p.send == nil {
		return nil, fmt.Errorf("通知服务未启用")
	}
	str := func(key string) string { v, _ := input[key].(string); return strings.TrimSpace(v) }
	title := str("title")
	message := str("message")
	if title == "" {
		title = "流水线通知"
	}
	if message == "" {
		return nil, fmt.Errorf("需要填写通知内容（message）")
	}
	severity := str("severity")
	if severity == "" {
		severity = "info"
	}
	target := str("target")
	suggestion := str("suggestion")

	log(fmt.Sprintf("发送通知 [%s] %s", severity, title))
	p.send(ctx, notify.Event{
		Title:      title,
		Severity:   severity,
		Target:     target,
		Evidence:   message,
		Suggestion: suggestion,
	})
	log("通知已投递到已启用的通知渠道")
	return map[string]any{"notified": true, "title": title}, nil
}

package settings

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

// 配置键名常量。
//
// 只保留「真的会生效」的键：早年的 adapter_mode / metrics_backend /
// access_token_ttl 等配置只是落库展示，运行时其实读的是环境变量，
// 改了没有任何效果。这类「假开关」已经移除，避免运维误以为改了配置。
const (
	// 通知 / 告警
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

	// 自动巡检：开关 + 间隔（分钟）。
	KeyAIOpsAutoEnabled  = "aiops_auto_enabled"
	KeyAIOpsScanInterval = "aiops_scan_interval"

	// 智能助手：是否允许助手生成发布类变更提案（默认关闭）。
	KeyAssistantWriteEnabled = "assistant_write_enabled"
)

// Definition 描述一个配置项如何展示与校验。
type Definition struct {
	Key         string   // 存储键
	Label       string   // 展示名
	Description string   // 说明
	Kind        string   // text | password | number | select | switch
	Options     []string // select 的可选值
	Default     string   // 默认值
	Secret      bool     // 敏感项：不回传明文，前端显示「已配置」
}

// Group 是一组配置。
type Group struct {
	Key    string       `json:"key"`
	Label  string       `json:"label"`
	Fields []Definition `json:"fields"`
}

// Groups 定义当前仍然生效的配置分组。
//
// 界面语言已移到右上角账户菜单，设置页只保留通知渠道
// （notify 模块每次发送前读这份配置）。
var Groups = []Group{
	{
		Key:   "email",
		Label: "邮件通知（QQ / 163 邮箱）",
		Fields: []Definition{
			{Key: KeySMTPHost, Label: "SMTP 服务器", Description: "QQ 邮箱填 smtp.qq.com；163 填 smtp.163.com", Kind: "text", Default: ""},
			{Key: KeySMTPPort, Label: "SMTP 端口", Description: "QQ/163 邮箱通常 465(SSL)；也支持 587(STARTTLS)", Kind: "number", Default: "465"},
			{Key: KeySMTPUser, Label: "SMTP 账号", Description: "完整邮箱地址，如 123456@qq.com", Kind: "text", Default: ""},
			{Key: KeySMTPPass, Label: "SMTP 授权码", Description: "QQ/163 邮箱需使用「授权码」，不是登录密码（加密存储）", Kind: "password", Default: "", Secret: true},
			{Key: KeySMTPFrom, Label: "发件人", Description: "告警邮件 From，一般与 SMTP 账号一致", Kind: "text", Default: ""},
			{Key: KeySMTPTo, Label: "收件人", Description: "告警邮件接收地址，多个用逗号分隔", Kind: "text", Default: ""},
		},
	},
	{
		Key:   "wecom",
		Label: "企业微信机器人",
		Fields: []Definition{
			{Key: KeyWecomHook, Label: "Webhook 地址", Description: "群机器人完整 Webhook（加密存储）", Kind: "password", Default: "", Secret: true},
			{Key: KeyWecomBot, Label: "机器人 Key（兼容旧配置）", Description: "只填 key 也可，平台会拼成企业微信 Webhook", Kind: "password", Default: "", Secret: true},
		},
	},
	{
		Key:   "dingtalk",
		Label: "钉钉机器人",
		Fields: []Definition{
			{Key: KeyDingHook, Label: "Webhook 地址", Description: "钉钉群机器人完整 Webhook（加密存储）", Kind: "password", Default: "", Secret: true},
			{Key: KeyDingSecret, Label: "加签密钥", Description: "安全设置选「加签」时填写；不填则按关键词模式发送", Kind: "password", Default: "", Secret: true},
		},
	},
	{
		Key:   "feishu",
		Label: "飞书机器人",
		Fields: []Definition{
			{Key: KeyFeishuHook, Label: "Webhook 地址", Description: "飞书群机器人完整 Webhook（加密存储）", Kind: "password", Default: "", Secret: true},
		},
	},
	{
		Key:   "inspection",
		Label: "自动巡检",
		Fields: []Definition{
			{Key: KeyAIOpsAutoEnabled, Label: "自动巡检开关", Description: "打开后按下方间隔自动巡检并推送告警", Kind: "switch", Default: "true"},
			{Key: KeyAIOpsScanInterval, Label: "巡检间隔（分钟）", Description: "平台每隔多少分钟自动巡检一次。修改后约 30 秒生效", Kind: "number", Default: "5"},
		},
	},
	{
		Key:   "webhook",
		Label: "通用 Webhook",
		Fields: []Definition{
			{Key: KeyWebhookURL, Label: "Webhook 地址", Description: "发布/告警事件以 JSON POST 推送到该地址", Kind: "text", Default: ""},
		},
	},
	{
		Key:   "assistant",
		Label: "智能助手",
		Fields: []Definition{
			{
				Key:         KeyAssistantWriteEnabled,
				Label:       "允许助手发起变更",
				Description: "开启后助手可生成发布 / 快速发布 / 回滚 / 取消 / 重试的提案；必须由用户在对话里点「确认执行」才会下发，且仅管理员与运维可用",
				Kind:        "switch",
				Default:     "false",
			},
		},
	},
}

// Service 是全局设置服务。
type Service struct {
	repo *Repository
	log  *slog.Logger

	// TestNotify 由装配层注入，用于向指定渠道发送测试通知。nil 时测试接口返回未启用。
	TestNotify func(ctx context.Context, channel string) error
}

func NewService(repo *Repository, log *slog.Logger) *Service {
	return &Service{repo: repo, log: log}
}

// View 是返回给前端的设置视图：分组 + 当前值 + 校验元数据。
type View struct {
	Groups []GroupView `json:"groups"`
}

type GroupView struct {
	Key    string      `json:"key"`
	Label  string      `json:"label"`
	Fields []FieldView `json:"fields"`
}

type FieldView struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Kind        string   `json:"kind"`
	Options     []string `json:"options,omitempty"`
	Value       string   `json:"value"`
	Secret      bool     `json:"secret"`
	Configured  bool     `json:"configured"` // 敏感项是否已配置
}

// Get 返回当前设置视图。敏感项不返回明文，只返回「已配置」标记。
func (s *Service) Get(ctx context.Context) (View, error) {
	values, err := s.repo.All(ctx)
	if err != nil {
		return View{}, err
	}

	view := View{Groups: make([]GroupView, 0, len(Groups))}
	for _, g := range Groups {
		gv := GroupView{Key: g.Key, Label: g.Label, Fields: make([]FieldView, 0, len(g.Fields))}
		for _, f := range g.Fields {
			v, ok := values[f.Key]
			if !ok {
				v = f.Default
			}
			fv := FieldView{
				Key: f.Key, Label: f.Label, Description: f.Description,
				Kind: f.Kind, Options: f.Options, Secret: f.Secret,
			}
			if f.Secret {
				fv.Value = ""
				fv.Configured = strings.TrimSpace(v) != ""
			} else {
				fv.Value = v
			}
			gv.Fields = append(gv.Fields, fv)
		}
		view.Groups = append(view.Groups, gv)
	}
	return view, nil
}

// UpdateInput 是一次更新请求：只提交要改的键值对。
type UpdateInput struct {
	Values map[string]string `json:"values"`
}

// Update 写入一批配置。敏感项传空串表示「不修改」。
func (s *Service) Update(ctx context.Context, in UpdateInput, actor identity.User) error {
	if len(in.Values) == 0 {
		return httpapi.Validation("没有要保存的设置", nil)
	}

	// 白名单校验：只接受已知键，防止往表里塞任意键。
	known := make(map[string]bool)
	for _, g := range Groups {
		for _, f := range g.Fields {
			known[f.Key] = true
		}
	}

	toSave := make(map[string]string)
	for k, v := range in.Values {
		if !known[k] {
			return httpapi.Validation(fmt.Sprintf("未知设置项：%s", k), nil)
		}
		// 敏感项留空表示不修改，跳过写入。
		if _, secret := secretField(k); secret && strings.TrimSpace(v) == "" {
			continue
		}
		toSave[k] = v
	}

	if len(toSave) == 0 {
		return httpapi.Validation("没有需要保存的设置", nil)
	}

	if err := s.repo.Upsert(ctx, toSave); err != nil {
		return err
	}
	s.log.Info("全局设置已更新", "actor", actor.Name, "keys", strings.Join(keysOf(toSave), ","))
	return nil
}

// secretField 返回指定键的定义及其是否敏感。
func secretField(key string) (Definition, bool) {
	def, ok := definitionOf(key)
	return def, ok && def.Secret
}

// definitionOf 查找配置项定义。
func definitionOf(key string) (Definition, bool) {
	for _, g := range Groups {
		for _, f := range g.Fields {
			if f.Key == key {
				return f, true
			}
		}
	}
	return Definition{}, false
}

// Value 返回单个配置项的当前值，未显式设置时返回定义里的默认值。
//
// 其他模块用它做运行时开关（例如「允许助手发起变更」），改完立即生效。
func (s *Service) Value(ctx context.Context, key string) string {
	value, ok, err := s.repo.Get(ctx, key)
	if err != nil {
		s.log.Warn("读取设置失败，使用默认值", "key", key, "error", err)
	}
	if ok {
		return value
	}
	if def, found := definitionOf(key); found {
		return def.Default
	}
	return ""
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestNotification 向指定渠道发送一条测试通知，返回明确错误。
func (s *Service) TestNotification(ctx context.Context, channel string) error {
	if s.TestNotify == nil {
		return httpapi.Upstream("通知通道未启用", nil)
	}
	if err := s.TestNotify(ctx, channel); err != nil {
		return httpapi.Upstream("测试通知发送失败", err)
	}
	return nil
}

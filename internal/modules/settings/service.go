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
const (
	// 系统运行
	KeyAdapterMode      = "adapter_mode"
	KeyMetricsBackend   = "metrics_backend"
	KeyConfigDeployMode = "config_deploy_backend"
	KeyPlatformBuild    = "platform_build"

	// 平台信息
	KeyPlatformName = "platform_name"
	KeyPlatformLogo = "platform_logo"
	KeyDefaultEnv   = "default_env"
	KeyLanguage     = "language"

	// 安全 / 鉴权
	KeyAccessTokenTTL      = "access_token_ttl"
	KeyRefreshTokenTTLDays = "refresh_token_ttl_days"
	KeyAllowRegistration   = "allow_registration"
	KeyCORSOrigins         = "cors_origins"

	// 通知 / 告警
	KeyWebhookURL = "webhook_url"
	KeySMTPHost   = "smtp_host"
	KeySMTPPort   = "smtp_port"
	KeySMTPUser   = "smtp_user"
	KeySMTPPass   = "smtp_pass"
	KeySMTPFrom   = "smtp_from"
	KeySMTPTo     = "smtp_to"
	KeyWecomBot   = "wecom_bot_key"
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

// Groups 定义四类配置的元数据。
var Groups = []Group{
	{
		Key:   "runtime",
		Label: "系统运行",
		Fields: []Definition{
			{Key: KeyAdapterMode, Label: "适配器模式", Description: "mock 为模拟数据，real 为真实执行（需补齐外部系统配置）", Kind: "select", Options: []string{"mock", "real"}, Default: "mock"},
			{Key: KeyMetricsBackend, Label: "指标数据源", Description: "auto 自动探测，可强制指定 mock / prometheus / ssh", Kind: "select", Options: []string{"auto", "mock", "prometheus", "ssh"}, Default: "auto"},
			{Key: KeyConfigDeployMode, Label: "配置下发后端", Description: "ansible / ssh 直连 / mock 模拟", Kind: "select", Options: []string{"ansible", "ssh", "mock"}, Default: "mock"},
			{Key: KeyPlatformBuild, Label: "平台内构建", Description: "kaniko 走平台级 CI/CD，off 回落 Jenkins/mock", Kind: "select", Options: []string{"off", "kaniko"}, Default: "off"},
		},
	},
	{
		Key:   "platform",
		Label: "平台信息",
		Fields: []Definition{
			{Key: KeyPlatformName, Label: "平台名称", Description: "显示在登录页与侧边栏", Kind: "text", Default: "devops运维平台"},
			{Key: KeyPlatformLogo, Label: "平台 Logo 文字", Description: "侧边栏 Logo 角标里的短文字", Kind: "text", Default: "OP"},
			{Key: KeyDefaultEnv, Label: "默认环境", Description: "新建发布时预选的环境", Kind: "text", Default: "prod"},
			{Key: KeyLanguage, Label: "界面语言", Description: "平台界面显示语言", Kind: "select", Options: []string{"中文", "English"}, Default: "中文"},
		},
	},
	{
		Key:   "security",
		Label: "安全 / 鉴权",
		Fields: []Definition{
			{Key: KeyAccessTokenTTL, Label: "访问令牌有效期", Description: "Access Token 有效期，形如 15m / 1h", Kind: "text", Default: "15m"},
			{Key: KeyRefreshTokenTTLDays, Label: "刷新令牌有效期(天)", Description: "Refresh Token 可续期的天数", Kind: "number", Default: "7"},
			{Key: KeyAllowRegistration, Label: "允许注册", Description: "是否开放自助注册", Kind: "switch", Default: "false"},
			{Key: KeyCORSOrigins, Label: "CORS 白名单", Description: "逗号分隔的允许来源", Kind: "text", Default: "http://localhost:8081,http://localhost:5174"},
		},
	},
	{
		Key:   "notify",
		Label: "通知 / 告警",
		Fields: []Definition{
			{Key: KeyWebhookURL, Label: "Webhook 地址", Description: "发布/告警事件推送的 HTTP 回调", Kind: "text", Default: ""},
			{Key: KeySMTPHost, Label: "SMTP 服务器", Description: "邮件告警的发件服务器", Kind: "text", Default: ""},
			{Key: KeySMTPPort, Label: "SMTP 端口", Description: "通常 465(SSL) 或 587", Kind: "number", Default: "587"},
			{Key: KeySMTPUser, Label: "SMTP 账号", Description: "发件账号", Kind: "text", Default: ""},
			{Key: KeySMTPPass, Label: "SMTP 密码", Description: "发件密码（加密存储，不回传）", Kind: "password", Default: "", Secret: true},
			{Key: KeySMTPFrom, Label: "发件人", Description: "告警邮件的 From 地址", Kind: "text", Default: ""},
			{Key: KeySMTPTo, Label: "收件人", Description: "告警邮件接收地址，多个用逗号分隔", Kind: "text", Default: ""},
			{Key: KeyWecomBot, Label: "企业微信机器人 Key", Description: "群机器人 Webhook 的 key 部分（加密存储）", Kind: "password", Default: "", Secret: true},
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
	for _, g := range Groups {
		for _, f := range g.Fields {
			if f.Key == key {
				return f, f.Secret
			}
		}
	}
	return Definition{}, false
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

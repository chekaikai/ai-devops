package builtin

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/modules/connectivity"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

// VMGroupResolver 按主机组名返回组内全部可连接主机。
type VMGroupResolver func(ctx context.Context, group string) ([]connectivity.Host, error)

type deployVMPlugin struct {
	lock         deploy.TargetLocker
	resolveHost  deploy.HostResolver
	resolveGroup VMGroupResolver
}

// RegisterVMDeployment 注册面向纳管主机 / 虚拟机的 SSH 发布插件（deploy-vm）。
func RegisterVMDeployment(reg *plugins.Registry, resolveHost deploy.HostResolver, resolveGroup VMGroupResolver, lockers ...deploy.TargetLocker) error {
	p := deployVMPlugin{resolveHost: resolveHost, resolveGroup: resolveGroup}
	if len(lockers) > 0 {
		p.lock = lockers[0]
	}
	if err := reg.Register(p); err != nil {
		return err
	}
	return reg.Describe(p.Name(), p.Version(), "通过 SSH 发布到纳管主机或主机组（支持 Docker / Jar / 二进制 / 脚本）", "主机 / 虚拟机")
}

func (deployVMPlugin) Name() string    { return "deploy-vm" }
func (deployVMPlugin) Version() string { return "v1" }

func (p deployVMPlugin) Execute(ctx context.Context, input map[string]any) (map[string]any, error) {
	return p.ExecuteStream(ctx, input, func(string) {})
}

func (p deployVMPlugin) ExecuteStream(ctx context.Context, input map[string]any, log func(string)) (map[string]any, error) {
	str := func(key string) string { v, _ := input[key].(string); return strings.TrimSpace(v) }

	hostRefs := parseStringList(input["hostIds"])
	hostGroup := str("hostGroup")
	deployCmd := str("deployCmd")
	restartCmd := str("restartCmd")
	healthCmd := str("healthCmd")
	healthURL := str("healthUrl")
	image := str("image")
	serviceName := str("service")
	version := str("version")
	env := str("env")
	port := parsePort(input["port"])

	if deployCmd == "" {
		return nil, fmt.Errorf("需要配置部署命令（deployCmd）")
	}
	if len(hostRefs) == 0 && hostGroup == "" {
		return nil, fmt.Errorf("请至少选择一台目标主机（hostIds）或指定主机组（hostGroup）")
	}
	if image != "" {
		if err := deploy.ValidateImageReference(image); err != nil {
			return nil, err
		}
	}

	// 把 hostIds 与 hostGroup 解析成统一的主机列表（按 IP 去重）。
	resolved := make([]deploy.VMHost, 0, len(hostRefs))
	byID := map[string]deploy.VMHost{}
	seenIP := map[string]bool{}
	addHost := func(h deploy.VMHost) {
		if h.IP != "" && seenIP[h.IP] {
			return
		}
		if h.IP != "" {
			seenIP[h.IP] = true
		}
		key := h.ID
		if key == "" {
			key = h.Name
		}
		if key == "" {
			key = h.IP
		}
		h.ID = key
		byID[key] = h
		resolved = append(resolved, h)
	}

	for _, ref := range hostRefs {
		if p.resolveHost == nil {
			return nil, fmt.Errorf("主机解析器未配置")
		}
		h, err := p.resolveHost(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("解析目标主机 %q 失败：%w", ref, err)
		}
		addHost(h)
	}
	if hostGroup != "" {
		if p.resolveGroup == nil {
			return nil, fmt.Errorf("主机组解析器未配置")
		}
		groupHosts, err := p.resolveGroup(ctx, hostGroup)
		if err != nil {
			return nil, fmt.Errorf("解析主机组 %q 失败：%w", hostGroup, err)
		}
		if len(groupHosts) == 0 && len(resolved) == 0 {
			return nil, fmt.Errorf("主机组 %q 下没有可用主机", hostGroup)
		}
		for _, gh := range groupHosts {
			addHost(deploy.VMHost{ID: gh.Name, Name: gh.Name, IP: gh.IP, Credentials: gh.Cred})
		}
	}
	if len(resolved) == 0 {
		return nil, fmt.Errorf("未匹配到任何可发布的目标主机")
	}

	if p.lock != nil {
		keys := []string{}
		for _, host := range resolved {
			keys = append(keys, deploy.HostKey(host.IP))
		}
		unlock, lockErr := p.lock(ctx, keys...)
		if lockErr != nil {
			return nil, lockErr
		}
		defer unlock()
	}
	ids := make([]string, 0, len(resolved))
	names := make([]string, 0, len(resolved))
	for _, h := range resolved {
		ids = append(ids, h.ID)
		names = append(names, h.Name)
	}

	target := deploy.Target{
		Type:         deploy.TypeVM,
		HostIDs:      ids,
		AnsibleGroup: hostGroup,
		DeployCmd:    deployCmd,
		RestartCmd:   restartCmd,
		HealthURL:    healthURL,
	}
	req := deploy.Request{
		ServiceKey: serviceName,
		Version:    version,
		Env:        env,
		Image:      image,
		Port:       port,
		HealthURL:  healthURL,
		Target:     target,
	}

	deployer := deploy.NewVMDeployer(func(_ context.Context, id string) (deploy.VMHost, error) {
		h, ok := byID[id]
		if !ok {
			return deploy.VMHost{}, fmt.Errorf("主机 %s 未找到", id)
		}
		return h, nil
	})

	if err := deployer.Apply(ctx, req, log); err != nil {
		return nil, err
	}
	if restartCmd != "" {
		if err := deployer.Rollout(ctx, req, log); err != nil {
			return nil, err
		}
	}
	if healthURL != "" {
		if err := deployer.Verify(ctx, req, log); err != nil {
			return nil, err
		}
	}
	if healthCmd != "" {
		for _, h := range resolved {
			script := target.Render(healthCmd, req)
			log(fmt.Sprintf("健康检查 %s (%s)：%s", h.Name, h.IP, script))
			out, err := connectivity.Exec(ctx, h.IP, h.Credentials, script)
			if strings.TrimSpace(out) != "" {
				log(strings.TrimSpace(out))
			}
			if err != nil {
				return nil, fmt.Errorf("主机 %s(%s) 健康检查失败：%w", h.Name, h.IP, err)
			}
		}
	}

	return map[string]any{
		"hosts":    names,
		"image":    image,
		"strategy": "vm",
	}, nil
}

// parseStringList 兼容字符串数组与逗号/换行分隔的字符串。
func parseStringList(v any) []string {
	switch raw := v.(type) {
	case []string:
		out := make([]string, 0, len(raw))
		for _, s := range raw {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok {
				if t := strings.TrimSpace(s); t != "" {
					out = append(out, t)
				}
			}
		}
		return out
	case string:
		raw = strings.ReplaceAll(raw, "\r\n", "\n")
		parts := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' })
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if t := strings.TrimSpace(p); t != "" {
				out = append(out, t)
			}
		}
		return out
	default:
		return nil
	}
}

func parsePort(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	case string:
		p, _ := strconv.Atoi(strings.TrimSpace(n))
		return p
	default:
		return 0
	}
}

package configs

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/modules/connectivity"
	"github.com/pcxx/ops-platform/internal/ports"
)

// HostResolver 把「主机组名」映射为可连接的目标主机列表。
// 由装配层注入：configs 模块不 import hosts，保持依赖方向单向。
type HostResolver func(ctx context.Context, group string) ([]connectivity.Host, error)

// SSHPush 是配置下发的 SSH 直连实现，不依赖 Ansible。
//
// 与 ansible.Real 一样实现 ports.Automation，但它的「Playbook」参数不再有意义：
// 而是把 req.Content 写到目标主机的 req.FilePath，再执行 reload。
// 这样配置管理可以脱离 Ansible，只用平台已纳管的 SSH 凭据就完成下发。
type SSHPush struct {
	resolve   HostResolver
	targetDir string
	reloadCmd string
	timeout   time.Duration
	log       func(string) // 预留：逐行回传日志（与 SSE 对齐），暂未接入
}

// NewSSHPush 构造 SSH 直连下发器。
// resolve 为 nil 表示未装配主机解析器，RunPlaybook 会直接报错（而不是静默假装成功）。
func NewSSHPush(resolve HostResolver, targetDir, reloadCmd string, timeout time.Duration) *SSHPush {
	if strings.TrimSpace(targetDir) == "" {
		targetDir = "/etc/{{service}}/conf.d"
	}
	if strings.TrimSpace(reloadCmd) == "" {
		reloadCmd = "sudo systemctl reload {{service}}"
	}
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	return &SSHPush{resolve: resolve, targetDir: targetDir, reloadCmd: reloadCmd, timeout: timeout}
}

// RunPlaybook 将 req.Content 推送到 req.Limit 指定主机组内的每一台主机。
func (s *SSHPush) RunPlaybook(ctx context.Context, req ports.PlaybookRequest) (ports.PlaybookResult, error) {
	if s.resolve == nil {
		return ports.PlaybookResult{Status: "failed"}, fmt.Errorf("SSH 直连下发未装配主机解析器")
	}
	if strings.TrimSpace(req.Content) == "" {
		return ports.PlaybookResult{Status: "failed"}, fmt.Errorf("下发内容为空，拒绝执行")
	}
	if strings.TrimSpace(req.Limit) == "" {
		return ports.PlaybookResult{Status: "failed"}, fmt.Errorf("未指定目标主机组")
	}

	hosts, err := s.resolve(ctx, req.Limit)
	if err != nil {
		return ports.PlaybookResult{Status: "failed", Output: err.Error()}, err
	}
	if len(hosts) == 0 {
		return ports.PlaybookResult{Status: "failed"},
			fmt.Errorf("主机组 %s 下没有纳管主机，无法下发", req.Limit)
	}

	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	var out strings.Builder
	service := strings.TrimSpace(req.ExtraVars["SERVICE_KEY"])
	env := strings.TrimSpace(req.ExtraVars["ENV"])
	name := strings.TrimSpace(req.ExtraVars["CONFIG_NAME"])
	version := strings.TrimSpace(req.ExtraVars["CONFIG_VERSION"])

	remotePath := renderPath(s.targetDir, req.FilePath, service, env, name)

	okCount := 0
	for _, h := range hosts {
		fmt.Fprintf(&out, "TASK [push config %s → %s] %s\n", name, h.Name, strings.Repeat("*", 12))
		// 用 heredoc 写入，避免转义注入；先确保目录存在。
		script := fmt.Sprintf("mkdir -p %q && cat > %q <<'CONFIG_EOF'\n%s\nCONFIG_EOF\n%s\n",
			dirOf(remotePath), remotePath, req.Content, renderReload(s.reloadCmd, service, env))
		if _, err := connectivity.Exec(ctx, h.IP, h.Cred, script); err != nil {
			fmt.Fprintf(&out, "failed: [%s] %v\n\n", h.Name, err)
			continue
		}
		okCount++
		fmt.Fprintf(&out, "changed: [%s]\n\n", h.Name)
	}

	status := "success"
	if okCount != len(hosts) {
		status = "failed"
	}
	fmt.Fprintf(&out, "RECAP %s\n", strings.Repeat("*", 44))
	fmt.Fprintf(&out, "成功 %d/%d 台，版本 v%s\n", okCount, len(hosts), version)

	return ports.PlaybookResult{
		Status: status,
		TaskID: fmt.Sprintf("ssh-%d", time.Now().UnixMilli()),
		Output: out.String(),
	}, nil
}

// renderPath 计算配置在目标主机上的完整落盘路径。
// req.FilePath 优先（完整路径）；否则用 targetDir + 配置名拼。
func renderPath(targetDir, filePath, service, env, name string) string {
	fp := strings.TrimSpace(filePath)
	if fp != "" {
		return renderVars(fp, service, env)
	}
	dir := renderVars(strings.TrimSpace(targetDir), service, env)
	if name == "" {
		name = "config"
	}
	return strings.TrimRight(dir, "/") + "/" + name
}

func renderReload(cmd, service, env string) string {
	return renderVars(cmd, service, env)
}

func renderVars(s, service, env string) string {
	r := strings.NewReplacer("{{service}}", service, "{{env}}", env)
	return r.Replace(s)
}

// dirOf 返回路径的目录部分（用于 mkdir -p）。
func dirOf(p string) string {
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[:idx]
	}
	return "."
}

package ansible

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/ports"
)

// Real 通过本机 ansible-playbook 命令执行 playbook。
//
// 不用 Go 版 ansible 库：Ansible 的能力边界变化很快，
// 直接调官方 CLI 最稳，运维同学也能拿同一条命令手工复现问题。
type Real struct {
	playbookDir string
	inventory   string
	user        string
	keyPath     string
	timeout     time.Duration
}

func NewReal(cfg config.AnsibleConfig) (*Real, error) {
	if strings.TrimSpace(cfg.PlaybookDir) == "" {
		return nil, fmt.Errorf("ADAPTER_MODE=real 但未配置 ANSIBLE_PLAYBOOK_DIR")
	}
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		return nil, fmt.Errorf("未找到 ansible-playbook 命令，请先安装 Ansible: %w", err)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	return &Real{
		playbookDir: strings.TrimRight(cfg.PlaybookDir, "/"),
		inventory:   cfg.Inventory,
		user:        cfg.SSHUser,
		keyPath:     cfg.SSHKeyPath,
		timeout:     timeout,
	}, nil
}

func (a *Real) RunPlaybook(ctx context.Context, req ports.PlaybookRequest) (ports.PlaybookResult, error) {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()

	args := []string{"-i", a.inventory, a.playbookDir + "/" + req.Playbook}
	if req.Limit != "" {
		args = append(args, "-l", req.Limit)
	}
	if a.user != "" {
		args = append(args, "-u", a.user)
	}
	if a.keyPath != "" {
		args = append(args, "--private-key", a.keyPath)
	}
	for k, v := range req.ExtraVars {
		args = append(args, "-e", fmt.Sprintf("%s=%s", k, v))
	}

	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, "ansible-playbook", args...)
	cmd.Stdout = &out
	cmd.Stderr = &out

	err := cmd.Run()
	output := out.String()

	if ctx.Err() == context.DeadlineExceeded {
		return ports.PlaybookResult{Status: "failed", Output: output + "\n执行超时，已终止"}, fmt.Errorf("playbook 执行超时")
	}
	if err != nil {
		return ports.PlaybookResult{Status: "failed", Output: output + "\n" + err.Error()}, fmt.Errorf("playbook 执行失败: %w", err)
	}
	return ports.PlaybookResult{Status: "success", Output: output}, nil
}

// Package adapters 组装真实的外部能力实现。
//
// 这里不提供任何模拟实现：配置缺失时要么在启动阶段直接失败，
// 要么在调用时返回明确错误，绝不返回假成功。
package adapters

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/pcxx/ops-platform/internal/adapters/ansible"
	"github.com/pcxx/ops-platform/internal/adapters/jenkins"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/modules/connectivity"
	"github.com/pcxx/ops-platform/internal/modules/metrics"
	"github.com/pcxx/ops-platform/internal/ports"
)

// NewBundle 组装全部外部能力。
//
// Jenkins 是可选的全局兜底：没配置时返回 nil，发布流水线会改用服务绑定的
// Jenkins 集成或平台内构建；两者都没有时发布直接失败。
// 只要配置了 Jenkins，就要求 URL / 账号 / Token 齐全（config 已校验）。
func NewBundle(cfg config.Config, log *slog.Logger) (ports.Bundle, error) {
	bundle := ports.Bundle{Metrics: NewMetricsSource(cfg, log)}

	if strings.TrimSpace(cfg.Adapters.Jenkins.BaseURL) != "" {
		realJenkins, err := jenkins.NewReal(cfg.Adapters.Jenkins)
		if err != nil {
			return ports.Bundle{}, err
		}
		bundle.Jenkins = realJenkins
		log.Info("已启用全局 Jenkins 适配器", "url", cfg.Adapters.Jenkins.BaseURL)
	} else {
		log.Info("未配置全局 Jenkins，发布将使用服务绑定的 Jenkins 集成或平台内构建")
	}

	// ansible 后端在此装配；ssh 后端需要主机解析器，由组装根注入。
	if cfg.Adapters.ConfigDeploy.Backend == "ansible" {
		realAnsible, err := ansible.NewReal(cfg.Adapters.Ansible)
		if err != nil {
			return ports.Bundle{}, fmt.Errorf("%w", err)
		}
		bundle.Automation = realAnsible
		log.Info("配置下发使用 Ansible", "playbookDir", cfg.Adapters.Ansible.PlaybookDir)
	}

	return bundle, nil
}

// NewMetricsSource 构建指标来源。
//
// 当前只实现 SSH 直连采集：优先使用主机级凭据，缺失时回退到全局 SSH 凭据。
// 采集失败会原样返回错误，前端显示「未采集到数据」，不会生成模拟值。
func NewMetricsSource(cfg config.Config, log *slog.Logger) ports.Metrics {
	sshDefaults := connectivity.Credentials{
		User:     cfg.Adapters.Metrics.SSH.User,
		Port:     cfg.Adapters.Metrics.SSH.Port,
		KeyPath:  cfg.Adapters.Metrics.SSH.KeyPath,
		Password: cfg.Adapters.Metrics.SSH.Password,
		Timeout:  cfg.Adapters.Metrics.SSH.Timeout,
	}
	if sshDefaults.Password == "" && sshDefaults.KeyPath == "" {
		log.Info("指标采集使用 SSH 直连：未配置全局凭据，将使用主机级凭据")
	}
	return metrics.NewSSHCollector(sshDefaults, log)
}

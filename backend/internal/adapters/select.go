// Package adapters 按配置选择具体的外部能力实现。
//
// 选择逻辑集中在这里，业务代码只拿到 ports 接口，永远不知道自己面对的是
// 真实 Prometheus、SSH 直连还是模拟数据。
package adapters

import (
	"fmt"
	"log/slog"

	"github.com/pcxx/ops-platform/internal/adapters/ansible"
	"github.com/pcxx/ops-platform/internal/adapters/jenkins"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/modules/connectivity"
	"github.com/pcxx/ops-platform/internal/modules/metrics"
	"github.com/pcxx/ops-platform/internal/ports"
)

// NewBundle 组装全部外部能力。
//
// 注意它返回 error：ADAPTER_MODE=real 时如果 Jenkins / Ansible 参数不全，
// 必须在启动阶段就失败，而不是等第一次发布时才发现——那时用户已经在等结果了。
func NewBundle(cfg config.Config, log *slog.Logger) (ports.Bundle, error) {
	bundle := ports.Bundle{
		Mode:       cfg.Adapters.Mode,
		Metrics:    NewMetricsSource(cfg, log),
		Jenkins:    jenkins.NewMock(),
		Automation: ansible.NewMock(),
	}

	if cfg.Adapters.Mode != "real" {
		log.Info("外部系统使用模拟适配器", "mode", "mock")
		return bundle, nil
	}

	realJenkins, err := jenkins.NewReal(cfg.Adapters.Jenkins)
	if err != nil {
		return ports.Bundle{}, err
	}
	realAnsible, err := ansible.NewReal(cfg.Adapters.Ansible)
	if err != nil {
		return ports.Bundle{}, fmt.Errorf("%w", err)
	}
	bundle.Jenkins = realJenkins
	bundle.Automation = realAnsible
	log.Info("外部系统使用真实适配器", "mode", "real", "jenkins", cfg.Adapters.Jenkins.BaseURL)
	return bundle, nil
}

// NewMetricsSource 按 METRICS_BACKEND 选择指标来源。
//
// 返回的第二个值用于启动日志，让人一眼看出「这次的数字到底是从哪来的」——
// 上一版最大的坑就是模拟数据没有明确标注，被当成了真实指标。
func NewMetricsSource(cfg config.Config, log *slog.Logger) ports.Metrics {
	backend := cfg.Adapters.Metrics.Backend
	sshDefaults := connectivity.Credentials{
		User:    cfg.Adapters.Metrics.SSH.User,
		Port:    cfg.Adapters.Metrics.SSH.Port,
		KeyPath: cfg.Adapters.Metrics.SSH.KeyPath,
		Timeout: cfg.Adapters.Metrics.SSH.Timeout,
	}

	switch backend {
	case "mock":
		return metrics.NewMockCollector()

	case "ssh":
		// 全局密码在这里注入；主机级凭据会在采集时覆盖它。
		sshDefaults.Password = cfg.Adapters.Metrics.SSH.Password
		return metrics.NewSSHCollector(sshDefaults, log)

	case "prometheus", "auto":
		// Prometheus 采集器属于后续批次。在此之前按「有全局 SSH 凭据就走 SSH，
		// 否则走模拟」降级，并且明确打日志，绝不静默伪装成真实数据。
		if cfg.Adapters.Prometheus.BaseURL != "" {
			log.Warn("Prometheus 采集器尚未在本版实现，指标将回退到 SSH / 模拟数据",
				"prometheusUrl", cfg.Adapters.Prometheus.BaseURL)
		}
		sshDefaults.Password = cfg.Adapters.Metrics.SSH.Password
		if sshDefaults.Password != "" || sshDefaults.KeyPath != "" {
			return metrics.NewSSHCollector(sshDefaults, log)
		}
		log.Warn("未配置全局 SSH 凭据，指标回退为模拟数据（前端会标注为模拟）")
		return metrics.NewMockCollector()
	}

	log.Warn("未知的 METRICS_BACKEND，回退模拟数据", "value", backend)
	return metrics.NewMockCollector()
}

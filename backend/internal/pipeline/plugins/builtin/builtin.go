// Package builtin 提供平台自带的通用插件。
//
// 第二阶段只交付「能把 DAG 跑起来」的最小集合：echo / wait / noop。
// 它们的价值不是功能，而是让用户可以在不接任何外部系统的前提下
// 验证并行、依赖、超时、条件与审批。
//
// GitLab / SonarQube / Kaniko / Harbor 等真实插件按任务书属于第三阶段，
// 届时只需实现 plugins.Plugin 并注册，不需要改引擎。
package builtin

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

// Register 把所有内置插件注册到注册表。
func Register(reg *plugins.Registry) error {
	items := []struct {
		plugin      plugins.Plugin
		description string
		category    string
	}{
		{echo{}, "输出一段文本，用于验证依赖与并行调度", "内置"},
		{wait{}, "等待指定秒数，支持超时与取消，用于验证超时控制", "内置"},
		{noop{}, "占位节点，不执行任何操作", "内置"},
	}
	for _, item := range items {
		if err := reg.Register(item.plugin); err != nil {
			return err
		}
		if err := reg.Describe(item.plugin.Name(), item.plugin.Version(), item.description, item.category); err != nil {
			return err
		}
	}
	return nil
}

type echo struct{}

func (echo) Name() string    { return "echo" }
func (echo) Version() string { return "v1" }

func (echo) Execute(_ context.Context, input map[string]interface{}) (map[string]interface{}, error) {
	message, _ := input["message"].(string)
	if message == "" {
		message = "hello from pipeline"
	}
	return map[string]interface{}{"message": message}, nil
}

type wait struct{}

func (wait) Name() string    { return "wait" }
func (wait) Version() string { return "v1" }

func (wait) Execute(ctx context.Context, input map[string]interface{}) (map[string]interface{}, error) {
	seconds := number(input["seconds"], 1)
	// 上限 10 分钟：这是演示/占位插件，不该被用来挂住 Worker。
	if seconds > 600 {
		seconds = 600
	}
	if seconds < 0 {
		seconds = 0
	}
	timer := time.NewTimer(time.Duration(seconds * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return map[string]interface{}{"waitedSeconds": seconds}, nil
	}
}

type noop struct{}

func (noop) Name() string    { return "noop" }
func (noop) Version() string { return "v1" }

func (noop) Execute(context.Context, map[string]interface{}) (map[string]interface{}, error) {
	return nil, nil
}

// number 容忍 JSON 数字（float64）与字符串两种写法：
// 前端表单提交的数字经常是字符串，直接断言 float64 会静默变成 0。
func number(v interface{}, def float64) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(n), "%f", &f); err == nil {
			return f
		}
	}
	return def
}

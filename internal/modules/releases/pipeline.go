package releases

import (
	"fmt"

	"github.com/pcxx/ops-platform/internal/deploy"
)

// StepDefinition 描述流水线的一个阶段。
// 创建发布单与执行器共用同一份定义，避免「界面显示的步骤」和「实际执行的步骤」对不上。
type StepDefinition struct {
	Seq         int
	Name        string
	Description string
}

// Pipeline 是默认的虚拟机流水线，保留给不带目标类型的历史调用方。
var Pipeline = PipelineFor(deploy.TypeVM, false)

// PipelineFor 按部署目标生成 Jenkins 风格的阶段列表。
//
// 阶段数固定为 5：前两步（制品、CI）两种目标共用，后三步由目标类型决定名称与动作。
// 固定阶段数让 SSE、前端进度条、重试逻辑与历史发布单保持同一套协议，
// 新增目标类型时只需要换阶段名 + 换部署器，不必改状态机。
//
// skipBuild=true 时第 2 步换成「复用已有镜像」：代码仓库已是最新、制品已推到
// 镜像仓库，一键重新发布不该再触发一次 CI。步骤序号不变，进度协议保持兼容。
func PipelineFor(targetType string, skipBuild bool) []StepDefinition {
	second := StepDefinition{Seq: 2, Name: "Jenkins 构建", Description: "触发 CI 任务，产出可发布的制品"}
	if skipBuild {
		second = StepDefinition{Seq: 2, Name: "复用已有镜像", Description: "跳过构建，校验镜像仓库中的 tag 后直接部署"}
	}
	common := []StepDefinition{
		{Seq: 1, Name: "制品校验", Description: "校验版本号格式并解析本次镜像与部署目标"},
		second,
	}
	if targetType == deploy.TypeK8s {
		return append(common,
			StepDefinition{Seq: 3, Name: "更新 K8s 工作负载", Description: "首次发布按 YAML 创建 Deployment / StatefulSet，之后 PATCH 容器镜像并触发滚动更新"},
			StepDefinition{Seq: 4, Name: "等待滚动就绪", Description: "轮询副本更新与就绪状态直到新版本接管流量"},
			StepDefinition{Seq: 5, Name: "服务健康检查", Description: "校验运行镜像并探测健康地址"},
		)
	}
	return append(common,
		StepDefinition{Seq: 3, Name: "下发制品与配置", Description: "SSH 到目标主机执行部署脚本"},
		StepDefinition{Seq: 4, Name: "分批重启服务", Description: "分两批重启业务进程，保证发布过程中服务可用"},
		StepDefinition{Seq: 5, Name: "服务健康检查", Description: "从目标主机视角探活并确认服务就绪"},
	)
}

// stepDefinition 从本次发布单的阶段表里按序号取定义。
func stepDefinition(defs []StepDefinition, seq int) (StepDefinition, error) {
	for _, def := range defs {
		if def.Seq == seq {
			return def, nil
		}
	}
	return StepDefinition{}, fmt.Errorf("未定义的流水线阶段 %d", seq)
}

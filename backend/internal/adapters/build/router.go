// 构建引擎的路由器：按 BuildSpec.Method 把一次构建分发到 Kaniko 或 Docker。
//
// 组装根只注册这一个 Router 到 ports.Bundle.Build，业务代码（releases）不关心
// 背后到底是 K8s 构建 Pod 还是本机 docker build，只看 Method 字段。
package build

import (
	"context"
	"fmt"

	"github.com/pcxx/ops-platform/internal/ports"
)

// Router 按 Method 选择构建引擎。
type Router struct {
	kaniko *Kaniko
	docker *DockerBuilder
}

func NewRouter(kaniko *Kaniko, docker *DockerBuilder) *Router {
	return &Router{kaniko: kaniko, docker: docker}
}

// Run 按 spec.Method 分发。Method 为空时回落到 kaniko（保持向后兼容）。
func (r *Router) Run(ctx context.Context, spec ports.BuildSpec, sink func(line string)) error {
	switch spec.Method {
	case "", ports.BuildMethodKaniko:
		if r.kaniko == nil {
			return fmt.Errorf("平台内构建未配置 Kaniko 引擎（K8s 部署目标需要）")
		}
		return r.kaniko.Run(ctx, spec, sink)
	case ports.BuildMethodDocker:
		if r.docker == nil {
			return fmt.Errorf("平台内构建未配置 Docker 引擎（虚拟机部署目标需要）")
		}
		return r.docker.Run(ctx, spec, sink)
	default:
		return fmt.Errorf("未知的构建方式 %q（只能是 kaniko 或 docker）", spec.Method)
	}
}

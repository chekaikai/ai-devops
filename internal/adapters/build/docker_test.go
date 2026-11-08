package build

import (
	"context"
	"strings"
	"testing"

	"github.com/pcxx/ops-platform/internal/ports"
)

func TestDockerBuilderValidate(t *testing.T) {
	d := NewDockerBuilder("", 0)
	ctx := context.Background()

	// 缺代码源。
	err := d.Run(ctx, ports.BuildSpec{Method: ports.BuildMethodDocker, Destination: "reg/app:v1"}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "代码仓库") {
		t.Fatalf("缺 RepoURL 应报错，got %v", err)
	}

	// 缺目标镜像。
	err = d.Run(ctx, ports.BuildSpec{Method: ports.BuildMethodDocker, RepoURL: "https://x/y.git"}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "镜像地址") {
		t.Fatalf("缺 Destination 应报错，got %v", err)
	}
}

func TestRouterDispatchMethod(t *testing.T) {
	// Router 的分发逻辑依赖具体引擎，这里验证 Method 常量与 Router 的 nil 兜底。
	r := NewRouter(nil, nil)

	// 未知 Method 应报错（不 panic）。
	err := r.Run(context.Background(), ports.BuildSpec{Method: "unknown"}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "未知的构建方式") {
		t.Fatalf("未知 Method 应报错，got %v", err)
	}

	// kaniko 方法但引擎为 nil，应报「未配置 Kaniko」。
	err = r.Run(context.Background(), ports.BuildSpec{Method: ports.BuildMethodKaniko}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "Kaniko") {
		t.Fatalf("kaniko 引擎缺失应报错，got %v", err)
	}

	// docker 方法但引擎为 nil，应报「未配置 Docker」。
	err = r.Run(context.Background(), ports.BuildSpec{Method: ports.BuildMethodDocker}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "Docker") {
		t.Fatalf("docker 引擎缺失应报错，got %v", err)
	}
}

func TestEmbedRegCredHostMismatch(t *testing.T) {
	got := embedRegCred("registry.example.com/app:v1", "other.host", "u", "p")
	if got != "registry.example.com/app:v1" {
		t.Fatalf("host 不匹配不应注入凭据，got %q", got)
	}
	got2 := embedRegCred("harbor.pcxx.internal/app:v1", "harbor.pcxx.internal", "ci", "pw")
	if got2 != "ci:pw@harbor.pcxx.internal/app:v1" {
		t.Fatalf("host 匹配应注入凭据，got %q", got2)
	}
}

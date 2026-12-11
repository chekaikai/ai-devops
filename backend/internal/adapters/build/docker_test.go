package build

import (
	"context"
	"encoding/base64"
	"encoding/json"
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

func TestDockerConfigJSON(t *testing.T) {
	raw, err := dockerConfigJSON("harbor.example.com:8443", "ci", "pw")
	if err != nil {
		t.Fatalf("生成 docker config 失败: %v", err)
	}
	var cfg struct {
		Auths map[string]struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Auth     string `json:"auth"`
		} `json:"auths"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("docker config 不是合法 JSON: %v", err)
	}
	entry, ok := cfg.Auths["harbor.example.com:8443"]
	if !ok {
		t.Fatalf("docker config 缺少目标 registry: %s", raw)
	}
	if entry.Username != "ci" || entry.Password != "pw" {
		t.Errorf("docker config 凭据不正确: %+v", entry)
	}
	want := base64.StdEncoding.EncodeToString([]byte("ci:pw"))
	if entry.Auth != want {
		t.Errorf("auth 字段应为 base64(user:pass)，got %q", entry.Auth)
	}
}

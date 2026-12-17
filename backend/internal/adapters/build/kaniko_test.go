package build

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pcxx/ops-platform/internal/ports"
)

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"harbor.pcxx.internal/auth-service:v1.2.3": "harbor-pcxx-internal-auth-service-v1-2-3",
		"AUTH_SERVICE":   "auth-service",
		"///":            "",
		"镜像仓库/服务:latest": "latest",
	}
	for in, want := range cases {
		got := sanitizeName(in)
		if in == "///" {
			// 全非法字符时回退到 build-<uuid8> 前缀。
			if !strings.HasPrefix(got, "build-") {
				t.Fatalf("sanitizeName(%q) = %q, 期望 build- 前缀", in, got)
			}
			continue
		}
		if got != want {
			t.Errorf("sanitizeName(%q) = %q, want %q", in, got, want)
		}
		if len(got) > 52 {
			t.Errorf("sanitizeName(%q) 结果过长: %d", in, len(got))
		}
	}
}

func TestRedactURL(t *testing.T) {
	got := redactURL("https://ci:tok123@gitlab.example.com/group/app.git")
	if strings.Contains(got, "tok123") {
		t.Errorf("redactURL 泄漏了凭据: %q", got)
	}
	if !strings.Contains(got, "gitlab.example.com") {
		t.Errorf("redactURL 丢掉了主机信息: %q", got)
	}
}

func TestBuildJob(t *testing.T) {
	k := NewKaniko(nil, "gcr.io/kaniko-project/executor:latest", "alpine/git:latest", "default", 0)
	spec := ports.BuildSpec{
		ClusterID:        "c1",
		BuildNamespace:   "build",
		RepoURL:          "https://gitlab.example.com/group/app.git",
		Branch:           "main",
		GitCred:          "ci:tok",
		DockerfilePath:   "deploy/Dockerfile",
		BuildArgs:        map[string]string{"ENV": "prod"},
		Destination:      "harbor.pcxx.internal/library/app:v1.2.3",
		RegistryHost:     "harbor.pcxx.internal",
		RegistryUsername: "ci",
		RegistryPassword: "pw",
	}

	job, err := k.buildJob("build-app", "build", spec)
	if err != nil {
		t.Fatalf("组装构建 Job 失败: %v", err)
	}

	if len(job.InitContainers) != 1 {
		t.Fatalf("期望 1 个 initContainer，got %d", len(job.InitContainers))
	}
	if len(job.Containers) != 1 {
		t.Fatalf("期望 1 个主容器，got %d", len(job.Containers))
	}

	// initContainer 的 clone 命令应包含分支与去凭据的地址。
	args := job.InitContainers[0]["args"].([]string)
	cloneCmd := args[0]
	if !strings.Contains(cloneCmd, "--branch 'main'") {
		t.Errorf("clone 命令缺少分支: %q", cloneCmd)
	}
	if strings.Contains(cloneCmd, "ci:tok") || strings.Contains(cloneCmd, "|| git clone") {
		t.Errorf("clone 命令包含凭据或回退: %q", cloneCmd)
	}

	raw, err := json.Marshal(job)
	if err != nil || strings.Contains(string(raw), spec.GitCred) {
		t.Fatal("Git credential in Job")
	}
	cloneMounts := job.InitContainers[0]["volumeMounts"].([]map[string]any)
	var mountedAuth bool
	for _, m := range cloneMounts {
		if m["name"] == "git-auth" && m["readOnly"] == true {
			mountedAuth = true
		}
	}
	if !mountedAuth {
		t.Fatal("missing clone-only credential volume")
	}
	// 凭据文件不带执行位：只有 askpass 需要可执行。
	for _, v := range job.Volumes {
		if v["name"] != "git-auth" {
			continue
		}
		secret, _ := v["secret"].(map[string]any)
		items, _ := secret["items"].([]map[string]any)
		if len(items) == 0 {
			t.Fatal("git-auth 未按文件设置权限")
		}
		for _, it := range items {
			mode, _ := it["mode"].(int)
			key, _ := it["key"].(string)
			if key == "askpass" && mode&0o111 == 0 {
				t.Fatalf("askpass 缺少执行位: %v", it)
			}
			if key != "askpass" && mode&0o111 != 0 {
				t.Fatalf("凭据文件 %s 带执行位: %v", key, it)
			}
		}
	}
	for _, m := range job.Containers[0]["volumeMounts"].([]map[string]any) {
		if m["name"] == "git-auth" {
			t.Fatal("Git credential visible to builder")
		}
	}

	// 主容器 Kaniko 参数只带干净的 destination：凭据内嵌会让 Kaniko 直接报错。
	kanikoArgs := job.Containers[0]["args"].([]string)
	joined := strings.Join(kanikoArgs, " ")
	if !strings.Contains(joined, "harbor.pcxx.internal/library/app:v1.2.3") {
		t.Errorf("kaniko 参数缺少目标镜像: %q", joined)
	}
	if strings.Contains(joined, "ci:pw@") {
		t.Errorf("凭据不应内嵌进 destination: %q", joined)
	}

	// 凭据改由 Secret 挂载到 /kaniko/.docker。
	var mounted bool
	for _, v := range job.Volumes {
		secret, _ := v["secret"].(map[string]any)
		if secret != nil && secret["secretName"] == "build-app-regcred" {
			mounted = true
		}
	}
	if !mounted {
		t.Errorf("缺少 docker config Secret 卷: %+v", job.Volumes)
	}
	var dockerMount bool
	for _, m := range job.Containers[0]["volumeMounts"].([]map[string]any) {
		if m["mountPath"] == "/kaniko/.docker" {
			dockerMount = true
		}
	}
	if !dockerMount {
		t.Errorf("kaniko 容器未挂载 /kaniko/.docker: %+v", job.Containers[0]["volumeMounts"])
	}
	if !strings.Contains(joined, "deploy/Dockerfile") {
		t.Errorf("kaniko 参数缺少 Dockerfile 路径: %q", joined)
	}
	if !strings.Contains(joined, "--build-arg=ENV=prod") {
		t.Errorf("kaniko 参数缺少构建参数: %q", joined)
	}
	if job.BackoffLimit == nil || *job.BackoffLimit != 0 {
		t.Errorf("构建 Job 不应自动重试，BackoffLimit=%v", job.BackoffLimit)
	}
}

func TestBuildJobRegistryMirror(t *testing.T) {
	k := NewKaniko(nil, "kaniko:latest", "alpine/git:latest", "default", 0,
		"https://docker.1ms.run/", "mirror.example.com")
	spec := ports.BuildSpec{
		RepoURL:     "https://x/y.git",
		Branch:      "master",
		Destination: "registry/app:v1",
	}
	job, err := k.buildJob("build-app", "default", spec)
	if err != nil {
		t.Fatalf("组装构建 Job 失败: %v", err)
	}
	joined := strings.Join(job.Containers[0]["args"].([]string), " ")
	if !strings.Contains(joined, "--registry-mirror=docker.1ms.run") {
		t.Errorf("kaniko 参数缺少镜像加速地址: %q", joined)
	}
	if strings.Contains(joined, "https://docker.1ms.run") {
		t.Errorf("registry-mirror 不应带 scheme: %q", joined)
	}
	if !strings.Contains(joined, "--registry-mirror=mirror.example.com") {
		t.Errorf("第二个镜像加速地址丢失: %q", joined)
	}
}

func TestBuildJobNoRegistryCred(t *testing.T) {
	k := NewKaniko(nil, "kaniko:latest", "alpine/git:latest", "default", 0)
	spec := ports.BuildSpec{
		RepoURL:     "https://x/y.git",
		Branch:      "master",
		Destination: "registry/app:v1",
	}
	job, err := k.buildJob("build-app", "default", spec)
	if err != nil {
		t.Fatalf("组装构建 Job 失败: %v", err)
	}
	joined := strings.Join(job.Containers[0]["args"].([]string), " ")
	if strings.Contains(joined, "@") {
		t.Errorf("无凭据时不应内嵌 @: %q", joined)
	}
}

// 编译步骤必须作为独立 initContainer 排在 clone 之后、kaniko 之前：
// 编译属于流水线，不能塞进 Dockerfile，也不能和 kaniko 抢同一个容器。
func TestBuildJobCompileStage(t *testing.T) {
	k := NewKaniko(nil, "kaniko:latest", "alpine/git:latest", "default", 0)
	spec := ports.BuildSpec{
		RepoURL:       "https://x/y.git",
		Branch:        "master",
		Destination:   "registry/app:v1",
		BuildCommands: []string{"mvn -B clean package -DskipTests"},
		BuildImage:    "ci-maven:3.9",
	}
	job, err := k.buildJob("build-app", "default", spec)
	if err != nil {
		t.Fatalf("组装构建 Job 失败: %v", err)
	}
	if len(job.InitContainers) != 2 {
		t.Fatalf("期望 clone + compile 两个 initContainer，实际 %d 个", len(job.InitContainers))
	}
	if job.InitContainers[0]["name"] != "clone" || job.InitContainers[1]["name"] != "compile" {
		t.Errorf("initContainer 顺序必须是 clone → compile，实际 %v → %v",
			job.InitContainers[0]["name"], job.InitContainers[1]["name"])
	}
	compile := job.InitContainers[1]
	if compile["image"] != "ci-maven:3.9" {
		t.Errorf("编译镜像不对: %v", compile["image"])
	}
	args := strings.Join(compile["args"].([]string), " ")
	if !strings.Contains(args, "mvn -B clean package") {
		t.Errorf("编译命令丢失: %q", args)
	}
	// 产物必须落在 kaniko 能看到的共享卷上，否则后面 COPY 会失败。
	mounted := false
	for _, m := range compile["volumeMounts"].([]map[string]any) {
		if m["mountPath"] == "/workspace" {
			mounted = true
		}
	}
	if !mounted {
		t.Errorf("编译容器未挂载 /workspace: %+v", compile["volumeMounts"])
	}
}

// 配了编译步骤却没给编译镜像时必须直接报错，而不是静默跳过编译。
func TestBuildJobCompileStageNeedsImage(t *testing.T) {
	k := NewKaniko(nil, "kaniko:latest", "alpine/git:latest", "default", 0)
	spec := ports.BuildSpec{
		RepoURL:       "https://x/y.git",
		Destination:   "registry/app:v1",
		BuildCommands: []string{"mvn package"},
	}
	if _, err := k.buildJob("build-app", "default", spec); err == nil {
		t.Error("配置了编译步骤但缺编译镜像，应报错")
	}
}

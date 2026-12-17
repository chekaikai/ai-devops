// 平台内构建引擎的 Docker 实现：在本机（后端部署主机）用 docker build
// 完成「拉代码 → 构建 → 推镜像」，供虚拟机部署目标使用。
//
// 与 Kaniko 实现并存，二者都实现 ports.BuildEngine，只是执行环境不同：
//   - Kaniko 在 K8s 集群里跑构建 Pod（K8s 部署目标）；
//   - Docker 在本机跑 docker CLI（虚拟机部署目标，部署时 SSH 到 VM docker run）。
//
// 明确约束：Docker 构建要求后端部署主机已安装 Docker 且进程有权访问
// docker daemon。这是「方案 B」的取舍——生产多租户应优先 Kaniko，
// 但对于「虚拟机 + docker run」这条链路，本机 docker build 是最直接、
// 不引入 K8s 依赖的做法。
package build

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/gitaccess"
	"github.com/pcxx/ops-platform/internal/ports"
)

// DockerBuilder 用本机 docker CLI 完成构建。
type DockerBuilder struct {
	// WorkDir 是 clone 代码的临时目录（默认 os.TempDir()/ops-build）。
	WorkDir string
	Timeout time.Duration
}

func NewDockerBuilder(workDir string, timeout time.Duration) *DockerBuilder {
	if workDir == "" {
		workDir = os.TempDir() + "/ops-build"
	}
	if timeout <= 0 {
		timeout = 20 * time.Minute
	}
	return &DockerBuilder{WorkDir: workDir, Timeout: timeout}
}

// Run 执行一次 Docker 构建，阻塞到成功或失败，通过 sink 逐行回传日志。
func (d *DockerBuilder) Run(ctx context.Context, spec ports.BuildSpec, sink func(string)) error {
	emit := sink
	sink = func(line string) { emit(gitaccess.Redact(line, spec.GitCred)) }

	if strings.TrimSpace(spec.RepoURL) == "" {
		return fmt.Errorf("平台内构建失败：服务未配置代码仓库地址（repo_url）")
	}
	if strings.TrimSpace(spec.Destination) == "" {
		return fmt.Errorf("平台内构建失败：目标镜像地址为空")
	}

	buildCtx, cancel := context.WithTimeout(ctx, d.Timeout)
	defer cancel()

	sink("构建方式：本机 Docker（docker build，供虚拟机部署）")
	if err := gitaccess.ValidateURL(spec.RepoURL); err != nil {
		return err
	}
	sink(fmt.Sprintf("代码源：%s（分支 %s）", redactURL(spec.RepoURL), orDefault(spec.Branch, "master")))

	// 1. clone 代码到临时目录。
	workspace, err := d.clone(buildCtx, spec, sink)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(workspace) }()
	head, err := exec.CommandContext(ctx, "git", "-C", workspace, "rev-parse", "HEAD").Output()
	if err != nil {
		return err
	}
	commit := strings.TrimSpace(string(head))
	if spec.ExpectedCommit != "" && commit != spec.ExpectedCommit {
		return fmt.Errorf("分支提交已变化，请重新提单")
	}
	sink("构建提交 " + commit)

	// 2. docker build。
	tag := spec.Destination
	if err := d.build(buildCtx, workspace, spec, tag, sink); err != nil {
		return err
	}
	sink(fmt.Sprintf("镜像构建成功：%s", tag))

	// 3. 制品导出（jar / war）：从构建好的镜像里拷出制品文件，落到制品存储目录。
	if strings.TrimSpace(spec.ArtifactPath) != "" {
		if err := d.exportArtifact(buildCtx, tag, spec, sink); err != nil {
			return err
		}
	}

	// 4. docker push。
	var digest string
	pushLog := func(line string) {
		if match := pushDigest.FindStringSubmatch(line); len(match) > 0 {
			digest = match[1]
		}
		sink(line)
	}
	if err := d.push(buildCtx, spec, tag, pushLog); err != nil {
		return err
	}
	if err := recordBuild(spec, commit, digest); err != nil {
		return err
	}
	sink(fmt.Sprintf("镜像已推送到 %s", spec.Destination))
	return nil
}

// clone 用 git 把代码拉到临时目录。凭据文件在工作区外单独清理。
func (d *DockerBuilder) clone(ctx context.Context, spec ports.BuildSpec, sink func(string)) (string, error) {
	if err := os.MkdirAll(d.WorkDir, 0700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(d.WorkDir, "build-*")
	if err != nil {
		return "", fmt.Errorf("创建构建临时目录失败：%w", err)
	}
	env, cleanup, err := gitaccess.Environment(spec.RepoURL, spec.GitCred)
	if err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	defer cleanup()
	branch := orDefault(spec.Branch, "master")
	cmd := exec.CommandContext(ctx, "git", "clone", "--depth", "1", "--branch", branch, "--", spec.RepoURL, dir)
	cmd.Env = env
	if err := cmd.Run(); err != nil {
		os.RemoveAll(dir)
		return "", fmt.Errorf("拉取指定分支 %s 失败: %w", branch, err)
	}
	ref, err := exec.CommandContext(ctx, "git", "-C", dir, "symbolic-ref", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(ref)) != "refs/heads/"+branch {
		os.RemoveAll(dir)
		return "", fmt.Errorf("未检出指定分支 %s", branch)
	}
	return dir, nil
}

// build 执行 docker build，逐行透传输出。
func (d *DockerBuilder) build(ctx context.Context, workspace string, spec ports.BuildSpec, tag string, sink func(string)) error {
	args := []string{"build", "-t", tag}
	for _, a := range sortedBuildArgs(spec.BuildArgs) {
		args = append(args, "--build-arg", a.key+"="+a.value)
	}
	dockerfile := dockerfileArg(spec.DockerfilePath)
	if dockerfile != "Dockerfile" {
		args = append(args, "-f", filepath.Join(workspace, dockerfile))
	}
	args = append(args, workspace)

	sink("执行：docker " + strings.Join(args, " "))
	return d.runStreaming(ctx, sink, "docker", args...)
}

// push 执行 docker push，先 docker login（如有凭据）。
func (d *DockerBuilder) push(ctx context.Context, spec ports.BuildSpec, tag string, sink func(string)) error {
	if spec.RegistryHost != "" && spec.RegistryPassword != "" {
		login := exec.CommandContext(ctx, "docker", "login", spec.RegistryHost,
			"-u", spec.RegistryUsername, "--password-stdin")
		login.Stdin = strings.NewReader(spec.RegistryPassword)
		out, err := login.CombinedOutput()
		if err != nil {
			return fmt.Errorf("登录镜像仓库失败：%s", strings.TrimSpace(string(out)))
		}
		sink("已登录镜像仓库 " + spec.RegistryHost)
	}
	sink("执行：docker push " + tag)
	return d.runStreaming(ctx, sink, "docker", "push", tag)
}

// exportArtifact 从构建好的镜像里导出制品文件（jar/war），
// 这是「虚拟机 jar/war 部署」的产物来源。制品落盘到 spec.ArtifactDest
// 指定的路径（制品存储目录），部署阶段通过 spec.ArtifactURL 下载。
func (d *DockerBuilder) exportArtifact(ctx context.Context, tag string, spec ports.BuildSpec, sink func(string)) error {
	// 用 docker create + docker cp 从镜像里取文件（镜像可能没有 shell）。
	create := exec.CommandContext(ctx, "docker", "create", tag)
	out, err := create.CombinedOutput()
	if err != nil {
		return fmt.Errorf("创建临时容器失败：%s", strings.TrimSpace(string(out)))
	}
	cid := strings.TrimSpace(string(out))
	defer func() { _ = exec.Command("docker", "rm", cid).Run() }()

	// 拷贝制品到目标路径。
	dest := spec.ArtifactDest
	if strings.TrimSpace(dest) == "" {
		return fmt.Errorf("制品导出缺少落盘路径（ArtifactDest）")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("创建制品目录失败：%w", err)
	}
	cp := exec.CommandContext(ctx, "docker", "cp", cid+":"+spec.ArtifactPath, dest)
	if out, err := cp.CombinedOutput(); err != nil {
		return fmt.Errorf("从镜像导出制品失败：%s", strings.TrimSpace(string(out)))
	}
	sink(fmt.Sprintf("制品已导出到 %s", dest))
	if spec.ArtifactURL != "" {
		sink(fmt.Sprintf("制品下载地址：%s", spec.ArtifactURL))
	}
	return nil
}

// runStreaming 执行命令并把 stdout+stderr 逐行回传给 sink。
// 相比一次性 CombinedOutput，流式回传能实时展示构建进度。
func (d *DockerBuilder) runStreaming(ctx context.Context, sink func(string), name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	// 合并 stderr 到 stdout，保证构建日志顺序一致。
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 %s 失败：%w", name, err)
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			return ctx.Err()
		default:
		}
		line := scanner.Text()
		if strings.TrimSpace(line) != "" {
			sink(line)
		}
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%s 执行失败：%w", name, err)
	}
	return nil
}

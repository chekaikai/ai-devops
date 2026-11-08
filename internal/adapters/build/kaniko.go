// Package build 实现平台内构建引擎（不依赖外部 Jenkins）。
//
// 采用 Kaniko 构建 Pod 方案：平台在目标集群动态创建一个 Job，
// initContainer 用 git 拉取源码，主容器跑 Kaniko 构建镜像并推送到仓库，
// 构建日志通过 K8s API 流式回传，供发布流水线 SSE 透传。
//
// 与 adapters 包里的其它实现一致：业务代码只认识 ports.BuildEngine 接口，
// 不关心背后是 Kaniko 还是别的构建方式。
package build

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"github.com/pcxx/ops-platform/internal/ports"
)

// KubeResolver 按集群 ID 返回 K8s 客户端与集群名。
type KubeResolver func(ctx context.Context, clusterID string) (*k8s.Client, string, error)

// Kaniko 是平台内构建引擎，通过 K8s Job 跑 Kaniko。
// 代码源、分支、凭据、构建参数已由组装层在创建 BuildSpec 时填好，
// 本引擎只负责「创建 Job → 流式日志 → 判状态 → 清理」。
type Kaniko struct {
	kube        KubeResolver
	kanikoImage string
	gitImage    string
	namespace   string // 构建 Job 默认命名空间
	timeout     time.Duration
}

func NewKaniko(kube KubeResolver, kanikoImage, gitImage, namespace string, timeout time.Duration) *Kaniko {
	if namespace == "" {
		namespace = "default"
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	return &Kaniko{
		kube: kube, kanikoImage: kanikoImage, gitImage: gitImage, namespace: namespace, timeout: timeout,
	}
}

// Run 执行一次构建，阻塞直到成功或失败，通过 sink 逐行回传日志。
func (k *Kaniko) Run(ctx context.Context, spec ports.BuildSpec, sink func(string)) error {
	if strings.TrimSpace(spec.RepoURL) == "" {
		return fmt.Errorf("平台内构建失败：服务未配置代码仓库地址（repo_url）")
	}
	if strings.TrimSpace(spec.Destination) == "" {
		return fmt.Errorf("平台内构建失败：目标镜像地址为空")
	}
	if strings.TrimSpace(spec.ClusterID) == "" {
		return fmt.Errorf("平台内构建失败：未指定构建目标集群")
	}

	client, clusterName, err := k.kube(ctx, spec.ClusterID)
	if err != nil {
		return fmt.Errorf("连接构建集群失败：%w", err)
	}

	jobName := fmt.Sprintf("build-%s", sanitizeName(spec.Destination))
	buildNS := k.namespace
	if spec.BuildNamespace != "" {
		buildNS = spec.BuildNamespace
	}

	sink(fmt.Sprintf("构建目标集群：%s（%s）", clusterName, spec.ClusterID))
	sink(fmt.Sprintf("代码源：%s（分支 %s）", redactURL(spec.RepoURL), orDefault(spec.Branch, "master")))

	// 1. 创建 Job。
	job := k.buildJob(jobName, buildNS, spec)
	if err := client.CreateJob(ctx, job); err != nil {
		return err
	}
	sink(fmt.Sprintf("构建 Job %s/%s 已创建，等待调度", buildNS, jobName))

	// 2. 等待 Pod 出现。
	pod, err := k.waitPod(ctx, client, buildNS, jobName)
	if err != nil {
		_ = client.DeleteJob(context.Background(), buildNS, jobName)
		return err
	}

	// 3. 流式读取 Kaniko 日志（阻塞到容器退出或超时）。
	streamCtx, cancel := context.WithTimeout(ctx, k.timeout)
	defer cancel()
	logErr := client.StreamLogs(streamCtx, buildNS, pod, "kaniko", sink)
	if logErr != nil && streamCtx.Err() == nil {
		sink(fmt.Sprintf("读取构建日志结束：%v", logErr))
	}

	// 4. 判断最终状态。
	status, err := client.JobStatus(context.Background(), buildNS, jobName)
	if err != nil {
		_ = client.DeleteJob(context.Background(), buildNS, jobName)
		return fmt.Errorf("读取构建 Job 状态失败：%w", err)
	}

	// 清理：构建结束即删除 Job（连带 Pod）。
	_ = client.DeleteJob(context.Background(), buildNS, jobName)

	if status.Failed > 0 || (status.Complete && status.Succeeded == 0) {
		return fmt.Errorf("构建失败（%s），请查看上方日志", orDefault(status.Reason, "Job 退出码非 0"))
	}
	if status.Succeeded == 0 {
		return fmt.Errorf("构建未完成（可能超时或被中断）")
	}
	sink(fmt.Sprintf("构建成功，镜像已推送到 %s", spec.Destination))
	return nil
}

// buildJob 组装 Kaniko 构建 Job。
func (k *Kaniko) buildJob(name, namespace string, spec ports.BuildSpec) k8s.JobSpec {
	labels := map[string]string{
		"app.kubernetes.io/managed-by": "ops-platform",
		"devops.pcxx/job-name":         name,
	}

	workspaceVolume := map[string]any{
		"name":     "workspace",
		"emptyDir": map[string]any{},
	}
	volumes := []map[string]any{workspaceVolume}

	// initContainer：git clone 源码。
	cloneCmd := k.cloneCommand(spec)
	initContainer := map[string]any{
		"name":         "clone",
		"image":        k.gitImage,
		"command":      []string{"/bin/sh", "-c"},
		"args":         []string{cloneCmd},
		"volumeMounts": []map[string]any{{"name": "workspace", "mountPath": "/workspace"}},
	}

	// 主容器：Kaniko 构建。
	// 目标镜像用「内嵌凭据」形式 user:pass@host/repo:tag（Kaniko 原生支持），
	// 避免引入 Secret 创建/清理的额外复杂度；凭据仅在 Job 内存在，用完即焚。
	destination := spec.Destination
	if spec.RegistryHost != "" && spec.RegistryPassword != "" {
		destination = embedRegCred(destination, spec.RegistryHost, spec.RegistryUsername, spec.RegistryPassword)
	}

	kanikoArgs := []string{
		"--context=dir:///workspace",
		"--destination=" + destination,
		"--dockerfile=" + dockerfileArg(spec.DockerfilePath),
		"--cache=true",
	}
	if spec.RegistryInsecure {
		kanikoArgs = append(kanikoArgs, "--insecure")
	}
	for _, karg := range sortedBuildArgs(spec.BuildArgs) {
		kanikoArgs = append(kanikoArgs, "--build-arg="+karg.key+"="+karg.value)
	}
	mainContainer := map[string]any{
		"name":         "kaniko",
		"image":        k.kanikoImage,
		"args":         kanikoArgs,
		"volumeMounts": []map[string]any{{"name": "workspace", "mountPath": "/workspace"}},
	}

	return k8s.JobSpec{
		Name:           name,
		Namespace:      namespace,
		Labels:         labels,
		InitContainers: []map[string]any{initContainer},
		Containers:     []map[string]any{mainContainer},
		Volumes:        volumes,
		RestartPolicy:  "Never",
	}
}

// cloneCommand 生成 git clone 命令，凭据经 URL 内嵌（构建 Pod 用完即焚）。
func (k *Kaniko) cloneCommand(spec ports.BuildSpec) string {
	url := spec.RepoURL
	if strings.TrimSpace(spec.GitCred) != "" {
		url = embedCred(url, spec.GitCred)
	}
	branch := orDefault(spec.Branch, "master")
	return fmt.Sprintf(
		"set -e; git clone --depth 1 --branch %s %s /workspace || git clone --depth 1 %s /workspace",
		shellQuote(branch), shellQuote(url), shellQuote(url),
	)
}

// waitPod 轮询等待 Job 的 Pod 出现，返回 Pod 名。
func (k *Kaniko) waitPod(ctx context.Context, client *k8s.Client, namespace, jobName string) (string, error) {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		if time.Now().After(deadline) {
			return "", fmt.Errorf("等待构建 Pod 调度超时（2m）")
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		pods, err := client.JobPods(ctx, namespace, jobName)
		if err == nil && len(pods) > 0 {
			return pods[0], nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// ── 工具函数 ──────────────────────────────────────────────

// embedCred 把凭据嵌入 git URL：https://user:token@host/path。
func embedCred(rawURL, cred string) string {
	if strings.HasPrefix(rawURL, "https://") {
		return "https://" + cred + "@" + strings.TrimPrefix(rawURL, "https://")
	}
	if strings.HasPrefix(rawURL, "http://") {
		return "http://" + cred + "@" + strings.TrimPrefix(rawURL, "http://")
	}
	return rawURL
}

// embedRegCred 把 registry 凭据嵌入目标镜像地址：host/repo:tag → user:pass@host/repo:tag。
func embedRegCred(destination, host, username, password string) string {
	// destination 形如 host[:port]/repo:tag，host 是其第一段。
	if !strings.HasPrefix(destination, host) {
		return destination // host 不匹配，不强行注入
	}
	cred := username
	if password != "" {
		if cred != "" {
			cred += ":" + password
		} else {
			cred = password
		}
	}
	return cred + "@" + destination
}

// redactURL 打印日志时把凭据去掉，避免 token 泄漏进 SSE/审计。
func redactURL(rawURL string) string {
	if i := strings.LastIndex(rawURL, "@"); i >= 0 && (strings.HasPrefix(rawURL, "http://") || strings.HasPrefix(rawURL, "https://")) {
		scheme := "https://"
		if strings.HasPrefix(rawURL, "http://") {
			scheme = "http://"
		}
		return scheme + "***@" + rawURL[i+1:]
	}
	return rawURL
}

// sanitizeName 把目标镜像地址映射成合法的 K8s 资源名（小写、只留字母数字与 -）。
func sanitizeName(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 52 {
		out = out[:52]
	}
	if out == "" {
		out = "build-" + uuid.NewString()[:8]
	}
	return out
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func dockerfileArg(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return "Dockerfile"
	}
	return path
}

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

type buildArg struct{ key, value string }

func sortedBuildArgs(m map[string]string) []buildArg {
	out := make([]buildArg, 0, len(m))
	for k, v := range m {
		out = append(out, buildArg{key: k, value: v})
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].key < out[j-1].key; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

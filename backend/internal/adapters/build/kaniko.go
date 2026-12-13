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
	"encoding/base64"
	"encoding/json"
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
	// mirrors 是 Docker Hub 加速地址，透传给 Kaniko 的 --registry-mirror。
	mirrors []string
}

func NewKaniko(kube KubeResolver, kanikoImage, gitImage, namespace string, timeout time.Duration, mirrors ...string) *Kaniko {
	if namespace == "" {
		namespace = "default"
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	return &Kaniko{
		kube: kube, kanikoImage: kanikoImage, gitImage: gitImage, namespace: namespace, timeout: timeout,
		mirrors: normalizeMirrors(mirrors),
	}
}

// normalizeMirrors 只保留 host 部分（Kaniko 的 --registry-mirror 不接受 scheme）。
func normalizeMirrors(in []string) []string {
	out := make([]string, 0, len(in))
	for _, m := range in {
		m = strings.TrimSpace(m)
		m = strings.TrimPrefix(m, "https://")
		m = strings.TrimPrefix(m, "http://")
		m = strings.TrimRight(m, "/")
		if m != "" {
			out = append(out, m)
		}
	}
	return out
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

	// 1. 推送凭据：Kaniko 只认 /kaniko/.docker/config.json，先把配置写成 Secret。
	//    构建结束（含失败）都会删掉，凭据不会在集群里留痕。
	if hasRegistryCredential(spec) {
		cfg, cfgErr := dockerConfigJSON(spec.RegistryHost, spec.RegistryUsername, spec.RegistryPassword)
		if cfgErr != nil {
			return fmt.Errorf("生成推送凭据失败：%w", cfgErr)
		}
		secretName := regCredSecretName(jobName)
		if err := client.CreateSecret(ctx, buildNS, secretName, map[string]string{"config.json": cfg}); err != nil {
			return fmt.Errorf("创建推送凭据 Secret 失败：%w", err)
		}
		defer func() { _ = client.DeleteSecret(context.Background(), buildNS, secretName) }()
	}

	// 2. 创建 Job。
	job, err := k.buildJob(jobName, buildNS, spec)
	if err != nil {
		return err
	}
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
	streamed := 0
	streamSink := func(line string) {
		streamed++
		sink(line)
	}
	logErr := k.streamLogs(streamCtx, client, buildNS, jobName, pod, streamSink)
	if logErr != nil && streamCtx.Err() == nil {
		sink(fmt.Sprintf("读取构建日志结束：%v", logErr))
	} else if streamCtx.Err() != nil && ctx.Err() == nil {
		// Kaniko 卡在拉镜像/解压时不会自己退出。超时后必须主动删掉 Job，
		// 否则后面的状态轮询会一直等下去，发布单永远停在「发布中」。
		_ = client.DeleteJob(context.Background(), buildNS, jobName)
		return fmt.Errorf("构建超时（%s），已终止构建 Job；请检查基础镜像拉取或构建日志", k.timeout)
	}

	// 4. 判断最终状态。Job 状态可能比容器退出晚一两秒，轮询一小段时间。
	statusCtx, statusCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer statusCancel()
	status, err := k.waitJobStatus(statusCtx, client, buildNS, jobName)
	if err != nil {
		_ = client.DeleteJob(context.Background(), buildNS, jobName)
		return fmt.Errorf("读取构建 Job 状态失败：%w", err)
	}

	// 清理：构建结束即删除 Job（连带 Pod）。
	_ = client.DeleteJob(context.Background(), buildNS, jobName)

	if status.Failed > 0 || (status.Complete && status.Succeeded == 0) {
		// Kaniko 容器没跑起来时（git clone 或编译阶段失败），构建日志是空的，
		// 必须把 initContainer 的日志补出来，否则用户只看到「构建失败」无从排查。
		if streamed == 0 {
			initNames := []string{"clone"}
			if len(spec.BuildCommands) > 0 {
				initNames = append(initNames, "compile")
			}
			for _, container := range initNames {
				k.dumpContainerLogs(client, buildNS, pod, container, sink)
			}
		}
		return fmt.Errorf("构建失败（%s），请查看上方日志", orDefault(status.Reason, "Job 退出码非 0"))
	}
	if status.Succeeded == 0 {
		return fmt.Errorf("构建未完成（可能超时或被中断）")
	}
	sink(fmt.Sprintf("构建成功，镜像已推送到 %s", spec.Destination))
	return nil
}

// buildJob 组装 Kaniko 构建 Job。
func (k *Kaniko) buildJob(name, namespace string, spec ports.BuildSpec) (k8s.JobSpec, error) {
	labels := map[string]string{
		"app.kubernetes.io/managed-by": "ops-platform",
		"devops.pcxx/job-name":         name,
	}

	workspaceVolume := map[string]any{
		"name":     "workspace",
		"emptyDir": map[string]any{},
	}
	volumes := []map[string]any{workspaceVolume}
	if hasRegistryCredential(spec) {
		volumes = append(volumes, map[string]any{
			"name":   "docker-config",
			"secret": map[string]any{"secretName": regCredSecretName(name)},
		})
	}

	// initContainer：git clone 源码。
	cloneCmd := k.cloneCommand(spec)
	initContainers := []map[string]any{{
		"name":  "clone",
		"image": k.gitImage,
		// 构建镜像常常已提前导入本机/内网仓库；:latest 的默认 Always 会强制回源，
		// 在离线或受限网络下直接 ImagePullBackOff。IfNotPresent 有则用本地，没有才拉。
		"imagePullPolicy": "IfNotPresent",
		"command":         []string{"/bin/sh", "-c"},
		"args":            []string{cloneCmd},
		"volumeMounts":    []map[string]any{{"name": "workspace", "mountPath": "/workspace"}},
	}}

	// initContainer：编译（mvn / npm 之类）。
	// 编译是流水线步骤，不该塞进 Dockerfile：镜像只管运行，代码怎么编由这里决定。
	// 它在 clone 之后、kaniko 之前顺序执行，产物直接落在共享 workspace 里，
	// kaniko 随后 --context=dir:///workspace 就能看到 jar，Dockerfile 只需 COPY。
	if len(spec.BuildCommands) > 0 {
		if strings.TrimSpace(spec.BuildImage) == "" {
			return k8s.JobSpec{}, fmt.Errorf("平台内构建失败：配置了编译步骤但没指定编译镜像（BuildImage）")
		}
		initContainers = append(initContainers, map[string]any{
			"name":            "compile",
			"image":           spec.BuildImage,
			"imagePullPolicy": "IfNotPresent",
			"command":         []string{"/bin/sh", "-c"},
			"args":            []string{strings.Join(spec.BuildCommands, " && ")},
			// Maven 默认把依赖下载到 $HOME/.m2；容器里 HOME 不一定有值，
			// 显式给一个可写目录，避免 mvn 在只读路径上失败。
			"env": []map[string]any{
				{"name": "HOME", "value": "/root"},
				{"name": "MAVEN_OPTS", "value": "-Dmaven.repo.local=/workspace/.m2"},
			},
			"volumeMounts": []map[string]any{{"name": "workspace", "mountPath": "/workspace"}},
			"workingDir":   "/workspace",
		})
	}

	// 主容器：Kaniko 构建。
	// 推送凭据不能内嵌进 --destination：Kaniko 会把它当成非法 registry 地址直接失败，
	// 只能通过挂载 /kaniko/.docker/config.json 提供（见 Run 里创建的 Secret）。
	kanikoArgs := []string{
		"--context=dir:///workspace",
		"--destination=" + spec.Destination,
		"--dockerfile=" + dockerfileArg(spec.DockerfilePath),
		"--cache=true",
		// 大基础镜像（如 JDK）解压时压缩缓存会明显拖慢甚至卡住；
		// 用磁盘换时间，并让镜像层下载失败时自动重试。
		"--compressed-caching=false",
		"--image-download-retry=3",
	}
	if spec.RegistryInsecure {
		kanikoArgs = append(kanikoArgs, "--insecure")
	}
	for _, mirror := range k.mirrors {
		kanikoArgs = append(kanikoArgs, "--registry-mirror="+mirror)
	}
	for _, karg := range sortedBuildArgs(spec.BuildArgs) {
		kanikoArgs = append(kanikoArgs, "--build-arg="+karg.key+"="+karg.value)
	}
	mainMounts := []map[string]any{{"name": "workspace", "mountPath": "/workspace"}}
	if hasRegistryCredential(spec) {
		// 整个目录挂载：Kaniko 固定读 /kaniko/.docker/config.json。
		mainMounts = append(mainMounts, map[string]any{
			"name": "docker-config", "mountPath": "/kaniko/.docker", "readOnly": true,
		})
	}
	mainContainer := map[string]any{
		"name":            "kaniko",
		"image":           k.kanikoImage,
		"imagePullPolicy": "IfNotPresent",
		"args":            kanikoArgs,
		"volumeMounts":    mainMounts,
	}

	noRetry := 0
	return k8s.JobSpec{
		Name:           name,
		Namespace:      namespace,
		Labels:         labels,
		InitContainers: initContainers,
		Containers:     []map[string]any{mainContainer},
		Volumes:        volumes,
		RestartPolicy:  "Never",
		// 同一次构建失败重试也只会得到同样结果，快速失败并把日志留给用户。
		BackoffLimit: &noRetry,
	}, nil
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

// streamLogs 等待 initContainer（git clone）结束、kaniko 容器真正启动后再读日志。
// Pod 已调度但主容器还在 PodInitializing 时，K8s 日志接口会返回 400，
// 这不是构建失败，必须重试而不是立刻把发布单判死。
func (k *Kaniko) streamLogs(ctx context.Context, client *k8s.Client, namespace, jobName, pod string, sink func(string)) error {
	for {
		err := client.StreamLogs(ctx, namespace, pod, "kaniko", sink)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !logsNotReady(err) {
			return err
		}
		// initContainer 失败时 kaniko 永远不会启动，日志接口会一直报
		// 「waiting to start」；此时 Job 已经失败，没必要继续等下去。
		if status, serr := client.JobStatus(ctx, namespace, jobName); serr == nil {
			if status.Failed > 0 || status.Complete {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// dumpContainerLogs 把 initContainer 等辅助容器的日志回传到发布日志，
// 用于解释「Kaniko 根本没启动」的真实原因（如私有仓库认证失败）。
func (k *Kaniko) dumpContainerLogs(client *k8s.Client, namespace, pod, container string, sink func(string)) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	text, err := client.PodLogs(ctx, namespace, pod, container, 100)
	if err != nil {
		sink(fmt.Sprintf("读取 %s 容器日志失败：%v", container, err))
		return
	}
	lines := strings.Split(text, "\n")
	sink(fmt.Sprintf("%s 容器日志（最后 100 行）：", container))
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		sink("  " + line)
	}
}

// logsNotReady 判断错误是否只是「容器还没启动」，属于可重试状态。
func logsNotReady(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, marker := range []string{"PodInitializing", "waiting to start", "ContainerCreating", "尚未就绪"} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// waitJobStatus 等 Job 收敛：容器刚退出时 JobController 可能还没写回状态。
func (k *Kaniko) waitJobStatus(ctx context.Context, client *k8s.Client, namespace, jobName string) (k8s.JobStatus, error) {
	// 日志流提前断开（网络抖动、Pod 重启）时 Job 可能还在跑，
	// 这里的兜底要等得比一次构建更久，不能把「还在构建」误判成「未完成」。
	deadline := time.Now().Add(5 * time.Minute)
	for {
		status, err := client.JobStatus(ctx, namespace, jobName)
		if err != nil {
			return k8s.JobStatus{}, err
		}
		if status.Complete || status.Failed > 0 || status.Succeeded > 0 {
			return status, nil
		}
		if time.Now().After(deadline) {
			return status, nil
		}
		select {
		case <-ctx.Done():
			return k8s.JobStatus{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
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

// hasRegistryCredential 判断这次构建需不需要挂 docker config。
func hasRegistryCredential(spec ports.BuildSpec) bool {
	return spec.RegistryHost != "" && spec.RegistryPassword != ""
}

// regCredSecretName 是构建 Job 用的 Secret 名，与 Job 同名便于排查与清理。
func regCredSecretName(jobName string) string {
	name := jobName + "-regcred"
	if len(name) > 253 {
		name = name[:253]
	}
	return strings.TrimRight(name, "-.")
}

// dockerConfigJSON 生成 Kaniko 读取的 /kaniko/.docker/config.json。
func dockerConfigJSON(host, username, password string) (string, error) {
	auth := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	cfg := map[string]any{
		"auths": map[string]any{
			host: map[string]any{
				"username": username,
				"password": password,
				"auth":     auth,
			},
		},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(raw), nil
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

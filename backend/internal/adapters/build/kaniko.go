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
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/gitaccess"
	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"github.com/pcxx/ops-platform/internal/ports"
)

// KubeResolver 按集群 ID 返回 K8s 客户端与集群名。
type KubeResolver func(ctx context.Context, clusterID string) (*k8s.Client, string, error)

// proxyEnv 从当前进程环境变量里挑选出出网代理配置，注入构建 Job 容器。
//
// 集群节点通常没有外网，只有一台构建机（如 172.16.111.41 的 squid）可出网。
// 后端 Pod 通过 HTTP_PROXY / HTTPS_PROXY 走代理访问 Gitee / 镜像源，
// 构建 Job 是独立 Pod，不会继承这些变量，必须显式写入每个容器，
// 否则 git clone 和拉基础镜像都会 i/o timeout。
func proxyEnv() []map[string]any {
	out := make([]map[string]any, 0, 4)
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
		if v := os.Getenv(k); v != "" {
			out = append(out, map[string]any{"name": k, "value": v})
		}
	}
	return out
}

// javaProxyOpts 把出网代理翻译成 JVM 系统属性（-D 形式），供 JAVA_TOOL_OPTIONS 使用。
// JVM 不读 HTTP_PROXY/HTTPS_PROXY 环境变量，只有显式 -Dhttp.proxyHost 才生效；
// node/npm 会读环境变量（无需处理），go 编译器走 GOPROXY（由 compileSteps 组装）。
func javaProxyOpts() string {
	opts := make([]string, 0, 4)
	host, port := proxyHostPort(os.Getenv("HTTPS_PROXY"), os.Getenv("https_proxy"))
	if host == "" {
		host, port = proxyHostPort(os.Getenv("HTTP_PROXY"), os.Getenv("http_proxy"))
	}
	if host != "" {
		opts = append(opts,
			"-Dhttp.proxyHost="+host, "-Dhttp.proxyPort="+port,
			"-Dhttps.proxyHost="+host, "-Dhttps.proxyPort="+port,
		)
	}
	if no := os.Getenv("NO_PROXY"); no != "" {
		opts = append(opts, "-Dhttp.nonProxyHosts="+javaNonProxy(no))
	}
	return strings.Join(opts, " ")
}

// proxyHostPort 从 "http://host:port" 形式的代理地址中拆出 host 与 port。
// 返回 host, port（port 无显式值时给 "80"）。
func proxyHostPort(raw, rawLower string) (host, port string) {
	v := raw
	if v == "" {
		v = rawLower
	}
	if v == "" {
		return "", ""
	}
	v = strings.TrimPrefix(v, "http://")
	v = strings.TrimPrefix(v, "https://")
	if i := strings.IndexByte(v, '/'); i >= 0 {
		v = v[:i]
	}
	if i := strings.IndexByte(v, ':'); i >= 0 {
		return v[:i], v[i+1:]
	}
	return v, "80"
}

// javaNonProxy 把 NO_PROXY 的 CIDR/逗号列表转成 JVM 可识别的 "host|host" 形式。
// JVM 不支持 CIDR，只支持精确 host / 通配符 *；这里保留原值并转 | 分隔。
func javaNonProxy(no string) string {
	parts := make([]string, 0, 8)
	for _, p := range strings.Split(no, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, "|")
}

// mavenSettingsPrologue 生成一段 shell：在编译前把代理写进 Maven 的 settings.xml。
//
// Maven 3.9 的 maven-resolver 传输层不读 JVM 系统代理属性（-Dhttp.proxyHost 无效），
// 只认 settings.xml 的 <proxies> 配置。集群无外网时必须先把代理落到
// 一个固定可写路径，否则依赖下载仍会直连超时。
//
// 两个坑都要绕开，实测踩过：
//  1. <proxy> 按 protocol 与目标请求匹配：只写 http 条目时，https 请求（aliyun、
//     central 都是 https）匹配不到代理，会直接连出去直到 Connect timed out。
//     必须 http、https 各写一条。
//  2. 写 $HOME/.m2/settings.xml 依赖容器里 HOME 的值；镜像不同 HOME 可能为空或
//     不可写，静默失败后 pvn 照样直连。所以写到共享 workspace 下的固定路径，
//     由 compile 容器的 MAVEN_ARGS 显式 -s 指定，路径一定可写且不依赖 HOME。
//
// 代理地址从后端进程环境变量取（与 proxyEnv 同源）；没有代理时返回空字符串。
// 依赖回落仓库模板：内网 nexus 缺构件时再去公网取，URL 由 BUILD_MAVEN_FALLBACK 指定。
const mavenFallbackProfileTmpl = `  <profiles>
    <profile>
      <id>fallback-remote</id>
      <repositories>
        <repository>
          <id>fallback-remote</id>
          <url>%s</url>
          <releases><enabled>true</enabled></releases>
          <snapshots><enabled>false</enabled></snapshots>
        </repository>
      </repositories>
      <pluginRepositories>
        <pluginRepository>
          <id>fallback-remote</id>
          <url>%s</url>
          <releases><enabled>true</enabled></releases>
          <snapshots><enabled>false</enabled></snapshots>
        </pluginRepository>
      </pluginRepositories>
    </profile>
  </profiles>
  <activeProfiles>
    <activeProfile>fallback-remote</activeProfile>
  </activeProfiles>
`

// hostOnly 从仓库地址取主机名（去掉协议、路径和端口），用于 nonProxyHosts。
func hostOnly(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	s = strings.SplitN(s, "/", 2)[0]
	return strings.SplitN(s, ":", 2)[0]
}

func mavenSettingsPrologue() string {
	mirror := strings.TrimSpace(os.Getenv("BUILD_MAVEN_MIRROR"))

	host, port := proxyHostPort(os.Getenv("HTTPS_PROXY"), os.Getenv("https_proxy"))
	if host == "" {
		host, port = proxyHostPort(os.Getenv("HTTP_PROXY"), os.Getenv("http_proxy"))
	}
	// 既没有内网仓库镜像也没有出网代理时不用生成配置文件，保持直连行为。
	if host == "" && mirror == "" {
		return ""
	}

	nonProxy := javaNonProxy(os.Getenv("NO_PROXY"))
	if mirrorHost := hostOnly(mirror); mirrorHost != "" && !strings.Contains(nonProxy, mirrorHost) {
		// 内网仓库必须绕过代理：经 squid 转发一圈只会更慢，且 squid 只允许 443。
		if nonProxy != "" {
			nonProxy += "|"
		}
		nonProxy += mirrorHost
	}

	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	b.WriteString("<settings xmlns=\"http://maven.apache.org/SETTINGS/1.0.0\">\n")

	if mirror != "" {
		// 依赖优先走内网 nexus（已预热的构件 + 增量缓存），取不到再回落到 aliyun。
		fmt.Fprintf(&b, `  <mirrors>
    <mirror>
      <id>internal-nexus</id>
      <mirrorOf>central</mirrorOf>
      <url>%s</url>
    </mirror>
  </mirrors>
`, mirror)
	}

	if host != "" {
		proxyEntry := func(protocol string) string {
			return fmt.Sprintf(`    <proxy>
      <id>build-squid-%s</id>
      <active>true</active>
      <protocol>%s</protocol>
      <host>%s</host>
      <port>%s</port>
      <nonProxyHosts>%s</nonProxyHosts>
    </proxy>
`, protocol, protocol, host, port, nonProxy)
		}
		b.WriteString("  <proxies>\n")
		b.WriteString(proxyEntry("http"))
		b.WriteString(proxyEntry("https"))
		b.WriteString("  </proxies>\n")
	}

	if mirror != "" {
		// 默认只走内网 nexus（实测全套依赖 4 秒完成）。公网回落默认关闭：
		// 集群本来无外网，探公网只会白等几秒；真缺构件时构建会直接报
		// not found，便于按提示补传，而不是静默去外网拉。
		// 需要兜底时把 BUILD_MAVEN_FALLBACK 设成一个可访问的仓库地址即可。
		if fallback := strings.TrimSpace(os.Getenv("BUILD_MAVEN_FALLBACK")); fallback != "" {
			fmt.Fprintf(&b, mavenFallbackProfileTmpl, fallback, fallback)
		}
	}
	b.WriteString("</settings>\n")

	return fmt.Sprintf("cat > %s <<'EOF'\n%sEOF\n", mavenSettingsPath, b.String())
}

// mavenSettingsPath 是 compile 容器里生成 settings.xml 的位置。
// 放在 workspace（emptyDir，所有 initContainer 共享且可写）下，不依赖 HOME。
const mavenSettingsPath = "/workspace/.mvn-proxy-settings.xml"

// mavenArgs 返回要写进 MAVEN_ARGS 的启动参数。
//
// 只要生成了 settings.xml（有内网仓库镜像或出网代理）就要 -s 指向它；
// 两者都没有时返回空值，避免给离线/直连环境强塞一个用不上的配置文件。
func mavenArgs() string {
	if strings.TrimSpace(os.Getenv("BUILD_MAVEN_MIRROR")) != "" {
		return "-s " + mavenSettingsPath
	}
	host, _ := proxyHostPort(os.Getenv("HTTPS_PROXY"), os.Getenv("https_proxy"))
	if host == "" {
		host, _ = proxyHostPort(os.Getenv("HTTP_PROXY"), os.Getenv("http_proxy"))
	}
	if host == "" {
		return ""
	}
	return "-s " + mavenSettingsPath
}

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
	emit := sink
	sink = func(line string) { emit(gitaccess.Redact(line, spec.GitCred)) }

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

	// Job 名必须带唯一后缀。构建失败时 Job/Pod 常会留在集群里（便于事后捞日志），
	// 而 K8s 不允许同名 Job 并存：下一次发布就会在「创建 Job」这步直接失败，
	// 报一句「同名构建可能正在运行」，把真正原因（上一轮失败残留）盖掉。
	// 日志仍按发布单归档，不依赖 Job 名追溯，加随机后缀不影响可读性。
	jobName := fmt.Sprintf("build-%s-%s", sanitizeName(spec.Destination), uuid.NewString()[:6])
	buildNS := k.namespace
	if spec.BuildNamespace != "" {
		buildNS = spec.BuildNamespace
	}

	sink(fmt.Sprintf("构建目标集群：%s（%s）", clusterName, spec.ClusterID))

	if err := gitaccess.ValidateURL(spec.RepoURL); err != nil {
		return err
	}
	sink(fmt.Sprintf("代码源：%s（分支 %s）", spec.RepoURL, orDefault(spec.Branch, "master")))
	// 2. 创建 Job。
	job, err := k.buildJob(jobName, buildNS, spec)
	if err != nil {
		return err
	}
	uid, err := client.CreateJob(ctx, job)
	if err != nil {
		return err
	}
	defer client.DeleteJob(context.Background(), buildNS, jobName)
	if spec.GitCred != "" {
		name := jobName + "-git"
		if err := client.CreateSecret(ctx, buildNS, name, jobName, uid, gitaccess.Files(spec.GitCred)); err != nil {
			return err
		}
		defer client.DeleteSecret(context.Background(), buildNS, name)
	}
	// 1. 推送凭据：Kaniko 只认 /kaniko/.docker/config.json，先把配置写成 Secret。
	//    构建结束（含失败）都会删掉，凭据不会在集群里留痕。
	if hasRegistryCredential(spec) {
		cfg, cfgErr := dockerConfigJSON(spec.RegistryHost, spec.RegistryUsername, spec.RegistryPassword)
		if cfgErr != nil {
			return fmt.Errorf("生成推送凭据失败：%w", cfgErr)
		}
		secretName := regCredSecretName(jobName)
		if err := client.CreateSecret(ctx, buildNS, secretName, jobName, uid, map[string]string{"config.json": cfg}); err != nil {
			return fmt.Errorf("创建推送凭据 Secret 失败：%w", err)
		}
		defer func() { _ = client.DeleteSecret(context.Background(), buildNS, secretName) }()
	}

	sink(fmt.Sprintf("构建 Job %s/%s 已创建，等待调度", buildNS, jobName))

	// 2. 等待 Pod 出现。
	pod, err := k.waitPod(ctx, client, buildNS, jobName)
	if err != nil {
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
		return fmt.Errorf("构建超时（%s），已终止构建 Job；请检查基础镜像拉取或构建日志", k.timeout)
	}

	// 4. 判断最终状态。Job 状态可能比容器退出晚一两秒，轮询一小段时间。
	statusCtx, statusCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer statusCancel()
	status, err := k.waitJobStatus(statusCtx, client, buildNS, jobName)
	if err != nil {
		return fmt.Errorf("读取构建 Job 状态失败：%w", err)
	}

	if status.Failed > 0 || (status.Complete && status.Succeeded == 0) {
		// Kaniko 容器没跑起来时（git clone 或编译阶段失败），构建日志是空的，
		// 必须把 initContainer 的日志补出来，否则用户只看到「构建失败」无从排查。
		if streamed == 0 {
			initNames := []string{"clone"}
			if strings.TrimSpace(spec.CacheImage) != "" {
				initNames = append(initNames, "deps")
			}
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
	commit, digest, err := client.BuildResult(ctx, buildNS, pod)
	if err != nil {
		return err
	}
	if err := recordBuild(spec, commit, digest); err != nil {
		return err
	}
	sink("构建提交 " + commit)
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
		"env":             proxyEnv(),
		"volumeMounts":    []map[string]any{{"name": "workspace", "mountPath": "/workspace"}},
	}}

	if spec.GitCred != "" {
		// 按文件设权限：askpass 需要可执行位，凭据文件只需要可读。
		// 不用整卷 defaultMode：那会让密码文件也带执行位；也不能收紧到 0400，
		// 因为构建镜像可能以非 root 运行（卷文件属主是 root）。
		volumes = append(volumes, map[string]any{"name": "git-auth", "secret": map[string]any{
			"secretName": name + "-git",
			"items": []map[string]any{
				{"key": "askpass", "path": "askpass", "mode": 0555},
				{"key": "user", "path": "user", "mode": 0444},
				{"key": "password", "path": "password", "mode": 0444},
			},
		}})
		initContainers[0]["volumeMounts"] = append(initContainers[0]["volumeMounts"].([]map[string]any), map[string]any{"name": "git-auth", "mountPath": "/run/git-auth", "readOnly": true})
		initContainers[0]["env"] = append(proxyEnv(), map[string]any{"name": "LC_ALL", "value": "C"}, map[string]any{"name": "GIT_AUTH_DIR", "value": "/run/git-auth"}, map[string]any{"name": "GIT_ASKPASS", "value": "/run/git-auth/askpass"}, map[string]any{"name": "GIT_TERMINAL_PROMPT", "value": "0"})
	}
	// initContainer：编译（mvn / npm 之类）。
	// 编译是流水线步骤，不该塞进 Dockerfile：镜像只管运行，代码怎么编由这里决定。
	// 它在 clone 之后、kaniko 之前顺序执行，产物直接落在共享 workspace 里，
	// kaniko 随后 --context=dir:///workspace 就能看到 jar，Dockerfile 只需 COPY。
	if len(spec.BuildCommands) > 0 {
		if strings.TrimSpace(spec.BuildImage) == "" {
			return k8s.JobSpec{}, fmt.Errorf("平台内构建失败：配置了编译步骤但没指定编译镜像（BuildImage）")
		}
		// initContainer：依赖缓存预热（可选，先于 compile 执行）。
		// 平台内构建每次都是全新 Pod，工作区 .m2 是空的，mvn 得把插件和依赖整套
		// 重新下载（实测 3 分半，占整条流水线 87% 的时间）。从内网缓存镜像把现成的
		// .m2 拷进工作区即可命中本地仓库；缓存里没有的新依赖仍会在线补齐，不影响正确性。
		if cacheImage := strings.TrimSpace(spec.CacheImage); cacheImage != "" {
			initContainers = append(initContainers, map[string]any{
				"name":            "deps",
				"image":           cacheImage,
				"imagePullPolicy": "IfNotPresent",
				"command":         []string{"/bin/sh", "-c"},
				"args": []string{
					"mkdir -p /workspace/.m2 && " +
						"if [ -d /m2 ]; then cp -a /m2/. /workspace/.m2/ && echo \"已导入依赖缓存\"; " +
						"else echo \"缓存镜像无 /m2，跳过\"; fi",
				},
				"volumeMounts": []map[string]any{{"name": "workspace", "mountPath": "/workspace"}},
			})
		}

		// Maven 3.9 的 maven-resolver 传输层不读 JVM 系统代理属性（-Dhttp.proxyHost 无效），
		// 只认 settings.xml 的 <proxies>。集群无外网时必须在编译前生成一份带代理的
		// settings.xml（写 workspace 固定路径，见 mavenSettingsPrologue），
		// 否则依赖下载仍会直连超时。没有代理时 prologue 为空，行为不变。
		prologue := mavenSettingsPrologue()
		compileCmd := prologue + strings.Join(spec.BuildCommands, " && ")
		initContainers = append(initContainers, map[string]any{
			"name":            "compile",
			"image":           spec.BuildImage,
			"imagePullPolicy": "IfNotPresent",
			"command":         []string{"/bin/sh", "-c"},
			"args":            []string{compileCmd},
			// Maven 默认把依赖下载到 $HOME/.m2；容器里 HOME 不一定有值，
			// 显式给一个可写目录，避免 mvn 在只读路径上失败。
			"env": append(proxyEnv(), []map[string]any{
				{"name": "HOME", "value": "/root"},
				{"name": "MAVEN_OPTS", "value": "-Dmaven.repo.local=/workspace/.m2"},
				// JVM 不读 HTTP_PROXY 环境变量：mvn 下载依赖走 aliyun/central 时
				// 必须显式注入 -Dhttp(s).proxyHost/Port，否则集群无外网会 Connect timed out。
				{"name": "JAVA_TOOL_OPTIONS", "value": javaProxyOpts()},
				// MAVEN_ARGS 由 mvn 3.9 自动拼到命令行前面，与用户命令里的 -s 互不干扰；
				// 这样不必改各语言的编译命令，也能让 mvn 读到带代理的 settings.xml。
				{"name": "MAVEN_ARGS", "value": mavenArgs()},
			}...),
			"volumeMounts": []map[string]any{{"name": "workspace", "mountPath": "/workspace"}},
			"workingDir":   "/workspace",
		})
	}

	// 主容器：Kaniko 构建。
	// 推送凭据不能内嵌进 --destination：Kaniko 会把它当成非法 registry 地址直接失败，
	// 只能通过挂载 /kaniko/.docker/config.json 提供（见 Run 里创建的 Secret）。
	kanikoArgs := []string{
		"--context=dir:///workspace", "--digest-file=/dev/termination-log",
		"--destination=" + spec.Destination,
		"--dockerfile=" + dockerfileArg(spec.DockerfilePath),
		"--cache=true",
		// 大基础镜像（如 JDK）解压时压缩缓存会明显拖慢甚至卡住；
		// 用磁盘换时间，并让镜像层下载失败时自动重试。
		"--compressed-caching=false",
		"--image-download-retry=3",
	}
	if spec.RegistryInsecure {
		// Kaniko 的 push / pull 是两个独立开关，纯 HTTP 的内网 registry 两个都要开：
		//   --insecure      推送时允许 http（否则 push 阶段报 server gave HTTP response to HTTPS client）
		//   --insecure-pull 拉取基础镜像时允许 http（Dockerfile 的 FROM 走这条路，
		//                   只开 --insecure 时会在 Retrieving image manifest 处失败）
		kanikoArgs = append(kanikoArgs, "--insecure", "--insecure-pull")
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
		"env":             proxyEnv(),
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
		BackoffLimit:          &noRetry,
		ActiveDeadlineSeconds: int64(k.timeout.Seconds()) + 60,
	}, nil
}

// Record HEAD from the isolated checkout in the init container termination message.
func (k *Kaniko) cloneCommand(spec ports.BuildSpec) string {
	branch := orDefault(spec.Branch, "master")
	// clone 镜像可能以非 root 用户运行（如 ci-jnlp 的 jenkins），而 emptyDir
	// 挂载出来的 /workspace 属主是 root；不显式信任该目录，git 会以
	// "detected dubious ownership in repository at '/workspace'" 直接失败。
	cmd := "set -eu; git -c safe.directory=/workspace clone --depth 1 --branch " + shellQuote(branch) + " -- " + shellQuote(spec.RepoURL) + " /workspace; cd /workspace; test \"$(git -c safe.directory=/workspace symbolic-ref HEAD)\" = " + shellQuote("refs/heads/"+branch) + "; sha=$(git -c safe.directory=/workspace rev-parse HEAD); "
	if spec.ExpectedCommit != "" {
		cmd += "test \"$sha\" = " + shellQuote(spec.ExpectedCommit) + "; "
	}
	return cmd + "printf %s \"$sha\" > /dev/termination-log"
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
	// 留出 "build-" 前缀与 6 位随机后缀的空间（K8s 名称上限 63）。
	if len(out) > 45 {
		out = out[:45]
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

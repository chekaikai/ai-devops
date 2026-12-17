package builtin

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/modules/connectivity"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

// DockerHostResolver 按 ID / 名称 / IP 解析纳管 Docker 主机。
type DockerHostResolver func(ctx context.Context, ref string) (name, ip string, creds connectivity.Credentials, err error)

// DockerRegistryCred 是拉取私有镜像所需的最小凭据。
type DockerRegistryCred struct {
	Host     string
	Username string
	Password string
}

// DockerRegistryResolver 按仓库 ID/名称或镜像地址解析拉取凭据（允许返回零值表示匿名拉取）。
type DockerRegistryResolver func(ctx context.Context, registryID, image string) (DockerRegistryCred, error)

type sshExecFunc func(ctx context.Context, ip string, creds connectivity.Credentials, script string) (string, error)

var (
	dockerContainerPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	dockerNetworkPattern   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
)

type deployDockerPlugin struct {
	lock        deploy.TargetLocker
	resolveHost DockerHostResolver
	resolveCred DockerRegistryResolver
	exec        sshExecFunc
}

// RegisterDockerDeployment 注册面向纳管 Docker 主机的容器发布插件（deploy-docker）。
func RegisterDockerDeployment(reg *plugins.Registry, resolveHost DockerHostResolver, resolveCred DockerRegistryResolver, lockers ...deploy.TargetLocker) error {
	p := deployDockerPlugin{
		resolveHost: resolveHost,
		resolveCred: resolveCred,
		exec:        connectivity.Exec,
	}
	if len(lockers) > 0 {
		p.lock = lockers[0]
	}
	if err := reg.Register(p); err != nil {
		return err
	}
	return reg.Describe(p.Name(), p.Version(), "在纳管 Docker 主机上拉取镜像并重建运行容器", "Docker 主机")
}

func (deployDockerPlugin) Name() string    { return "deploy-docker" }
func (deployDockerPlugin) Version() string { return "v1" }

func (p deployDockerPlugin) Execute(ctx context.Context, input map[string]any) (map[string]any, error) {
	return p.ExecuteStream(ctx, input, func(string) {})
}

func (p deployDockerPlugin) ExecuteStream(ctx context.Context, input map[string]any, log func(string)) (map[string]any, error) {
	str := func(key string) string { v, _ := input[key].(string); return strings.TrimSpace(v) }

	hostRef := str("dockerHostId")
	if hostRef == "" {
		return nil, fmt.Errorf("需要选择 Docker 主机（dockerHostId）")
	}
	image := str("image")
	if err := deploy.ValidateImageReference(image); err != nil {
		return nil, err
	}
	container := str("container")
	if !dockerContainerPattern.MatchString(container) {
		return nil, fmt.Errorf("容器名称非法（container）：仅允许字母数字开头，含 _ . -")
	}
	restartPolicy := str("restartPolicy")
	if restartPolicy == "" {
		restartPolicy = "unless-stopped"
	}
	switch restartPolicy {
	case "no", "always", "unless-stopped", "on-failure":
	default:
		return nil, fmt.Errorf("restartPolicy 只能是 no / always / unless-stopped / on-failure")
	}
	network := str("network")
	if network != "" && !dockerNetworkPattern.MatchString(network) {
		return nil, fmt.Errorf("网络名称非法（network）")
	}

	ports := parseStringList(input["ports"])
	volumes := parseStringList(input["volumes"])
	envs := parseEnvList(input["env"])
	healthCmd := str("healthCmd")
	registryID := str("registryId")
	autoRollback := parseBool(input["autoRollback"])

	if p.resolveHost == nil {
		return nil, fmt.Errorf("Docker 主机解析器未配置")
	}
	hostName, hostIP, creds, err := p.resolveHost(ctx, hostRef)
	if err != nil {
		return nil, fmt.Errorf("解析 Docker 主机 %q 失败：%w", hostRef, err)
	}
	execFn := p.exec
	if execFn == nil {
		execFn = connectivity.Exec
	}

	if p.lock != nil {
		keys := []string{deploy.HostKey(hostIP)}
		unlock, lockErr := p.lock(ctx, keys...)
		if lockErr != nil {
			return nil, lockErr
		}
		defer unlock()
	}
	log(fmt.Sprintf("目标 Docker 主机：%s (%s)，容器：%s，镜像：%s", hostName, hostIP, container, image))

	// 1. 私有镜像仓库登录（密码经 stdin 传入，不写入日志）。
	if p.resolveCred != nil {
		if cred, cerr := p.resolveCred(ctx, registryID, image); cerr == nil && cred.Host != "" && cred.Username != "" && cred.Password != "" {
			log(fmt.Sprintf("登录镜像仓库 %s（用户 %s）", cred.Host, cred.Username))
			loginScript := fmt.Sprintf("printf '%%s\\n' %s | docker login %s -u %s --password-stdin",
				shellQuote(cred.Password), shellQuote(cred.Host), shellQuote(cred.Username))
			if out, lerr := execFn(ctx, hostIP, creds, loginScript); lerr != nil {
				return nil, fmt.Errorf("Docker 登录镜像仓库 %s 失败：%w", cred.Host, lerr)
			} else if strings.TrimSpace(out) != "" {
				log(strings.TrimSpace(out))
			}
		}
	}

	// 2. 拉取镜像。
	log("拉取镜像：" + image)
	if out, err := execFn(ctx, hostIP, creds, "docker pull "+shellQuote(image)); err != nil {
		return nil, fmt.Errorf("拉取镜像失败：%w", err)
	} else if strings.TrimSpace(out) != "" {
		log(strings.TrimSpace(out))
	}

	// 2.5 记录当前容器使用的旧镜像（供失败自动回滚）。
	previousImage := ""
	if autoRollback {
		if out, ierr := execFn(ctx, hostIP, creds,
			fmt.Sprintf("docker inspect --format '{{.Config.Image}}' %s 2>/dev/null || true", shellQuote(container))); ierr == nil {
			previousImage = strings.TrimSpace(out)
		}
	}

	buildRunScript := func(targetImage string) string {
		runArgs := []string{
			"docker", "run", "-d",
			"--name", shellQuote(container),
			"--restart", shellQuote(restartPolicy),
		}
		if network != "" {
			runArgs = append(runArgs, "--network", shellQuote(network))
		}
		for _, port := range ports {
			runArgs = append(runArgs, "-p", shellQuote(port))
		}
		for _, vol := range volumes {
			runArgs = append(runArgs, "-v", shellQuote(vol))
		}
		for _, kv := range envs {
			runArgs = append(runArgs, "-e", shellQuote(kv))
		}
		runArgs = append(runArgs, shellQuote(targetImage))
		return fmt.Sprintf("docker rm -f %s >/dev/null 2>&1 || true\n%s",
			shellQuote(container), strings.Join(runArgs, " "))
	}

	rollbackDocker := func(cause error) error {
		if !autoRollback || previousImage == "" || previousImage == image {
			return cause
		}
		log("容器发布失败，触发自动回滚至上一版本镜像：" + previousImage)
		if _, rbErr := execFn(ctx, hostIP, creds, buildRunScript(previousImage)); rbErr != nil {
			return fmt.Errorf("%w；自动回滚失败：%v", cause, rbErr)
		}
		log("已自动回滚容器至镜像：" + previousImage)
		return fmt.Errorf("%w（已自动回滚至 %s）", cause, previousImage)
	}

	// 3. 停止并移除旧容器，启动新容器。
	log("重建并启动容器：" + container)
	if out, err := execFn(ctx, hostIP, creds, buildRunScript(image)); err != nil {
		return nil, rollbackDocker(fmt.Errorf("启动容器 %s 失败：%w", container, err))
	} else if strings.TrimSpace(out) != "" {
		log("容器 ID：" + strings.TrimSpace(out))
	}

	// 4. 校验容器运行状态（+ 可选自定义健康检查）。
	checkOut, err := execFn(ctx, hostIP, creds,
		fmt.Sprintf("docker inspect --format '{{.State.Running}}' %s", shellQuote(container)))
	if err != nil || strings.TrimSpace(checkOut) != "true" {
		return nil, rollbackDocker(fmt.Errorf("容器 %s 未处于运行状态（inspect=%q, err=%v）", container, strings.TrimSpace(checkOut), err))
	}
	if healthCmd != "" {
		log("执行健康检查：" + healthCmd)
		if out, err := execFn(ctx, hostIP, creds, healthCmd); err != nil {
			return nil, rollbackDocker(fmt.Errorf("容器健康检查失败：%w", err))
		} else if strings.TrimSpace(out) != "" {
			log(strings.TrimSpace(out))
		}
	}
	log(fmt.Sprintf("容器 %s 已在 %s 上就绪", container, hostName))

	return map[string]any{
		"dockerHost":    hostName,
		"container":     container,
		"image":         image,
		"previousImage": previousImage,
		"strategy":      "docker",
	}, nil
}

func parseEnvList(v any) []string {
	if m, ok := v.(map[string]any); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]string, 0, len(keys))
		for _, k := range keys {
			if kt := strings.TrimSpace(k); kt != "" {
				out = append(out, fmt.Sprintf("%s=%v", kt, m[k]))
			}
		}
		return out
	}
	return parseStringList(v)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

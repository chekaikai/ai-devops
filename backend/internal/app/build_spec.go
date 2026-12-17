package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/modules/catalog"
	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"github.com/pcxx/ops-platform/internal/modules/registries"
	"github.com/pcxx/ops-platform/internal/modules/releases"
	"github.com/pcxx/ops-platform/internal/ports"
)

// resolveBuildSpec 把 catalog 的构建配置 + 仓库推送凭据 + 目标集群，
// 翻译成 releases 只依赖的最小 BuildSpec。返回 (nil, nil) 表示该服务不适用。
func (a *App) resolveBuildSpec(ctx context.Context, row releases.Row, service catalog.ServiceRow) (*ports.BuildSpec, error) {
	if strings.TrimSpace(service.RepoURL) == "" {
		return nil, nil // 无代码仓库，无法平台构建，回落原路径
	}
	// 分支：发布单指定 > 绑定默认分支 > master。
	branch := strings.TrimSpace(row.Branch)
	if branch == "" {
		b, err := a.catalogRepo.ReadBindings(ctx, service.ID)
		if err == nil {
			branch = b.DefaultBranch
		}
	}
	if branch == "" {
		branch = "master"
	}

	// git 凭据（私有仓库）。
	gitCred, err := a.catalogService.GitCredential(ctx, service.ID)
	if err != nil {
		return nil, err
	}

	// 目标镜像与部署阶段严格一致。
	image, _, _ := strings.Cut(strings.TrimSpace(row.Image), "@")
	if image == "" {
		image = row.Target.Image(row.ServiceKey, row.Version)
	}

	// 仓库推送凭据：发布单上的仓库过期 / 已删除时按默认仓库兜底，
	// 否则 Kaniko 会以匿名身份推送，报一个看不懂的 UNAUTHORIZED。
	cred, err := a.registrySvc.PushCredentialFor(ctx, row.RegistryID, image)
	if err != nil {
		return nil, err
	}
	// Harbor 的镜像地址必须是「host/项目/镜像名」。只写到项目这一级时
	// registry 会报 invalid repository name，这里提前拦住并给出能照抄的写法。
	if cred.Kind == registries.KindHarbor && cred.Host != "" {
		project := cred.Project
		if project == "" {
			project = "library"
		}
		rest := strings.TrimPrefix(image, cred.Host+"/")
		name := strings.SplitN(rest, ":", 2)[0]
		if rest == image || !strings.Contains(name, "/") {
			return nil, fmt.Errorf("镜像地址需要包含项目与镜像名，例如 %s/%s/%s；当前为 %s",
				cred.Host, project, service.Key, image)
		}
	}

	// 构建方式按部署目标分流：K8s 用 Kaniko 构建 Pod，虚拟机用本机 docker build。
	method := ports.BuildMethodDocker
	clusterID := ""
	buildNS := ""
	artifactPath := ""
	artifactDest := ""
	artifactURL := ""
	if row.TargetType == deploy.TypeK8s || row.Target.Type == deploy.TypeK8s {
		method = ports.BuildMethodKaniko
		clusterID = row.Target.ClusterID
		// 构建 Job 不落在业务命名空间：否则 K8s 页面上会多出一个 build-xxx Pod，
		// 看起来像「服务又被起了一个实例」。统一用 BUILD_NAMESPACE（默认 default）。
		buildNS = ""
	} else if row.Target.ArtifactType == deploy.ArtifactJar || row.Target.ArtifactType == deploy.ArtifactWar {
		// jar/war 部署：构建完成后从镜像里导出制品，落到制品库并生成签名下载 URL。
		artifactPath = deriveArtifactPath(row.Target.ArtifactType, row.Target.Artifact, service.Key, row.Version)
		ext := "jar"
		if row.Target.ArtifactType == deploy.ArtifactWar {
			ext = "war"
		}
		rel := a.artifactStore.RelPath(service.Key, row.Version, ext)
		artifactDest = a.artifactStore.AbsPath(rel)
		artifactURL = a.artifactStore.SignURL(rel)
	}

	// 语言以「发布单上选的」为准（新增发布时选定，落库后固定），
	// 历史单没有这一列时退回服务目录的 runtime；BASE_IMAGE 注入同样按此语言选择。
	runtime := strings.TrimSpace(row.Language)
	if runtime == "" {
		runtime = service.Runtime
	}
	var buildCommands []string
	buildImage := ""
	if method == ports.BuildMethodKaniko {
		buildCommands, buildImage = compileSteps(runtime, service)
	}

	return &ports.BuildSpec{
		Method:           method,
		ClusterID:        clusterID,
		BuildNamespace:   buildNS,
		RepoURL:          service.RepoURL,
		Branch:           branch,
		GitCred:          gitCred,
		DockerfilePath:   service.DockerfilePath,
		BuildArgs:        withBaseImage(parseBuildArgs(service.BuildArgs), service, runtime, a.cfg.Adapters.Build.BaseImages),
		BuildCommands:    buildCommands,
		BuildImage:       buildImage,
		CacheImage:       cacheImageFor(runtime, a.cfg.Adapters.Build.CacheImages),
		Destination:      image,
		RegistryHost:     cred.Host,
		RegistryUsername: cred.Username,
		RegistryPassword: cred.Password,
		RegistryInsecure: cred.Insecure,
		ArtifactPath:     artifactPath,
		ArtifactDest:     artifactDest,
		ArtifactURL:      artifactURL,
	}, nil
}

// parseBuildArgs 把服务上存的 JSON 数组（如 ["K=V","A=B"]）解析成 map。
// 非法值静默跳过，构建参数本就不该是发布失败的原因。
func parseBuildArgs(raw string) map[string]string {
	if raw == "" || raw == "[]" {
		return nil
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil
	}
	out := make(map[string]string, len(list))
	for _, item := range list {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// cacheImageFor 按语言挑依赖缓存种子镜像。
func cacheImageFor(runtime string, images map[string]string) string {
	if img := strings.TrimSpace(images[releases.NormalizeLanguage(runtime)]); img != "" {
		return img
	}
	return releases.CacheImageFor(runtime)
}

// withBaseImage 给构建参数补上 BASE_IMAGE（Dockerfile 的 FROM 兜底）。
func withBaseImage(args map[string]string, service catalog.ServiceRow, runtime string, images map[string]string) map[string]string {
	if args != nil {
		if _, ok := args["BASE_IMAGE"]; ok {
			return args
		}
	}
	img := strings.TrimSpace(service.BuildBaseImage)
	if img == "" {
		img = strings.TrimSpace(images[releases.NormalizeLanguage(runtime)])
	}
	if img == "" {
		img = releases.BaseImageFor(runtime)
	}
	if img == "" {
		return args
	}
	out := make(map[string]string, len(args)+1)
	for k, v := range args {
		out[k] = v
	}
	out["BASE_IMAGE"] = img
	return out
}

// buildClusterConn 从 .env 读取独立构建集群的连接参数。
// 返回 (conn, false) 表示未配置，调用方回落到发布目标自身的集群。
func (a *App) buildClusterConn(cfg config.Config) (k8s.RawClusterConn, bool) {
	bc := cfg.Adapters.Build
	if strings.TrimSpace(bc.BuildClusterKubeconfig) == "" &&
		strings.TrimSpace(bc.BuildClusterAPIServer) == "" {
		return k8s.RawClusterConn{}, false
	}
	return k8s.RawClusterConn{
		Kubeconfig: bc.BuildClusterKubeconfig,
		APIServer:  bc.BuildClusterAPIServer,
		Token:      bc.BuildClusterToken,
		CACert:     bc.BuildClusterCACert,
		SkipTLS:    bc.BuildClusterInsecure,
		Namespace:  bc.BuildNamespace,
	}, true
}

// deriveArtifactPath 推导 jar/war 制品在构建镜像内的路径。
func deriveArtifactPath(artifactType, artifact, serviceKey, version string) string {
	if strings.TrimSpace(artifact) != "" {
		return artifact
	}
	ext := ".jar"
	if artifactType == deploy.ArtifactWar {
		ext = ".war"
	}
	return "/app/" + serviceKey + "-" + version + ext
}

// compileSteps 按服务运行时给出「构建前的编译步骤」与要用的镜像。
func compileSteps(runtime string, service catalog.ServiceRow) ([]string, string) {
	tc, ok := releases.ToolchainFor(runtime)
	if !ok {
		return nil, ""
	}
	tc = tc.WithOverrides(service.BuildImage, releases.SplitCommands(service.BuildCommands), service.BuildBaseImage)
	if strings.TrimSpace(tc.Image) == "" {
		return nil, ""
	}
	return append([]string(nil), tc.CompileCmds...), tc.Image
}

// Package app 是组装根：在这里把仓储、领域服务、适配器、路由显式串起来。
//
// 这里只做 wiring，不写任何业务判断。想搞清楚「谁依赖谁」，看这一个文件就够。
package app

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/adapters"
	buildadapter "github.com/pcxx/ops-platform/internal/adapters/build"
	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/modules/aiops"
	"github.com/pcxx/ops-platform/internal/modules/approvals"
	"github.com/pcxx/ops-platform/internal/modules/artifacts"
	"github.com/pcxx/ops-platform/internal/modules/assistant"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/auth"
	"github.com/pcxx/ops-platform/internal/modules/catalog"
	"github.com/pcxx/ops-platform/internal/modules/configs"
	"github.com/pcxx/ops-platform/internal/modules/connectivity"
	"github.com/pcxx/ops-platform/internal/modules/dashboard"
	"github.com/pcxx/ops-platform/internal/modules/docker"
	"github.com/pcxx/ops-platform/internal/modules/hosts"
	"github.com/pcxx/ops-platform/internal/modules/hosts/terminal"
	"github.com/pcxx/ops-platform/internal/modules/integrations"
	"github.com/pcxx/ops-platform/internal/modules/k8s"
	"github.com/pcxx/ops-platform/internal/modules/metrics"
	"github.com/pcxx/ops-platform/internal/modules/monitoring"
	"github.com/pcxx/ops-platform/internal/modules/registries"
	"github.com/pcxx/ops-platform/internal/modules/releases"
	"github.com/pcxx/ops-platform/internal/modules/settings"
	"github.com/pcxx/ops-platform/internal/modules/users"
	"github.com/pcxx/ops-platform/internal/notify"
	"github.com/pcxx/ops-platform/internal/ports"
	"github.com/pcxx/ops-platform/internal/store"
)

// App 持有全部长生命周期依赖。
type App struct {
	cfg     config.Config
	db      *store.DB
	log     *slog.Logger
	started time.Time
	handler http.Handler

	cipher *cryptox.Cipher

	// 制品存储（jar/war 制品落盘与签名下载）。
	artifactStore *artifacts.Store

	// ── 仓储层 ──────────────────────────────────────────────
	auditRepo       *audit.Repository
	authRepo        *auth.Repository
	hostRepo        *hosts.Repository
	catalogRepo     *catalog.Repository
	releaseRepo     *releases.Repository
	approvalRepo    *approvals.Repository
	configRepo      *configs.Repository
	jobsRepo        *jobs.Repository
	integrationRepo *integrations.Repository
	monitorRepo     *monitoring.Repository
	k8sRepo         *k8s.Repository
	dockerRepo      *docker.Repository
	aiopsRepo       *aiops.Repository
	userRepo        *users.Repository
	registryRepo    *registries.Repository
	settingsRepo    *settings.Repository

	// ── 任务队列 ────────────────────────────────────────────
	dispatcher *jobs.Dispatcher

	// AIOps 自动巡检的停止信号：Close 时取消正在进行的巡检并等待 goroutine 退出。
	aiopsCancel context.CancelFunc
	aiopsDone   chan struct{}

	// ── 服务层 ──────────────────────────────────────────────
	metricsSvc      *metrics.Service
	authService     *auth.Service
	hostService     *hosts.Service
	terminalService *terminal.Service
	catalogService  *catalog.Service
	approvalService *approvals.Service
	releaseService  *releases.Service
	configService   *configs.Service
	integrationSvc  *integrations.Service
	monitorSvc      *monitoring.Service
	k8sSvc          *k8s.Service
	dockerSvc       *docker.Service
	aiopsSvc        *aiops.Service
	aiopsAgentSvc   *aiops.AgentService
	assistantSvc    *assistant.Service
	userService     *users.Service
	registrySvc     *registries.Service
	settingsSvc     *settings.Service

	// ── HTTP 层 ─────────────────────────────────────────────
	authHandler        *auth.Handler
	hostHandler        *hosts.Handler
	catalogHandler     *catalog.Handler
	releaseHandler     *releases.Handler
	configHandler      *configs.Handler
	auditHandler       *audit.Handler
	dashboardHandler   *dashboard.Handler
	integrationHandler *integrations.Handler
	monitorHandler     *monitoring.Handler
	k8sHandler         *k8s.Handler
	dockerHandler      *docker.Handler
	aiopsHandler       *aiops.Handler
	assistantHandler   *assistant.Handler
	userHandler        *users.Handler
	registryHandler    *registries.Handler
	settingsHandler    *settings.Handler
}

// New 装配整个应用。加密密钥不合法、真实适配器参数缺失这类问题必须在启动时就暴露。
func New(cfg config.Config, db *store.DB, log *slog.Logger) (*App, error) {
	cipher, err := cryptox.New(cfg.CredentialKey)
	if err != nil {
		return nil, err
	}

	bundle, err := adapters.NewBundle(cfg, log)
	if err != nil {
		return nil, err
	}

	a := &App{
		cfg:     cfg,
		db:      db,
		log:     log,
		started: time.Now(),
		cipher:  cipher,
	}

	// 制品存储：jar/war 制品的落盘与签名下载（复用 CREDENTIAL_KEY 做 HMAC）。
	a.artifactStore = artifacts.NewStore(cfg.ArtifactDir, cfg.CredentialKey)

	// 仓储层
	a.auditRepo = audit.NewRepository(db)
	a.authRepo = auth.NewRepository(db)
	a.hostRepo = hosts.NewRepository(db)
	a.catalogRepo = catalog.NewRepository(db)
	a.releaseRepo = releases.NewRepository(db)
	a.approvalRepo = approvals.NewRepository(db)
	a.configRepo = configs.NewRepository(db)
	a.jobsRepo = jobs.NewRepository(db)
	a.integrationRepo = integrations.NewRepository(db)
	a.monitorRepo = monitoring.NewRepository(db)
	a.k8sRepo = k8s.NewRepository(db)
	a.dockerRepo = docker.NewRepository(db)
	a.aiopsRepo = aiops.NewRepository(db)
	a.userRepo = users.NewRepository(db)
	a.registryRepo = registries.NewRepository(db)
	a.settingsRepo = settings.NewRepository(db)

	// 指标服务（缓存 10 秒，与 Node 版一致）
	a.metricsSvc = metrics.NewService(bundle.Metrics, 10*time.Second, log)

	// 服务层
	a.authService = auth.NewService(a.authRepo, a.auditRepo, cfg.Auth, log)
	a.hostService = hosts.NewService(a.hostRepo, a.metricsSvc, a.auditRepo, cipher, cfg.Adapters.Metrics.SSH, log)
	a.catalogService = catalog.NewService(a.catalogRepo, cipher)
	a.approvalService = approvals.NewService(a.approvalRepo)
	a.integrationSvc = integrations.NewService(a.integrationRepo, cipher, a.auditRepo, log)
	a.k8sSvc = k8s.NewService(a.k8sRepo, cipher, a.auditRepo, log)
	a.dockerSvc = docker.NewService(a.dockerRepo, cipher, a.auditRepo, cfg.Adapters.Metrics.SSH, log)
	a.monitorSvc = monitoring.NewService(a.monitorRepo, cipher, a.auditRepo, a.hostSnapshots, log)
	a.registrySvc = registries.NewService(a.registryRepo, cipher, a.auditRepo, log)
	a.settingsSvc = settings.NewService(a.settingsRepo, log)

	// 通知器：把 settings 里的 webhook / SMTP / 企业微信配置接到推送通道，
	// 供「告警自动推送」和「设置页测试通知」共用。
	notifier := notify.New(func(ctx context.Context) (map[string]string, error) {
		return a.settingsRepo.All(ctx)
	}, log)
	a.settingsSvc.TestNotify = notifier.TestChannel

	// 平台内构建引擎（不依赖外部 Jenkins）。开启 PLATFORM_BUILD=kaniko 时装配，
	// 否则 bundle.Build 保持 nil，发布流水线使用服务绑定的 Jenkins 集成。
	// 两种引擎并存：K8s 目标走 Kaniko 构建 Pod，虚拟机目标走本机 docker build。
	if cfg.Adapters.Build.Mode == "kaniko" {
		// K8s 部署目标需要 Kaniko：优先独立构建集群，回落到目标集群本身。
		kanikoEngine := buildadapter.NewKaniko(
			func(ctx context.Context, clusterID string) (*k8s.Client, string, error) {
				if conn, ok := a.buildClusterConn(cfg); ok {
					client, err := k8s.NewClientFromRaw(conn)
					if err != nil {
						return nil, "", err
					}
					return client, "构建集群", nil
				}
				return a.k8sSvc.ClientFor(ctx, clusterID)
			},
			cfg.Adapters.Build.KanikoImage,
			cfg.Adapters.Build.GitImage,
			cfg.Adapters.Build.BuildNamespace,
			cfg.Adapters.Build.Timeout,
			cfg.Adapters.Build.RegistryMirrors...,
		)
		dockerEngine := buildadapter.NewDockerBuilder("", cfg.Adapters.Build.Timeout)
		bundle.Build = buildadapter.NewRouter(kanikoEngine, dockerEngine)
		log.Info("平台内构建已开启", "mode", "kaniko+docker", "namespace", cfg.Adapters.Build.BuildNamespace)
	}

	// 服务级 Jenkins/GitLab 绑定：由组装层把 catalog 的绑定字段翻译成领域能力，
	// releases 包只依赖函数签名，不认识 integrations / catalog 的存储细节。
	resolveBindings := func(ctx context.Context, serviceID string) (catalog.Bindings, error) {
		return a.catalogRepo.ReadBindings(ctx, serviceID)
	}
	commitResolver := func(ctx context.Context, serviceID, branch string) (string, string, error) {
		b, err := resolveBindings(ctx, serviceID)
		if err != nil || b.GitLabIntegrationID == "" {
			return "", "", err
		}
		return a.integrationSvc.LatestCommit(ctx, b.GitLabIntegrationID, b.GitLabProject, branch)
	}
	jenkinsResolver := func(ctx context.Context, serviceID string) (ports.Jenkins, error) {
		b, err := resolveBindings(ctx, serviceID)
		if err != nil || b.JenkinsIntegrationID == "" {
			return nil, err
		}
		return a.integrationSvc.JenkinsFor(ctx, b.JenkinsIntegrationID)
	}

	// 平台内构建规格组装：把 catalog 的构建配置 + 仓库推送凭据 + 目标集群，
	// 翻译成 releases 只依赖的最小 BuildSpec。返回 (nil, nil) 表示该服务不适用。
	buildResolver := func(ctx context.Context, row releases.Row, service catalog.ServiceRow) (*ports.BuildSpec, error) {
		if strings.TrimSpace(service.RepoURL) == "" {
			return nil, nil // 无代码仓库，无法平台构建，回落原路径
		}
		// 分支：发布单指定 > 绑定默认分支 > master。
		branch := strings.TrimSpace(row.Branch)
		if branch == "" {
			b, err := resolveBindings(ctx, service.ID)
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
		image := strings.TrimSpace(row.Image)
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

		// 编译步骤：只在 K8s + Kaniko 这条链路上做。
		// Kaniko 只执行 Dockerfile，不会替你先跑 mvn；而编译属于流水线，
		// 不该写进 Dockerfile。所以在这里按运行时生成编译命令，交给构建 Job
		// 在 clone 之后、kaniko 之前执行（与 Jenkinsfile 里的 mvn 是同一个角色）。
		//
		// 语言以「发布单上选的」为准（新增发布时选定，落库后固定），
		// 历史单没有这一列时退回服务目录的 runtime。
		var buildCommands []string
		buildImage := ""
		// 语言以「发布单上选的」为准（新增发布时选定，落库后固定），
		// 历史单没有这一列时退回服务目录的 runtime。
		// 提到块外：BASE_IMAGE 注入也需要按语言选内网基础镜像。
		runtime := strings.TrimSpace(row.Language)
		if runtime == "" {
			runtime = service.Runtime
		}
		if method == ports.BuildMethodKaniko {
			buildCommands, buildImage = compileSteps(runtime, cfg.Adapters.Build)
		}

		return &ports.BuildSpec{
			Method:           method,
			ClusterID:        clusterID,
			BuildNamespace:   buildNS,
			RepoURL:          service.RepoURL,
			Branch:           branch,
			GitCred:          gitCred,
			DockerfilePath:   service.DockerfilePath,
			BuildArgs:        withBaseImage(parseBuildArgs(service.BuildArgs), runtime, cfg.Adapters.Build.BaseImages),
			BuildCommands:    buildCommands,
			BuildImage:       buildImage,
			CacheImage:       cacheImageFor(runtime, cfg.Adapters.Build.CacheImages),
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

	events := releases.NewEventStore(db)
	a.releaseService = releases.NewService(
		a.releaseRepo, a.approvalRepo, a.catalogService, a.jobsRepo, events, a.auditRepo, db, log, commitResolver,
		// 脚本渲染要知道「平台内构建有没有开」：开了，未绑定 Jenkins 的服务
		// 由平台自己跑 Kaniko，脚本就渲染成平台内构建的样子而不是 Jenkinsfile。
		cfg.Adapters.Build.Mode == "kaniko")

	// 配置下发后端：ssh 时直接 SSH 到纳管主机推送配置，不依赖 Ansible；
	// ansible 时使用 NewBundle 已装配的真实执行器。
	a.configService = configs.NewService(a.configRepo, a.catalogService, a.jobsRepo, bundle, a.auditRepo, log)
	if cfg.Adapters.ConfigDeploy.Backend == "ssh" {
		cfgDep := cfg.Adapters.ConfigDeploy
		resolve := func(ctx context.Context, group string) ([]connectivity.Host, error) {
			return a.hostService.HostsByGroup(ctx, group)
		}
		bundle.Automation = configs.NewSSHPush(resolve, cfgDep.TargetDir, cfgDep.ReloadCmd, cfgDep.Timeout)
		log.Info("配置下发使用 SSH 直连", "backend", "ssh")
	}

	// 双栈发布目标：K8s 走集群 REST，虚拟机走纳管主机 SSH。
	// 两个 resolver 都只回传内存中的连接参数，凭据解密留在各自模块里，
	// 发布编排永远拿不到也不需要拿到明文口令。
	k8sDeployer := deploy.NewK8sDeployer(func(ctx context.Context, clusterID string) (deploy.KubeClient, string, error) {
		return a.k8sSvc.ClientFor(ctx, clusterID)
	})
	vmDeployer := deploy.NewVMDeployer(func(ctx context.Context, hostID string) (deploy.VMHost, error) {
		name, ip, creds, err := a.hostService.DeployHost(ctx, hostID)
		if err != nil {
			return deploy.VMHost{}, err
		}
		return deploy.VMHost{ID: hostID, Name: name, IP: ip, Credentials: creds}, nil
	})
	deployers := deploy.Registry{
		deploy.TypeK8s: k8sDeployer,
		deploy.TypeVM:  vmDeployer,
	}

	// 跳过构建的发布要核对镜像 tag 是否真的存在。组装根把 registries 的
	// 结果翻译成 releases 定义的最小结构，发布编排依旧不认识具体仓库类型。
	verifyImage := func(ctx context.Context, registryID, image string) (releases.ImageCheck, error) {
		check, err := a.registrySvc.VerifyImage(ctx, registryID, image)
		if err != nil {
			return releases.ImageCheck{}, err
		}
		return releases.ImageCheck{
			Checked: check.Checked, Strict: check.Strict,
			Found: check.Found, Detail: check.Detail,
		}, nil
	}

	// 任务执行器：发布与配置下发共用同一条队列，靠 kind 区分。
	a.dispatcher = jobs.NewDispatcher(a.jobsRepo, log, 2)
	a.dispatcher.Register(jobs.KindRelease,
		releases.NewRunner(a.releaseRepo, events, a.catalogService, bundle, log, jenkinsResolver, buildResolver, deployers, verifyImage))
	a.dispatcher.Register(jobs.KindConfigDeploy, configs.NewDeployRunner(a.configRepo, bundle, log))

	// AIOps 的信号来源由组装层注入：规则引擎不认识 hosts / k8s 的具体类型。
	aiopsEngine := aiops.NewEngine(aiops.SignalsProvider{
		Hosts: func(ctx context.Context) ([]aiops.HostSignal, error) {
			overview, err := a.hostService.Overview(ctx, hosts.Filter{})
			if err != nil {
				return nil, err
			}
			out := make([]aiops.HostSignal, 0, len(overview.Items))
			for _, h := range overview.Items {
				sig := aiops.HostSignal{
					Name: h.Name, IP: h.IP, Status: h.Status, HasData: h.Metrics != nil,
				}
				if h.Metrics != nil {
					sig.CPUPct = h.Metrics.CPUPct
					sig.MemPct = h.Metrics.MemPct
					sig.DiskPct = h.Metrics.DiskPct
				}
				// 最近一次探测失败即视为真实失联，不依赖静态 status。
				sig.ProbeFailed = h.LastProbe != nil && h.LastProbe.Status == "failed"
				out = append(out, sig)
			}
			return out, nil
		},
		Clusters: a.clusterIssues,
	})
	a.aiopsSvc, err = aiops.NewService(a.aiopsRepo, aiopsEngine, cfg.AIOps, a.auditRepo, log)
	if err != nil {
		return nil, fmt.Errorf("初始化 AIOps 失败: %w", err)
	}
	a.aiopsSvc.SetHostServicesProvider(a.hostServiceInventory)
	a.aiopsAgentSvc = aiops.NewAgentService(db, cipher)
	// 让巡检引擎能动态采用「智能体配置」里添加的自定义模型（数据库优先，.env 兜底）。
	a.aiopsSvc.SetAgentService(a.aiopsAgentSvc)

	// 对话助手：与 AIOps 共用「自定义模型」配置；查询只读，
	// 发布类变更只生成待确认提案，用户确认后才调用 releases 写方法。
	a.assistantSvc = assistant.NewService(cfg.AIOps, a.aiopsAgentSvc,
		a.hostService, a.releaseService, a.approvalService, a.k8sSvc, a.dockerSvc,
		a.catalogService, a.settingsSvc, a.auditRepo, log)

	// 告警通知：复用上面的 notifier，巡检产生「新增告警」时自动推送。
	a.aiopsSvc.SetNotifier(aiopsNotifyAdapter{notifier})
	// 定时自动巡检：发现新增/恢复的告警时，通知器会自动推送邮件/飞书等。
	a.startAIOpsScheduler()

	a.userService = users.NewService(a.userRepo, a.auditRepo, log)

	// HTTP 层
	a.authHandler = auth.NewHandler(a.authService, cfg.Auth, cfg.SecureCookie())
	a.terminalService = terminal.NewService(a.hostService, terminal.NewTicketStore(), a.auditRepo, log)

	// hosts 需要发票据，但不能 import terminal（会形成循环依赖），
	// 因此这里用闭包把能力注入进去。
	a.hostHandler = hosts.NewHandler(a.hostService,
		func(ctx context.Context, hostID string, actor identity.User) (any, error) {
			return a.terminalService.Issue(ctx, hostID, actor)
		},
	)
	a.catalogHandler = catalog.NewHandler(a.catalogService)
	a.releaseHandler = releases.NewHandler(a.releaseService, a.approvalService, events)
	a.configHandler = configs.NewHandler(a.configService)
	a.auditHandler = audit.NewHandler(a.auditRepo)
	a.dashboardHandler = dashboard.NewHandler(a.hostService, a.releaseService, a.approvalService)
	a.integrationHandler = integrations.NewHandler(a.integrationSvc)
	a.monitorHandler = monitoring.NewHandler(a.monitorSvc)
	a.k8sHandler = k8s.NewHandler(a.k8sSvc)
	a.dockerHandler = docker.NewHandler(a.dockerSvc)
	a.aiopsHandler = aiops.NewHandler(a.aiopsSvc, a.aiopsAgentSvc)
	a.assistantHandler = assistant.NewHandler(a.assistantSvc)
	a.userHandler = users.NewHandler(a.userService)
	a.registryHandler = registries.NewHandler(a.registrySvc)
	a.settingsHandler = settings.NewHandler(a.settingsSvc)

	a.handler = a.buildRouter()

	log.Info("指标来源已确定", "source", a.metricsSvc.Source())
	return a, nil
}

// Bootstrap 执行启动期的一次性任务，必须在开始监听之前完成：
//  1. 历史明文凭据加密 —— 赶在任何一次读取之前；
//  2. 收敛上次进程遗留的执行中任务 —— 否则发布单会永久停在 deploying；
//  3. 启动任务队列。
func (a *App) Bootstrap(ctx context.Context) error {
	migrated, err := a.hostService.EncryptLegacyCredentials(ctx)
	if err != nil {
		return err
	}
	if migrated > 0 {
		a.log.Info("历史明文 SSH 凭据已加密", "count", migrated)
	}

	if err := a.dispatcher.Recover(ctx); err != nil {
		return fmt.Errorf("恢复中断任务失败: %w", err)
	}
	a.dispatcher.Start()
	return nil
}

// Close 停止后台任务，等待在途任务收尾。由 main 在退出时调用。
func (a *App) Close() {
	// 先停自动巡检：它可能正在执行一次长达 3 分钟的扫描。
	if a.aiopsCancel != nil {
		a.aiopsCancel()
		<-a.aiopsDone
	}
	if a.dispatcher != nil {
		a.dispatcher.Stop()
	}
}

// Handler 返回可直接交给 http.Server 的处理器。
func (a *App) Handler() http.Handler { return a.handler }

// ── 跨模块信号适配 ──────────────────────────────────────────
// 这三个函数把 hosts / k8s 的领域视图翻译成 monitoring / aiops 需要的最小结构。
// 放在组装根而不是各自模块里，是为了保证依赖方向始终单向：
// 高层模块只认识自己定义的快照结构，不 import 底层模块。

func (a *App) hostSignals(ctx context.Context) ([]monitoring.HostSnapshot, error) {
	overview, err := a.hostService.Overview(ctx, hosts.Filter{})
	if err != nil {
		return nil, err
	}
	out := make([]monitoring.HostSnapshot, 0, len(overview.Items))
	for _, h := range overview.Items {
		item := monitoring.HostSnapshot{
			Name: h.Name, IP: h.IP, Env: h.Env, Status: h.Status, HasData: h.Metrics != nil,
		}
		if h.Metrics != nil {
			item.CPUPct = h.Metrics.CPUPct
			item.MemPct = h.Metrics.MemPct
			item.DiskPct = h.Metrics.DiskPct
		}
		out = append(out, item)
	}
	return out, nil
}

func (a *App) hostSnapshots(ctx context.Context) ([]monitoring.HostSnapshot, error) {
	return a.hostSignals(ctx)
}

// clusterIssues 巡检所有启用集群，把 «不可用的工作负载 / 异常 Pod / 未就绪节点»
// 收敛成 aiops 能直接展示的发现项。单个集群查询失败只作为 warning 返回，不中断整轮巡检。
// hostServiceInventory 汇总「每台主机上部署了哪些服务」：
// Docker 主机取运行中的容器；K8s 节点按 Pod 聚合。
func (a *App) hostServiceInventory(ctx context.Context) ([]aiops.HostService, error) {
	out := []aiops.HostService{}
	seen := map[string]bool{}
	if a.dockerSvc != nil {
		if hosts, err := a.dockerSvc.List(ctx); err == nil {
			for _, h := range hosts {
				cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
				containers, err := a.dockerSvc.Containers(cctx, h.ID)
				cancel()
				if err != nil {
					continue
				}
				names := make([]string, 0, len(containers))
				for _, c := range containers {
					if c.State == "running" {
						names = append(names, c.Name)
					}
				}
				if len(names) == 0 {
					continue
				}
				key := "docker/" + h.Name
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, aiops.HostService{Host: h.Name, IP: h.IPAddress, Source: "docker", Services: names})
			}
		}
	}
	if a.k8sSvc != nil {
		if clusters, err := a.k8sSvc.List(ctx); err == nil {
			for _, cl := range clusters {
				if !cl.Enabled {
					continue
				}
				cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
				summary, err := a.k8sSvc.Summary(cctx, cl.ID, "")
				cancel()
				if err != nil {
					continue
				}
				ips := map[string]string{}
				for _, n := range summary.Nodes {
					ips[n.Name] = n.InternalIP
				}
				byNode := map[string][]string{}
				for _, p := range summary.Pods {
					if p.Node == "" {
						continue
					}
					byNode[p.Node] = append(byNode[p.Node], p.Namespace+"/"+p.Name)
				}
				for node, list := range byNode {
					key := "k8s/" + node
					if seen[key] {
						continue
					}
					seen[key] = true
					out = append(out, aiops.HostService{Host: node, IP: ips[node], Source: "k8s/" + cl.Name, Services: list})
				}
			}
		}
	}
	return out, nil
}

func (a *App) clusterIssues(ctx context.Context) ([]aiops.ClusterIssue, error) {
	clusters, err := a.k8sSvc.List(ctx)
	if err != nil {
		return nil, err
	}
	out := []aiops.ClusterIssue{}
	for _, c := range clusters {
		if !c.Enabled {
			continue
		}
		// 单个集群最多占用 6 秒：集群多了以后，不能让一个网络黑洞拖垮整轮巡检。
		clusterCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		summary, err := a.k8sSvc.Summary(clusterCtx, c.ID, "")
		cancel()
		if err != nil {
			continue
		}
		for _, n := range summary.Nodes {
			if n.Status != "Ready" {
				out = append(out, aiops.ClusterIssue{
					Cluster: c.Name, Kind: "nodeNotReady", Target: c.Name + "/" + n.Name,
					Severity: "critical", Message: fmt.Sprintf("节点 %s 状态为 %s", n.Name, n.Status),
				})
			}
		}
		for _, d := range summary.Deployments {
			if d.Status == "Unavailable" || (d.Replicas > 0 && d.ReadyReplicas < d.Replicas) {
				out = append(out, aiops.ClusterIssue{
					Cluster: c.Name, Kind: "deploymentUnavailable",
					Target:   fmt.Sprintf("%s/%s/%s", c.Name, d.Namespace, d.Name),
					Severity: "warning",
					Message:  fmt.Sprintf("Deployment %s/%s 就绪 %d/%d", d.Namespace, d.Name, d.ReadyReplicas, d.Replicas),
				})
			}
		}
		for _, p := range summary.Pods {
			if p.Phase == "Failed" || p.Phase == "CrashLoopBackOff" || p.Phase == "Pending" || p.Restarts >= 5 {
				out = append(out, aiops.ClusterIssue{
					Cluster: c.Name, Kind: "podAbnormal",
					Target:   fmt.Sprintf("%s/%s/%s", c.Name, p.Namespace, p.Name),
					Severity: "warning",
					Message:  fmt.Sprintf("Pod %s/%s 状态 %s，重启 %d 次", p.Namespace, p.Name, p.Phase, p.Restarts),
				})
			}
		}
	}
	return out, nil
}

// aiopsNotifyAdapter 把 notify.Notifier 适配成 aiops.Notifier 接口，
// 让巡检引擎只依赖一个窄接口，不感知具体通知渠道。
type aiopsNotifyAdapter struct{ n *notify.Notifier }

func (a aiopsNotifyAdapter) SendEvent(ctx context.Context, ev aiops.Event) {
	a.n.Send(ctx, notify.Event{
		Title:      ev.Title,
		Severity:   ev.Severity,
		Target:     ev.Target,
		Evidence:   ev.Evidence,
		Suggestion: ev.Suggestion,
	})
}

func (a aiopsNotifyAdapter) SendReport(ctx context.Context, rep aiops.Report) {
	events := make([]notify.Event, 0, len(rep.Findings))
	for _, ev := range rep.Findings {
		events = append(events, notify.Event{
			Title: ev.Title, Severity: ev.Severity, Target: ev.Target,
			Evidence: ev.Evidence, Suggestion: ev.Suggestion,
		})
	}
	a.n.SendReport(ctx, notify.Report{
		GeneratedAt: rep.GeneratedAt, Engine: rep.Engine, Scanned: rep.Scanned,
		NewCount: rep.NewCount, Resolved: rep.Resolved, DurationMS: rep.DurationMS,
		Findings: events,
	})
}

// startAIOpsScheduler 按「通知设置 → 自动巡检」里的间隔执行巡检。
// 默认 5 分钟、默认开启；间隔为 0 时关闭。每 30 秒重新读一次配置，修改无需重启。
//
// 巡检 goroutine 必须能被 Close 停掉：以前它用 for range ticker.C 无限循环，
// 进程退出时这个 goroutine 还在跑，正在进行的扫描也不会被取消。
func (a *App) startAIOpsScheduler() {
	ctx, cancel := context.WithCancel(context.Background())
	a.aiopsCancel = cancel
	a.aiopsDone = make(chan struct{})

	go func() {
		defer close(a.aiopsDone)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		last := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}

			minutes := a.aiopsScanIntervalMinutes()
			if minutes <= 0 || time.Since(last) < time.Duration(minutes)*time.Minute {
				continue
			}
			last = time.Now()
			// 挂到可取消的父 ctx 上：Close 时正在跑的巡检会立刻中断。
			runCtx, cancelRun := context.WithTimeout(ctx, 3*time.Minute)
			res, err := a.aiopsSvc.Run(runCtx, false, nil)
			cancelRun()
			if err != nil {
				if ctx.Err() == nil {
					a.log.Warn("AIOps 自动巡检失败", "reason", err)
				}
				continue
			}
			if res.NewCount > 0 || res.Resolved > 0 {
				a.log.Info("AIOps 自动巡检完成", "new", res.NewCount, "resolved", res.Resolved)
			}
		}
	}()
}

// aiopsScanIntervalMinutes 从全局设置读取自动巡检间隔（分钟）；缺省 5 分钟。
func (a *App) aiopsScanIntervalMinutes() int {
	view, err := a.settingsSvc.Get(context.Background())
	if err != nil {
		return 5
	}
	enabled := true
	minutes := 5
	for _, g := range view.Groups {
		for _, f := range g.Fields {
			switch f.Key {
			case settings.KeyAIOpsAutoEnabled:
				enabled = strings.EqualFold(strings.TrimSpace(f.Value), "true")
			case settings.KeyAIOpsScanInterval:
				if n, err := strconv.Atoi(strings.TrimSpace(f.Value)); err == nil && n > 0 {
					minutes = n
				}
			}
		}
	}
	if !enabled {
		return 0
	}
	return minutes
}

func (a *App) buildRouter() http.Handler {
	r := chi.NewRouter()

	r.Use(httpapi.RequestContext)
	r.Use(httpapi.Recoverer)
	r.Use(httpapi.SecurityHeaders(a.cfg.IsProduction()))
	r.Use(httpapi.CORS(a.cfg.CORSOrigins))
	r.Use(accessLog(a.log))

	// /health 只反映进程存活；/ready 才验证依赖可用。
	// 这两个语义必须分开，否则数据库挂了会被负载均衡当成「实例健康」继续打流量。
	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		httpapi.WriteJSON(w, http.StatusOK, map[string]any{
			"status":    "ok",
			"uptimeSec": int(time.Since(a.started).Seconds()),
			"metrics":   a.metricsSvc.Source(),
			"runtime":   "go",
		})
	})

	r.Get("/ready", func(w http.ResponseWriter, r *http.Request) {
		if err := a.db.Healthy(r.Context()); err != nil {
			httpapi.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status":  "not_ready",
				"message": err.Error(),
			})
			return
		}
		httpapi.WriteJSON(w, http.StatusOK, map[string]any{"status": "ready"})
	})

	r.Route("/api", func(api chi.Router) {
		// 认证路由必须挂在全局鉴权之前：登录/刷新本身不需要登录态。
		api.Mount("/auth", a.authHandler.Routes())

		// 终端 WebSocket 用一次性票据鉴权，不能走 JWT 中间件
		// （浏览器 WebSocket API 无法设置 Authorization 头）。
		api.Get("/terminal", a.terminalService.HandleWS)
		// Pod 终端同理：票据由 /api/k8s/{id}/pods/{pod}/exec-ticket 签发。
		api.Get("/k8s-terminal", a.k8sHandler.HandleExecWS)
		// 容器终端：票据由 /api/docker/hosts/{id}/containers/{cid}/exec-ticket 签发。
		api.Get("/docker-terminal", a.dockerSvc.HandleExecWS)

		// 制品下载：虚拟机部署时匿名拉取（curl），不能走 JWT。
		// 安全性由 URL 里的 HMAC 签名 + 过期时间保证。
		if a.artifactStore != nil {
			artifactHandler := artifacts.NewHandler(a.artifactStore)
			api.Get("/artifacts/{path}", artifactHandler.Download)
		}

		// 其余全部接口都要登录。
		api.Group(func(protected chi.Router) {
			protected.Use(auth.RequireAuth(a.authService))

			protected.Mount("/hosts", a.hostHandler.Routes())
			protected.Mount("/services", a.catalogHandler.Routes())
			protected.Mount("/releases", a.releaseHandler.Routes())
			protected.Mount("/approvals", a.releaseHandler.ApprovalRoutes())
			protected.Mount("/configs", a.configHandler.Routes())
			protected.Mount("/audit", a.auditHandler.Routes())
			protected.Mount("/dashboard", a.dashboardHandler.Routes())
			protected.Mount("/integrations", a.integrationHandler.Routes())
			protected.Mount("/monitoring", a.monitorHandler.Routes())
			protected.Mount("/k8s", a.k8sHandler.Routes())
			protected.Mount("/docker", a.dockerHandler.Routes())
			protected.Mount("/aiops", a.aiopsHandler.Routes())
			protected.Mount("/assistant", a.assistantHandler.Routes())
			protected.Mount("/users", a.userHandler.Routes())
			protected.Mount("/registries", a.registryHandler.Routes())
			protected.Mount("/settings", a.settingsHandler.Routes())

			protected.Get("/ping", func(w http.ResponseWriter, r *http.Request) {
				user, _ := httpapi.UserFrom(r.Context())
				httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "user": user})
			})

			// API 文档：返回实际注册的路由表，路由变了文档自动同步。
			protected.Get("/api-docs", httpapi.NewAPIDocsHandler(r).List)

			// 下载中心：登录后浏览并下载平台构建产物（jar/war）。
			// 与 /api/artifacts/{path} 的匿名签名 URL 分开，避免签名过期后按钮失效。
			if a.artifactStore != nil {
				downloads := artifacts.NewHandler(a.artifactStore)
				protected.Get("/downloads", downloads.List)
				protected.Get("/downloads/file", downloads.File)
			}
		})
	})

	a.mountStatic(r)
	return r
}

// mountStatic 托管前端构建产物，让生产环境只需要一个二进制。
// 找不到 dist 时不报错：开发模式由 Vite dev server 提供前端。
func (a *App) mountStatic(r chi.Router) {
	dir := locateWebDist()
	if dir == "" {
		a.log.Warn("未找到 frontend/dist，仅提供 API；开发模式请用 Vite dev server")
		return
	}
	a.log.Info("前端静态资源已挂载", "dir", dir)

	fileServer := http.FileServer(http.Dir(dir))
	// Vite 产物文件名带内容哈希，可以放心长缓存；没有 Nginx 时这层头由 Go 直接给。
	r.Handle("/assets/*", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		fileServer.ServeHTTP(w, req)
	}))
	r.Get("/favicon.ico", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.ServeFile(w, req, filepath.Join(dir, "favicon.ico"))
	})

	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		// API 路径必须返回 JSON 错误，不能返回首页 HTML——
		// 否则前端把 HTML 当 JSON 解析，报错信息会变得莫名其妙。
		if strings.HasPrefix(req.URL.Path, "/api/") {
			httpapi.WriteError(w, req, apperr.NotFound("接口"))
			return
		}
		// index.html 不能缓存：否则前端发版后用户仍加载旧的 assets 引用。
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, req, filepath.Join(dir, "index.html"))
	})
}

// locateWebDist 依次尝试几个常见位置，兼容「从仓库根启动」「从 backend 启动」
// 以及容器镜像里把 dist 放在 /app/dist 的布局。
func locateWebDist() string {
	candidates := []string{"dist", "../devops-frontend/dist", "frontend/dist", "../frontend/dist"}
	for _, candidate := range candidates {
		info, err := os.Stat(filepath.Join(candidate, "index.html"))
		if err == nil && !info.IsDir() {
			abs, err := filepath.Abs(candidate)
			if err == nil {
				return abs
			}
			return candidate
		}
	}
	return ""
}

// accessLog 记录每次请求的结果与耗时，跳过健康检查以免刷屏。
func accessLog(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" || r.URL.Path == "/ready" {
				next.ServeHTTP(w, r)
				return
			}
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, r)

			log.Info("http",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rec.status,
				"ms", time.Since(start).Milliseconds(),
				"requestId", httpapi.RequestIDFrom(r.Context()),
			)
		})
	}
}

// statusRecorder 捕获状态码，同时必须把底层 ResponseWriter 的高级能力透传出去。
//
// 这一点很容易踩坑：一旦包装成普通 ResponseWriter，
// WebSocket 升级就拿不到 http.Hijacker，会直接返回 501 Not Implemented；
// SSE 则拿不到 http.Flusher，日志会「攒着不发」。
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.wroteHeader {
		return
	}
	s.status = code
	s.wroteHeader = true
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap 让 http.ResponseController 能拿到底层 writer。
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Hijack 透传给底层连接，WebSocket 升级依赖它。
func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("底层 ResponseWriter 不支持 Hijack，无法升级为 WebSocket")
	}
	return hijacker.Hijack()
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
//
// 平台内构建每次都是全新 Pod，/workspace/.m2 为空 ⇒ mvn 要把插件和依赖
// 全部重新下载（实测 3 分半，占整条流水线 87% 的时间）。配上缓存镜像后，
// 构建前把镜像里的依赖拷进工作区，首次即可秒级开编；缓存里没有的新依赖
// 仍会在线补齐，不会因为缓存过期而失败。
func cacheImageFor(runtime string, images map[string]string) string {
	if len(images) == 0 {
		return ""
	}
	return strings.TrimSpace(images[releases.NormalizeLanguage(runtime)])
}

// withBaseImage 给构建参数补上 BASE_IMAGE（Dockerfile 的 FROM 兜底）。
//
// 集群没有外网，Dockerfile 里写 eclipse-temurin / node / golang 会在
// 「Retrieving image manifest」处卡住直到超时。平台按语言配置内网基础镜像后，
// 构建时自动注入 BASE_IMAGE，仓库不必逐个改 Dockerfile；
// 服务自己配了 BASE_IMAGE 时以服务的为准（显式覆盖优先）。
func withBaseImage(args map[string]string, runtime string, images map[string]string) map[string]string {
	if len(images) == 0 {
		return args
	}
	if args != nil {
		if _, ok := args["BASE_IMAGE"]; ok {
			return args
		}
	}
	key := releases.NormalizeLanguage(runtime)
	img := strings.TrimSpace(images[key])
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
// 用户没显式填制品路径时，按「构建产物的常见落点」约定推导：
// jar → /app/<serviceKey>.jar，war → /app/<serviceKey>.war。
// 真正的制品导出路径以发布单 Target.Artifact 显式填写为准。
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
//
// 编译是流水线的事，不是镜像的事：Dockerfile 只负责把产物打成运行镜像，
// 代码用什么工具链编、带什么参数，由流水线决定。Jenkins 路径写在 Jenkinsfile 里，
// 平台内构建路径就落在这里，两边保持同一套动作。
//
// 返回空命令表示该运行时不需要（或没配置）编译镜像：此时要求 Dockerfile
// 自己完成编译（多阶段构建），否则会因缺少产物而失败——这是显式的取舍，
// 不做静默兜底，免得用户以为平台偷偷帮他编了。
func compileSteps(runtime string, bc config.BuildConfig) ([]string, string) {
	// 语言 → 编译镜像。命令统一由 releases.CompileCommands 提供：
	// 「预览里看到的脚本」和「平台实际跑的编译」共用一份定义，改一处两处都变。
	lang, image := "", ""
	switch strings.ToLower(strings.TrimSpace(runtime)) {
	case "java", "maven", "spring", "springboot":
		lang, image = "java", bc.JavaBuildImage
	case "node", "vue", "react", "frontend":
		lang, image = "node", bc.NodeBuildImage
	case "go", "golang":
		lang, image = "go", bc.GoBuildImage
	case "python", "py":
		lang, image = "python", bc.PythonBuildImage
	default:
		return nil, ""
	}
	if strings.TrimSpace(image) == "" {
		return nil, ""
	}
	return releases.CompileCommands(lang), image
}

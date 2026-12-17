// Package app 是组装根：在这里把仓储、领域服务、适配器、路由显式串起来。
//
// 这里只做 wiring，不写任何业务判断。路由挂载见 router.go，
// 构建规格翻译见 build_spec.go，跨模块信号与巡检调度见 signals.go。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/adapters"
	buildadapter "github.com/pcxx/ops-platform/internal/adapters/build"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/cryptox"
	"github.com/pcxx/ops-platform/internal/deploy"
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
	"github.com/pcxx/ops-platform/internal/modules/toolchains"
	"github.com/pcxx/ops-platform/internal/modules/users"
	"github.com/pcxx/ops-platform/internal/notify"
	"github.com/pcxx/ops-platform/internal/outbox"
	"github.com/pcxx/ops-platform/internal/pipeline/engine"
	pipelineevents "github.com/pcxx/ops-platform/internal/pipeline/events"
	pipelineplugins "github.com/pcxx/ops-platform/internal/pipeline/plugins"
	pipelinebuiltin "github.com/pcxx/ops-platform/internal/pipeline/plugins/builtin"
	pipelinerunner "github.com/pcxx/ops-platform/internal/pipeline/runner"
	pipelinekube "github.com/pcxx/ops-platform/internal/pipeline/runner/kubernetes"
	pipelinesvc "github.com/pcxx/ops-platform/internal/pipeline/service"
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
	toolchainRepo   *toolchains.Repository
	settingsRepo    *settings.Repository
	pipelineRepo    *pipelinesvc.Repository
	pipelineEvents  *pipelineevents.Publisher
	knownHostsRepo  *connectivity.KnownHostsRepository

	// ── 任务队列与后台清理 ──────────────────────────────────
	dispatcher *jobs.Dispatcher
	// 事务性发件箱投递器：把 outbox_events 投递成 release_events。
	outboxDispatcher *outbox.Dispatcher
	// 历史数据定时清理器（审计日志、事件流、终态任务、发件箱、巡检留档）。
	retentionCleaner *store.RetentionCleaner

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
	toolchainSvc    *toolchains.Service
	settingsSvc     *settings.Service
	pipelineSvc     *pipelinesvc.Service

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
	toolchainHandler   *toolchains.Handler
	settingsHandler    *settings.Handler
	pipelineHandler    *pipelinesvc.Handler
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
	a.toolchainRepo = toolchains.NewRepository(db)
	a.settingsRepo = settings.NewRepository(db)
	a.pipelineEvents = pipelineevents.NewPublisher(db)
	a.pipelineRepo = pipelinesvc.NewRepository(db, a.pipelineEvents, cipher)
	a.knownHostsRepo = connectivity.NewKnownHostsRepository(db)

	sshPolicy, err := connectivity.ParseHostKeyPolicy(cfg.SSHHostKeyPolicy)
	if err != nil {
		return nil, err
	}
	connectivity.SetHostKeyVerifier(a.knownHostsRepo, sshPolicy, log)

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
	// 构建工具链：编译镜像 / 编译命令的唯一来源（存数据库，界面上改完即时生效）。
	a.toolchainSvc = toolchains.NewService(a.toolchainRepo, a.auditRepo, log)
	// 服务目录能选哪些语言，由「构建工具链」页面决定，不在 catalog 里写死清单。
	a.catalogService.SetLanguageValidator(releases.ValidLanguage)

	// 通知器：把 settings 里的 webhook / SMTP / 企业微信配置接到推送通道，
	// 供「告警自动推送」「设置页测试通知」和「流水线 notify 插件」共用。
	notifier := notify.New(func(ctx context.Context) (map[string]string, error) {
		return a.settingsRepo.All(ctx)
	}, log)
	a.settingsSvc.TestNotify = notifier.TestChannel

	// 流水线引擎：DAG 调度 + 插件框架。
	pluginRegistry := pipelineplugins.NewRegistry()
	if err := pipelinebuiltin.Register(pluginRegistry); err != nil {
		return nil, fmt.Errorf("注册内置流水线插件失败: %w", err)
	}
	if err := pipelinebuiltin.RegisterNotify(pluginRegistry, notifier.Send); err != nil {
		return nil, fmt.Errorf("注册通知插件失败: %w", err)
	}
	if err := pipelinebuiltin.RegisterImageCheck(pluginRegistry, a.registrySvc); err != nil {
		return nil, fmt.Errorf("注册镜像检查插件失败: %w", err)
	}
	runnerCluster := strings.TrimSpace(os.Getenv("PIPELINE_RUNNER_CLUSTER_ID"))
	if kubeconfig := os.Getenv("PIPELINE_RUNNER_KUBECONFIG"); kubeconfig != "" || runnerCluster != "" {
		namespace := strings.TrimSpace(os.Getenv("PIPELINE_RUNNER_NAMESPACE"))
		if namespace == "" {
			return nil, fmt.Errorf("需要 PIPELINE_RUNNER_NAMESPACE")
		}
		var client *k8s.Client
		var factory func(context.Context) (*k8s.Client, error)
		if kubeconfig != "" {
			if runnerCluster != "" {
				return nil, fmt.Errorf("Runner 独立配置和已登记集群只能选择一个")
			}
			client, err = k8s.NewClientFromRaw(k8s.RawClusterConn{Kubeconfig: kubeconfig, Namespace: namespace})
			if err != nil {
				return nil, err
			}
		} else {
			factory = func(ctx context.Context) (*k8s.Client, error) {
				base, _, e := a.k8sSvc.ClientFor(ctx, runnerCluster)
				if e != nil {
					return nil, e
				}
				return base.RunnerClient(ctx, namespace)
			}
		}
		profile, err := pipelinekube.ParsePodProfile(os.Getenv("PIPELINE_RUNNER_POD_PROFILE"))
		if err != nil {
			return nil, err
		}
		imageFor := func(name string) string {
			return os.Getenv("PIPELINE_RUNNER_IMAGE_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")))
		}
		resolveRepo := func(ctx context.Context, serviceRef string) (string, string, string, error) {
			svcRow, err := a.catalogService.Find(ctx, serviceRef)
			if err != nil {
				return "", "", "", err
			}
			gitCred, err := a.catalogService.GitCredential(ctx, svcRow.ID)
			if err != nil {
				return "", "", "", err
			}
			branch := "master"
			if b, berr := a.catalogRepo.ReadBindings(ctx, svcRow.ID); berr == nil && strings.TrimSpace(b.DefaultBranch) != "" {
				branch = b.DefaultBranch
			}
			return svcRow.RepoURL, branch, gitCred, nil
		}
		if err := pipelinebuiltin.RegisterClusterJobs(
			pluginRegistry,
			pipelinekube.Runner{ClientForJob: factory,
				Client:          client,
				Namespace:       namespace,
				Profile:         profile,
				ImagePullSecret: strings.TrimSpace(os.Getenv("PIPELINE_RUNNER_IMAGE_PULL_SECRET")),
				GitImage:        cfg.Adapters.Build.GitImage,
			},
			imageFor,
			resolveRepo,
		); err != nil {
			return nil, err
		}
	}
	targetLocker := deploy.DatabaseLocker(db.DB)
	if err := pipelinebuiltin.RegisterDeployment(pluginRegistry, a.k8sSvc.ClientFor, targetLocker); err != nil {
		return nil, fmt.Errorf("注册部署策略失败: %w", err)
	}
	if err := pipelinebuiltin.RegisterVMDeployment(
		pluginRegistry,
		func(ctx context.Context, hostRef string) (deploy.VMHost, error) {
			name, ip, creds, err := a.hostService.DeployHost(ctx, hostRef)
			if err != nil {
				return deploy.VMHost{}, err
			}
			return deploy.VMHost{ID: hostRef, Name: name, IP: ip, Credentials: creds}, nil
		},
		a.hostService.HostsByGroup, targetLocker,
	); err != nil {
		return nil, fmt.Errorf("注册主机发布插件失败: %w", err)
	}
	if err := pipelinebuiltin.RegisterDockerDeployment(
		pluginRegistry,
		a.dockerSvc.DeployHost,
		func(ctx context.Context, registryID, image string) (pipelinebuiltin.DockerRegistryCred, error) {
			cred, err := a.registrySvc.PushCredentialFor(ctx, registryID, image)
			if err != nil {
				return pipelinebuiltin.DockerRegistryCred{}, err
			}
			return pipelinebuiltin.DockerRegistryCred{
				Host:     cred.Host,
				Username: cred.Username,
				Password: cred.Password,
			}, nil
		}, targetLocker,
	); err != nil {
		return nil, fmt.Errorf("注册 Docker 主机发布插件失败: %w", err)
	}
	if err := pipelinebuiltin.RegisterGitBranch(pluginRegistry, a.catalogService); err != nil {
		return nil, fmt.Errorf("注册 Git 分支插件失败: %w", err)
	}
	pluginManager := pipelineplugins.NewManager(pluginRegistry, 10*time.Minute, log)
	a.pipelineSvc = pipelinesvc.NewService(a.pipelineRepo, a.jobsRepo, pluginManager, a.auditRepo, log)
	a.pipelineSvc.SetSourceReader(a.catalogService)
	pipelineEngine := engine.New(a.pipelineRepo, pluginManager, a.pipelineEvents, log)

	// 平台内构建引擎（不依赖外部 Jenkins）。开启 PLATFORM_BUILD=kaniko 时装配。
	if cfg.Adapters.Build.Mode == "kaniko" {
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

	// 服务级 Jenkins/GitLab 绑定翻译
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

	if bundle.Build != nil {
		err := pipelinebuiltin.RegisterNativeBuild(pluginRegistry, bundle.Build, func(ctx context.Context, input map[string]any) (*ports.BuildSpec, error) {
			value := func(key string) string { v, _ := input[key].(string); return strings.TrimSpace(v) }
			service, err := a.catalogService.Find(ctx, value("serviceId"))
			if err != nil {
				return nil, err
			}
			image := value("image")
			if err := deploy.ValidateImageReference(image); err != nil {
				return nil, err
			}
			row := releases.Row{Branch: value("branch"), Image: image, RegistryID: value("registryId"), Language: value("language")}
			if buildImg := value("buildImage"); buildImg != "" {
				service.BuildImage = buildImg
			}
			if cluster := value("clusterId"); cluster != "" {
				row.TargetType = deploy.TypeK8s
				row.Target = deploy.Target{Type: deploy.TypeK8s, ClusterID: cluster}
			}
			spec, err := a.resolveBuildSpec(ctx, row, service)
			if spec != nil {
				spec.ExpectedCommit = value("commit")
			}
			return spec, err
		})
		if err != nil {
			return nil, fmt.Errorf("注册镜像构建插件失败: %w", err)
		}
	}

	events := releases.NewEventStore(db)
	a.releaseService = releases.NewService(
		a.releaseRepo, a.approvalRepo, a.catalogService, a.jobsRepo, events, a.auditRepo, db, log, commitResolver,
		cfg.Adapters.Build.Mode == "kaniko")

	// 事务性发件箱：发布状态事件与业务写入同事务落库，再由投递器异步写进 release_events。
	outboxRepo := outbox.NewRepository(db)
	a.releaseService.AttachOutbox(outboxRepo)
	a.outboxDispatcher = outbox.NewDispatcher(outboxRepo, log, func(ctx context.Context, m outbox.Message) error {
		if m.AggregateType != outbox.AggregateRelease {
			return fmt.Errorf("未知的聚合类型 %s", m.AggregateType)
		}
		var ev releases.Event
		if err := json.Unmarshal(m.Payload, &ev); err != nil {
			return fmt.Errorf("解析发布事件失败: %w", err)
		}
		events.Publish(ctx, m.AggregateID, ev)
		return nil
	}, 8)

	// 配置下发后端：ssh 时直接 SSH 到纳管主机推送配置；ansible 时使用已装配的执行器。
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

	// 任务执行器：发布、配置下发、流水线共用同一条队列，靠 kind 区分。
	a.dispatcher = jobs.NewDispatcher(a.jobsRepo, log, 2)
	a.dispatcher.Register(jobs.KindRelease,
		releases.NewRunner(a.releaseRepo, events, a.catalogService, bundle, log, jenkinsResolver, a.resolveBuildSpec, deployers, verifyImage))
	a.dispatcher.Register(jobs.KindConfigDeploy, configs.NewDeployRunner(a.configRepo, bundle, log))
	a.dispatcher.Register(jobs.KindPipeline, pipelinerunner.New(pipelineEngine, a.pipelineRepo, log))

	// AIOps 信号源与定时巡检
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
	a.aiopsSvc.SetAgentService(a.aiopsAgentSvc)
	// 让流水线失败诊断与 AIOps 共用大模型配置（数据库自定义模型优先，.env 兜底）。
	a.pipelineSvc.SetModelProvider(func(ctx context.Context) (pipelinesvc.ModelConfig, bool) {
		if info, err := a.aiopsAgentSvc.ActiveModelInfo(ctx); err == nil && info != nil {
			return pipelinesvc.ModelConfig{
				BaseURL: info.BaseURL,
				APIKey:  info.APIKey,
				Model:   info.Model,
				Timeout: cfg.AIOps.Timeout,
			}, true
		}
		if cfg.AIOps.LLMBaseURL != "" && cfg.AIOps.LLMAPIKey != "" {
			return pipelinesvc.ModelConfig{
				BaseURL: cfg.AIOps.LLMBaseURL,
				APIKey:  cfg.AIOps.LLMAPIKey,
				Model:   cfg.AIOps.LLMModel,
				Timeout: cfg.AIOps.Timeout,
			}, true
		}
		return pipelinesvc.ModelConfig{}, false
	})

	a.assistantSvc = assistant.NewService(cfg.AIOps, a.aiopsAgentSvc,
		a.hostService, a.releaseService, a.approvalService, a.k8sSvc, a.dockerSvc,
		a.catalogService, a.settingsSvc, a.auditRepo, log)

	a.aiopsSvc.SetNotifier(aiopsNotifyAdapter{notifier})
	a.startAIOpsScheduler()

	a.userService = users.NewService(a.userRepo, a.auditRepo, log)

	// HTTP 层
	a.authHandler = auth.NewHandler(a.authService, cfg.Auth, cfg.SecureCookie())
	a.terminalService = terminal.NewService(a.hostService, terminal.NewTicketStore(), a.auditRepo, log)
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
	a.toolchainHandler = toolchains.NewHandler(a.toolchainSvc)
	a.settingsHandler = settings.NewHandler(a.settingsSvc)
	a.pipelineHandler = pipelinesvc.NewHandler(a.pipelineSvc)

	a.retentionCleaner = store.NewRetentionCleaner(db, store.RetentionPolicy{
		AuditDays:     cfg.Retention.AuditDays,
		EventsDays:    cfg.Retention.EventsDays,
		JobsDays:      cfg.Retention.JobsDays,
		OutboxDays:    cfg.Retention.OutboxDays,
		AIOpsRunsDays: cfg.Retention.AIOpsRunsDays,
		Interval:      cfg.Retention.CleanupInterval,
	}, log)

	a.handler = a.buildRouter()

	log.Info("指标来源已确定", "source", a.metricsSvc.Source())
	return a, nil
}

// Bootstrap 执行启动期的一次性任务，必须在开始监听之前完成：
//  1. 幂等确保 ssh_known_hosts 表就位；
//  2. 历史明文凭据加密 —— 赶在任何一次读取之前；
//  3. 刷新构建工具链注册表；
//  4. 收敛上次进程遗留的执行中任务并启动后台队列与清理器。
func (a *App) Bootstrap(ctx context.Context) error {
	if a.knownHostsRepo != nil {
		if err := a.knownHostsRepo.EnsureSchema(ctx); err != nil {
			return err
		}
	}

	if err := a.pipelineRepo.EnsureWebhookSchema(ctx); err != nil {
		return fmt.Errorf("初始化流水线触发配置: %w", err)
	}
	var previous *cryptox.Cipher
	if raw := os.Getenv("PREVIOUS_CREDENTIAL_KEY"); raw != "" {
		key, e := config.ParseCredentialKey(raw)
		if e != nil {
			return fmt.Errorf("PREVIOUS_CREDENTIAL_KEY 无效：%w", e)
		}
		previous, e = cryptox.New(key)
		if e != nil {
			return e
		}
	}
	migrated, err := a.hostService.EncryptLegacyCredentials(ctx, previous)
	if err != nil {
		return err
	}
	if migrated > 0 {
		a.log.Info("SSH 凭据已迁移", "count", migrated)
	}

	if err := a.toolchainSvc.Refresh(ctx); err != nil {
		return fmt.Errorf("加载构建工具链失败: %w", err)
	}
	if len(releases.Toolchains()) == 0 {
		return fmt.Errorf("构建工具链为空：请先在「构建工具链」页面配置至少一种语言（编译镜像 + 编译命令）")
	}

	if err := a.dispatcher.Recover(ctx); err != nil {
		return fmt.Errorf("恢复中断任务失败: %w", err)
	}
	a.dispatcher.Start()
	if a.outboxDispatcher != nil {
		a.outboxDispatcher.Start()
	}
	if a.retentionCleaner != nil {
		a.retentionCleaner.Start()
	}
	return nil
}

// Close 停止后台任务，等待在途任务收尾。由 main 在退出时调用。
func (a *App) Close() {
	if a.aiopsCancel != nil {
		a.aiopsCancel()
		<-a.aiopsDone
	}
	if a.retentionCleaner != nil {
		a.retentionCleaner.Stop()
	}
	if a.dispatcher != nil {
		a.dispatcher.Stop()
	}
	if a.outboxDispatcher != nil {
		a.outboxDispatcher.Stop()
	}
}

// Handler 返回可直接交给 http.Server 的处理器。
func (a *App) Handler() http.Handler { return a.handler }

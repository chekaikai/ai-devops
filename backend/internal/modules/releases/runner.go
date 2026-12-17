package releases

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/modules/catalog"
	"github.com/pcxx/ops-platform/internal/ports"
)

// versionPattern 与前端、后端校验共用同一条规则：v1.4.2 或 1.4.2，允许 -rc.1 后缀；
// 另外放行自动生成的 14 位时间戳（yyyyMMddHHmmss），那是「不填版本、直接构建」的默认值。
var versionPattern = regexp.MustCompile(`^v?\d+\.\d+\.\d+([-+][\w.]+)?$|^\d{14}$`)

// autoVersion 生成源码构建的默认版本号，同时也是镜像 tag。
// 用时间戳本身：既能按时间排序，又不会像 0.0.0- 前缀那样污染镜像名，
// 用户不需要为了发一次版去想一个语义化版本号。
func autoVersion(now time.Time) string {
	return now.UTC().Format("20060102150405")
}

// Runner 是发布流水线的执行器。
//
// 它只实现 jobs.Handler：不决定「能不能发布」，只负责「批准了就一步步做完」。
// 状态机在 service 里，所以这里没有任何「状态是否合法」的判断。
// JenkinsResolver 按服务 ID 返回该服务绑定的真实 CI 客户端。
// 返回 (nil, nil) 表示未绑定，执行器改用平台内构建；两者都不可用时发布失败。
type JenkinsResolver func(ctx context.Context, serviceID string) (ports.Jenkins, error)

// ImageCheck / ImageVerifier 是「跳过构建」时核对制品是否存在的领域能力。
// 由组装根注入 registries 模块的实现，releases 不认识任何具体镜像仓库。
// Strict 表示「必须确认存在」：未绑定仓库只提示、不阻断发布。
type ImageCheck struct {
	Checked bool
	Strict  bool
	Found   bool
	Detail  string
}

type ImageVerifier func(ctx context.Context, registryID, image string) (ImageCheck, error)

type Runner struct {
	repo           *Repository
	events         *EventStore
	catalog        *catalog.Service
	bundle         ports.Bundle
	log            *slog.Logger
	resolveJenkins JenkinsResolver
	resolveBuild   BuildResolver
	deployers      deploy.Registry
	verifyImage    ImageVerifier
}

// BuildResolver 组装一次平台内构建的 BuildSpec。
// 返回 (nil, nil) 表示「该服务不适用平台构建」。
type BuildResolver func(ctx context.Context, row Row, service catalog.ServiceRow) (*ports.BuildSpec, error)

func NewRunner(repo *Repository, events *EventStore, catalogSvc *catalog.Service, bundle ports.Bundle, log *slog.Logger, resolveJenkins JenkinsResolver, resolveBuild BuildResolver, deployers deploy.Registry, verifyImage ImageVerifier) *Runner {
	return &Runner{
		repo: repo, events: events, catalog: catalogSvc, bundle: bundle, log: log,
		resolveJenkins: resolveJenkins, resolveBuild: resolveBuild, deployers: deployers, verifyImage: verifyImage,
	}
}

// Handle 执行一次发布。
//
// ctx 只用于「可取消的等待与外部调用」，数据库写入统一用 WithoutCancel：
// 否则取消瞬间的收尾写入会因 ctx 已取消而全部失败，状态就永远停在 deploying。
func (r *Runner) Handle(ctx context.Context, job jobs.Job) error {
	releaseID := job.RefID
	dbctx := context.WithoutCancel(ctx)

	row, err := r.repo.FindByID(dbctx, releaseID)
	if err != nil {
		return err
	}
	if row == nil {
		return fmt.Errorf("发布单 %s 不存在", releaseID)
	}
	if row.Status == StatusPendingApproval || isTerminal(row.Status) {
		return fmt.Errorf("发布单当前状态为 %s，不可执行", row.Status)
	}

	steps, err := r.repo.ListSteps(dbctx, releaseID)
	if err != nil {
		return err
	}
	if len(steps) == 0 {
		return fmt.Errorf("发布单 %s 没有流水线步骤，数据异常", releaseID)
	}

	// 重试时把步骤重置干净，避免上一次的 failed 残留。
	if err := r.repo.db.Tx(dbctx, func(tx *sql.Tx) error {
		return r.repo.ResetSteps(dbctx, tx, releaseID)
	}); err != nil {
		return err
	}

	startedAt := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	empty := ""
	deploying := StatusDeploying
	// 回滚单用独立的执行态，前端据此区分「正常发布」与「回滚」。
	if strings.TrimSpace(row.RollbackFrom) != "" {
		deploying = StatusRollingBack
	}
	if err := r.repo.Update(dbctx, releaseID, Patch{
		Status:        &deploying,
		StartedAt:     &startedAt,
		FailureReason: &empty,
	}); err != nil {
		return err
	}
	r.events.Publish(dbctx, releaseID, Event{Type: "release.updated", ReleaseID: releaseID, Status: deploying})

	service, _ := r.catalog.MustFind(dbctx, row.ServiceID)

	// 目标类型没有对应部署器时必须直接失败，绝不能回落到「什么都不做但显示成功」。
	deployer, deployErr := r.deployers.For(row.TargetType)
	if deployErr != nil {
		r.fail(dbctx, releaseID, steps, deployErr)
		return deployErr
	}

	// 服务级绑定优先于全局适配器。绑定解析失败必须让发布失败，
	// 绝不能悄悄回落到其它 CI —— 那会让「以为发到了真 Jenkins」变成事实上的假发布。
	jenkins := r.bundle.Jenkins
	bound := false
	// 跳过构建时根本不接触 CI：服务绑定的 Jenkins 即使配置有误，
	// 也不该让「复用已有镜像」的发布莫名失败。
	if !row.SkipBuild && r.resolveJenkins != nil {
		resolved, err := r.resolveJenkins(dbctx, row.ServiceID)
		if err != nil {
			r.fail(dbctx, releaseID, steps, fmt.Errorf("解析构建配置失败：%w", err))
			return err
		}
		if resolved != nil {
			jenkins, bound = resolved, true
		}
	}

	// 平台内构建：未绑定 Jenkins、开启了平台构建、且该服务可解析出构建规格时，
	// 用 Kaniko 引擎替代 CI。这是「不依赖外部 Jenkins」的关键分流点。
	var buildSpec *ports.BuildSpec
	if !bound && !row.SkipBuild && r.bundle.Build != nil && r.resolveBuild != nil {
		spec, err := r.resolveBuild(dbctx, *row, service)
		if err != nil {
			r.fail(dbctx, releaseID, steps, fmt.Errorf("解析平台构建配置失败：%w", err))
			return err
		}
		buildSpec = spec
	}

	// 既没有服务绑定的 CI、也没有全局 Jenkins 兜底、也没有可执行的平台构建：直接失败。
	// 绝不能返回「成功」——那会让用户以为镜像已经构建并推送。
	if !row.SkipBuild && !bound && buildSpec == nil && jenkins == nil {
		err := fmt.Errorf("未绑定 Jenkins 集成，且未配置全局 Jenkins / 平台内构建，无法执行构建步骤；请在服务配置中绑定 CI，或配置 JENKINS_URL 与 PLATFORM_BUILD=kaniko")
		r.fail(dbctx, releaseID, steps, err)
		return err
	}

	targetGroup, targetPort := service.Key, 0
	if target, targetErr := r.catalog.FindTarget(dbctx, row.ServiceID, row.Env); targetErr == nil && target.AnsibleGroup != "" {
		targetGroup, targetPort = target.AnsibleGroup, target.Port
	}
	target := row.Target
	if target.Type == "" {
		target.Type = row.TargetType
	}
	if target.Type == deploy.TypeVM && target.AnsibleGroup == "" {
		target.AnsibleGroup = targetGroup
	}
	// 平台内构建产出制品（jar/war）时，把下载 URL 注入部署目标，
	// 这样虚拟机部署命令里的 {{artifact}} 占位符就是平台生成的签名下载地址。
	if buildSpec != nil && buildSpec.ArtifactURL != "" {
		target.Artifact = buildSpec.ArtifactURL
	}
	deployReq := deploy.Request{
		Target: target, ServiceKey: service.Key, ServiceName: service.Name,
		Version: row.Version, Env: row.Env,
		Image: releaseImage(*row), Port: targetPort,
		HealthURL: service.HealthCheckURL, DryRun: row.DryRun,
		Timeout:     3 * time.Minute,
		GrayWeights: decodeWeights(row.GrayWeights),
	}
	if buildSpec != nil {
		if !strings.HasPrefix(row.CommitSHA, "sha-") {
			buildSpec.ExpectedCommit = row.CommitSHA
		}
		buildSpec.RecordBuild = func(commit, digest string) error {
			image := buildSpec.Destination + "@" + digest
			if _, err := r.repo.db.ExecContext(dbctx, "UPDATE releases SET commit_sha=?,image=? WHERE id=?", commit, image, releaseID); err != nil {
				return err
			}
			deployReq.Image = image
			return nil
		}
	}
	defs := PipelineFor(target.Type, row.SkipBuild)
	mode := "预演"
	if !row.DryRun {
		mode = "真实执行"
	}
	r.log.Info("发布启动", "releaseId", releaseID, "target", target.Summary(), "mode", mode, "image", deployReq.Image)

	err = r.runStandard(ctx, *row, steps, func() stepEnv {
		return stepEnv{
			jenkins:        jenkins,
			boundJenkins:   bound,
			serviceKey:     service.Key,
			jenkinsJob:     row.JenkinsJob,
			version:        row.Version,
			env:            row.Env,
			branch:         row.Branch,
			ansibleGroup:   targetGroup,
			healthCheckURL: service.HealthCheckURL,
			defs:           defs,
			deployer:       deployer,
			deployReq:      deployReq,
			skipBuild:      row.SkipBuild,
			registryID:     row.RegistryID,
			buildSpec:      buildSpec,
		}
	})
	if err != nil {
		if ctx.Err() != nil || r.alreadyCancelled(dbctx, releaseID) {
			r.cancelRemaining(dbctx, releaseID, nil)
			return err
		}
		r.fail(dbctx, releaseID, nil, err)
		return err
	}
	if r.alreadyCancelled(dbctx, releaseID) {
		// 构建/部署刚好在取消后完成：保持 cancelled，不改回 success。
		return nil
	}
	r.finish(dbctx, releaseID, StatusSuccess, "")
	// 方案 A：发布成功后把服务目录的部署方式同步为本次目标。
	// 这个字段原先只在新建服务时写默认值，K8s 服务因此一直显示 ansible。
	// 预演没有真正发布，不回写。
	if !row.DryRun {
		mode := "ansible"
		if row.TargetType == deploy.TypeK8s {
			mode = "k8s"
		}
		if err := r.catalog.SetDeployMode(dbctx, service.ID, mode); err != nil {
			r.log.Warn("同步服务部署方式失败", "releaseId", releaseID, "service", service.Key, "err", err)
		}
	}
	r.log.Info("发布成功", "releaseId", releaseID, "service", service.Key, "version", row.Version, "env", row.Env)
	return nil
}

// RecoverInterrupted 在进程重启后把「执行中被中断」的发布单收敛成可重试的失败态。
// 这是上一版最痛的问题：不做这一步，单子会永远停在 deploying。
func (r *Runner) RecoverInterrupted(ctx context.Context, job jobs.Job) (string, error) {
	const reason = "执行租约过期，请核对外部构建与部署结果后重试"
	status := jobs.StatusFailed
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	changed := false
	err := r.repo.db.Tx(ctx, func(tx *sql.Tx) error {
		var current string
		err := tx.QueryRowContext(ctx, "SELECT status FROM releases WHERE id=? FOR UPDATE", job.RefID).Scan(&current)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		switch current {
		case StatusSuccess:
			status = jobs.StatusSucceeded
			return nil
		case StatusCancelled:
			status = jobs.StatusCancelled
			return nil
		case StatusRejected, StatusFailed:
			return nil
		}
		if _, err := tx.ExecContext(ctx, "UPDATE releases SET status='failed',failure_reason=?,finished_at=?,updated_at=? WHERE id=?", reason, now, now, job.RefID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE release_steps SET status='failed',detail=CONCAT(detail,CHAR(10),?),finished_at=? WHERE release_id=? AND status='running'", reason, now, job.RefID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE release_steps SET status='skipped' WHERE release_id=? AND status='pending'", job.RefID)
		changed = err == nil
		return err
	})
	if err == nil && changed {
		r.events.Publish(ctx, job.RefID, Event{Type: "release.finished", Status: StatusFailed})
	}
	return status, err
}

type stepEnv struct {
	jenkins        ports.Jenkins
	boundJenkins   bool
	serviceKey     string
	jenkinsJob     string
	version        string
	env            string
	branch         string
	ansibleGroup   string
	healthCheckURL string
	defs           []StepDefinition
	deployer       deploy.Deployer
	deployReq      deploy.Request
	skipBuild      bool
	registryID     string
	buildSpec      *ports.BuildSpec
}

func (r *Runner) runStep(ctx context.Context, dbctx context.Context, row Row, step StepRow, env stepEnv) error {
	def, err := stepDefinition(env.defs, step.Seq)
	if err != nil {
		return err
	}

	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if err := r.repo.UpdateStep(dbctx, step.ID, StepPatch{Status: ptr(StepRunning), StartedAt: &now, Detail: ptr("")}); err != nil {
		return err
	}
	r.events.Publish(dbctx, row.ID, Event{
		Type: "release.step", ReleaseID: row.ID, StepID: step.ID, StepSeq: step.Seq, Status: StepRunning,
	})

	var lines []string
	write := func(line string) {
		lines = append(lines, line)
		r.events.Publish(dbctx, row.ID, Event{
			Type: "release.log", ReleaseID: row.ID, StepSeq: step.Seq, Line: line,
		})
	}

	write(fmt.Sprintf("==> [%d/%d] %s：%s", step.Seq, len(env.defs), def.Name, def.Description))

	switch step.Seq {
	case 1:
		err = r.stepArtifact(ctx, env, write)
	case 2:
		if env.skipBuild {
			err = r.stepReuse(ctx, env, write)
		} else {
			err = r.stepBuild(ctx, dbctx, row.ID, env, write)
		}
	case 3:
		err = env.deployer.Apply(ctx, env.deployReq, write)
	case 4:
		err = env.deployer.Rollout(ctx, env.deployReq, write)
	case 5:
		err = env.deployer.Verify(ctx, env.deployReq, write)
	default:
		err = fmt.Errorf("未定义的流水线步骤 %d", step.Seq)
	}

	if err != nil {
		detail := strings.Join(lines, "\n")
		finishedAt := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		_ = r.repo.UpdateStep(dbctx, step.ID, StepPatch{
			Status: ptr(StepFailed), Detail: &detail, FinishedAt: &finishedAt,
		})
		r.events.Publish(dbctx, row.ID, Event{
			Type: "release.step", ReleaseID: row.ID, StepID: step.ID, StepSeq: step.Seq,
			Status: StepFailed, Detail: err.Error(),
		})
		return err
	}

	detail := strings.Join(lines, "\n")
	finishedAt := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	if err := r.repo.UpdateStep(dbctx, step.ID, StepPatch{
		Status: ptr(StepSuccess), Detail: &detail, FinishedAt: &finishedAt,
	}); err != nil {
		return err
	}
	r.events.Publish(dbctx, row.ID, Event{
		Type: "release.step", ReleaseID: row.ID, StepID: step.ID, StepSeq: step.Seq,
		Status: StepSuccess, Detail: detail,
	})
	return nil
}

// ── 五个步骤 ────────────────────────────────────────────────

var ciBrandWord = regexp.MustCompile(`(?i)jenkins`)

// sanitizeCILog 把 CI 控制台里带 Jenkins 的路径/脚本名替换成中性的 ci，
// 避免发布日志出现具体 CI 产品的名字。
func sanitizeCILog(line string) string {
	return ciBrandWord.ReplaceAllString(line, "ci")
}

func (r *Runner) stepArtifact(ctx context.Context, env stepEnv, write func(string)) error {
	write(fmt.Sprintf("校验版本号：%s", env.version))
	if !versionPattern.MatchString(env.version) {
		return fmt.Errorf("版本号格式不合法：%s（应形如 v1.4.2）", env.version)
	}
	if err := sleepCtx(ctx, 300*time.Millisecond); err != nil {
		return err
	}
	write(fmt.Sprintf("部署执行：%s", map[bool]string{true: "预演", false: "真实执行"}[env.deployReq.DryRun]))
	write(fmt.Sprintf("部署目标：%s（%s）", env.deployReq.Target.Type, env.deployReq.Target.Summary()))
	write(fmt.Sprintf("本次镜像：%s", env.deployReq.Image))
	if env.skipBuild {
		write("构建策略：跳过 CI，直接复用镜像仓库中已有 tag")
	}
	if err := sleepCtx(ctx, 300*time.Millisecond); err != nil {
		return err
	}
	write("版本和部署参数检查完成")
	return sleepCtx(ctx, 200*time.Millisecond)
}

func (r *Runner) stepBuild(ctx context.Context, dbctx context.Context, releaseID string, env stepEnv, write func(string)) error {
	// 平台内构建：未绑定 Jenkins 且解析出构建规格时，用平台引擎。
	// 构建方式由 spec.Method 决定：K8s 目标走 Kaniko，虚拟机目标走本机 docker build。
	if !env.boundJenkins && env.buildSpec != nil && r.bundle.Build != nil {
		switch env.buildSpec.Method {
		case ports.BuildMethodDocker:
			write("CI 来源：平台内构建（本机 docker build，供虚拟机部署）")
		default:
			write("CI 来源：平台内构建（Kaniko 构建 Pod）")
		}
		write(fmt.Sprintf("构建镜像：%s", env.buildSpec.Destination))
		if err := r.bundle.Build.Run(ctx, *env.buildSpec, write); err != nil {
			return err
		}
		// 平台构建成功后，把「构建号」留空（没有 Jenkins 构建号），
		// 后续部署阶段直接使用 buildSpec.Destination 作为镜像。
		return nil
	}

	// 绑定外部 Jenkins 时，实时日志直接使用 Jenkins 原始控制台：
	// 不再插入平台的「CI 来源 / 触发任务 / 已入队」包装行，
	// 用户看到的就和 Jenkins 控制台一致（Started by user … / Finished: SUCCESS）。
	if !env.boundJenkins {
		write("CI 来源：平台内置适配器")
		write(fmt.Sprintf("触发构建任务：%s", env.jenkinsJob))
	}

	ci := env.jenkins
	if ci == nil {
		return fmt.Errorf("未绑定 CI 执行器，无法执行构建")
	}
	ref, err := ci.TriggerBuild(ctx, env.jenkinsJob, map[string]string{
		"VERSION": env.version,
		"ENV":     env.env,
		// 把平台发布单上的分支传给 Jenkins，任务里的 BRANCH 参数才能真正生效。
		"BRANCH": env.branch,
	})
	if err != nil {
		return err
	}

	if ref.BuildNo > 0 {
		buildNo := ref.BuildNo
		_ = r.repo.Update(dbctx, releaseID, Patch{JenkinsBuildNo: &buildNo})
	}
	if !env.boundJenkins {
		write(fmt.Sprintf("已入队（queue=%s），构建号 #%d", ref.QueueID, ref.BuildNo))
	}

	printed := 0
	deadline := time.Now().Add(3 * time.Minute)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		status, err := ci.GetBuildStatus(ctx, env.jenkinsJob, ref.BuildNo)
		if err != nil {
			return err
		}

		lines := strings.Split(status.Log, "\n")
		for _, line := range lines[min(printed, len(lines)):] {
			if strings.TrimSpace(line) != "" {
				// 对外日志统一去掉 Jenkins 字样（工作目录、临时脚本名等）。
				write(sanitizeCILog(line))
			}
		}
		printed = len(lines)

		if !status.Building {
			if status.Result != "SUCCESS" {
				return fmt.Errorf("构建 #%d 结果为 %s", ref.BuildNo, status.Result)
			}
			// 原始控制台已经以 Finished: SUCCESS 结尾，这里不再追加平台文案。
			if !env.boundJenkins {
				write("构建成功，制品已上传制品库")
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("构建超时（180s）")
		}
		if err := sleepCtx(ctx, 800*time.Millisecond); err != nil {
			return err
		}
	}
}

// stepReuse 是「一键重新发布」的第 2 步：代码已是最新、制品已在仓库，
// 因此不触发 Jenkins，只核对镜像 tag，然后直接进入部署阶段。
//
// 真实执行且绑定了真实仓库时，校验失败必须让发布失败 —— 否则会把一个
// 根本不存在的镜像写进 K8s Deployment，现场表现为 ImagePullBackOff。
// 预演只打印、不阻断，保证没有外部仓库时流水线仍可完整走查。
func (r *Runner) stepReuse(ctx context.Context, env stepEnv, write func(string)) error {
	write("代码仓库已是最新：跳过构建，直接复用镜像仓库中的制品")
	write(fmt.Sprintf("目标镜像：%s", env.deployReq.Image))
	if err := sleepCtx(ctx, 200*time.Millisecond); err != nil {
		return err
	}
	if r.verifyImage == nil || env.registryID == "" {
		write("未绑定镜像仓库：跳过远端 tag 核对，继续部署阶段")
		write("如需强校验，请在「镜像仓库」模块登记并在发布表单里选择来源")
		return nil
	}

	check, err := r.verifyImage(ctx, env.registryID, env.deployReq.Image)
	if err != nil {
		if env.deployReq.DryRun {
			write("[预演] 镜像仓库暂不可用：" + err.Error())
			return nil
		}
		return fmt.Errorf("校验镜像失败：%w", err)
	}
	write(check.Detail)
	if check.Strict && !check.Found {
		if env.deployReq.DryRun {
			write("[预演] 镜像未确认存在，仅打印，不阻断流水线")
			return nil
		}
		return fmt.Errorf("制品校验未通过：%s", check.Detail)
	}
	if check.Checked && check.Found {
		write("制品就绪，进入部署阶段")
	}
	return nil
}

// ── 收尾 ────────────────────────────────────────────────────

// alreadyCancelled 在收尾前确认发布单是否已被取消：
// 取消是用户显式意图，任何执行器都不该把它覆盖成 success / failed。
func (r *Runner) alreadyCancelled(ctx context.Context, releaseID string) bool {
	row, err := r.repo.FindByID(ctx, releaseID)
	if err != nil || row == nil {
		return false
	}
	return row.Status == StatusCancelled
}

func (r *Runner) fail(ctx context.Context, releaseID string, steps []StepRow, cause error) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	reason := cause.Error()

	for _, step := range steps {
		switch step.Status {
		case StepPending:
			_ = r.repo.UpdateStep(ctx, step.ID, StepPatch{Status: ptr(StepSkipped)})
		}
	}

	status := StatusFailed
	_ = r.repo.Update(ctx, releaseID, Patch{
		Status:        &status,
		FailureReason: &reason,
		FinishedAt:    &now,
	})
	r.events.Publish(ctx, releaseID, Event{Type: "release.finished", ReleaseID: releaseID, Status: StatusFailed})
	r.log.Error("发布失败", "releaseId", releaseID, "reason", reason)
}

// cancelRemaining 把未执行的步骤标为 skipped 并落终态。
func (r *Runner) cancelRemaining(ctx context.Context, releaseID string, remaining []StepRow) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	for _, step := range remaining {
		_ = r.repo.UpdateStep(ctx, step.ID, StepPatch{Status: ptr(StepSkipped)})
	}
	status := StatusCancelled
	reason := "用户取消发布"
	_ = r.repo.Update(ctx, releaseID, Patch{
		Status:        &status,
		FailureReason: &reason,
		FinishedAt:    &now,
	})
	r.events.Publish(ctx, releaseID, Event{Type: "release.finished", ReleaseID: releaseID, Status: StatusCancelled})
}

func (r *Runner) finish(ctx context.Context, releaseID, status, reason string) {
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	patch := Patch{Status: &status, FinishedAt: &now}
	if reason != "" {
		patch.FailureReason = &reason
	}
	_ = r.repo.Update(ctx, releaseID, patch)
	r.events.Publish(ctx, releaseID, Event{Type: "release.finished", ReleaseID: releaseID, Status: status})
}

func isTerminal(status string) bool {
	switch status {
	case StatusSuccess, StatusFailed, StatusCancelled, StatusRejected:
		return true
	}
	return false
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func ptr[T any](v T) *T { return &v }

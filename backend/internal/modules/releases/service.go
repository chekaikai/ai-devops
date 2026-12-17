package releases

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/modules/approvals"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/auth"
	"github.com/pcxx/ops-platform/internal/modules/catalog"
	"github.com/pcxx/ops-platform/internal/outbox"
	"github.com/pcxx/ops-platform/internal/store"
)

// StepView 是流水线步骤的对外表示。
type StepView struct {
	ID         string  `json:"id"`
	Seq        int     `json:"seq"`
	Name       string  `json:"name"`
	Status     string  `json:"status"`
	Detail     string  `json:"detail"`
	StartedAt  *string `json:"startedAt"`
	FinishedAt *string `json:"finishedAt"`
}

// View 是发布单的对外表示。字段名与 Node 版一致，前端不需要改。
type View struct {
	ID              string        `json:"id"`
	ServiceID       string        `json:"serviceId"`
	ServiceName     string        `json:"serviceName"`
	ServiceKey      string        `json:"serviceKey"`
	JenkinsJob      string        `json:"jenkinsJob"`
	Env             string        `json:"env"`
	Version         string        `json:"version"`
	Branch          string        `json:"branch"`
	CommitSHA       string        `json:"commitSha"`
	Status          string        `json:"status"`
	RequestedBy     string        `json:"requestedBy"`
	RequestedByName string        `json:"requestedByName"`
	ApprovedByName  *string       `json:"approvedByName"`
	ApprovedAt      *string       `json:"approvedAt"`
	RejectReason    *string       `json:"rejectReason"`
	JenkinsBuildNo  *int          `json:"jenkinsBuildNo"`
	FailureReason   *string       `json:"failureReason"`
	StartedAt       *string       `json:"startedAt"`
	FinishedAt      *string       `json:"finishedAt"`
	CreatedAt       string        `json:"createdAt"`
	UpdatedAt       string        `json:"updatedAt"`
	Steps           []StepView    `json:"steps"`
	Running         bool          `json:"running"`
	TargetType      string        `json:"targetType"`
	Target          deploy.Target `json:"target"`
	DryRun          bool          `json:"dryRun"`
	SkipBuild       bool          `json:"skipBuild"`
	RegistryID      string        `json:"registryId"`
	RedeployFrom    string        `json:"redeployFrom"`
	Image           string        `json:"image"`
	// Pipeline 是这条发布单用到的 Jenkinsfile。空串表示平台默认生成，
	// 非空则是用户在发布表单里编辑过、存档留痕的那一份。
	Pipeline string `json:"pipeline"`
	// ApprovalChain 是多级会签链的级名；空数组表示单级审批。
	ApprovalChain []string `json:"approvalChain"`
	// ApprovalProgress 表示会签进度：第几级 / 共几级。单级时 1/1。
	ApprovalSeq   int    `json:"approvalSeq"`
	ApprovalTotal int    `json:"approvalTotal"`
	ApprovalLevel string `json:"approvalLevel"`
	// GrayWeights 是灰度放量序列（百分比）；空数组表示不灰度。
	GrayWeights []int `json:"grayWeights"`
	// RollbackFrom 是回滚来源发布单 id；RollbackToVersion 是回滚目标版本。
	RollbackFrom      string `json:"rollbackFrom"`
	RollbackToVersion string `json:"rollbackToVersion"`
}

// CreateInput 是创建发布单的入参（已通过 handler 校验）。
type CreateInput struct {
	sourceCommit    string
	rollbackFrom    string
	rollbackVersion string
	ServiceID       string
	Env             string
	Version         string
	Branch          string
	Target          deploy.Target
	DryRun          bool
	// SkipBuild 表示制品已存在，流水线第 2 步改为复用镜像而非触发 Jenkins。
	SkipBuild    bool
	RegistryID   string
	RedeployFrom string
	// Image 是本次发布要部署的完整镜像地址（含 tag）。
	// 留空表示由 target + version 推导，普通新建发布走的就是这条路径。
	Image string
	// Pipeline 是用户编辑过的 Jenkinsfile。空串 = 用平台默认生成。
	Pipeline string
	// Language 是本次发布选定的语言（java / node / python / go / other）。
	// 空串表示调用方没选，执行时按服务目录的 runtime 解释。
	Language string
	// ApprovalChain 是多级会签链的级名（如 ["运营审批","安全审批"]）。
	// 空或长度为 1 时退化为单级审批。
	ApprovalChain []string
	// GrayWeights 是灰度放量序列（百分比，如 [10,50,100]）。
	// 空表示一次性全量发布，不灰度。
	GrayWeights []int
}

// RedeployInput 是「一键重新发布」允许覆盖的少量参数。
// 目标、分支、命令模板等全部沿用模板发布单，不传即不改。
type RedeployInput struct {
	Version    string
	RegistryID string
	// Image 覆盖本次发布的镜像地址；前端「立即发布」选完 tag 后传进来。
	Image string
	// Target 只覆盖模板目标里被显式传值的字段：
	// K8s 发布每次都要选命名空间 + 服务名称，其余沿用模板。
	Target    *deploy.Target
	DryRun    *bool
	SkipBuild *bool
	// Pipeline 覆盖本次发布的 Jenkinsfile；空串沿用模板里的自定义脚本。
	Pipeline *string
}

// Service 是发布状态机。
//
// 状态流转：
//
//	pending_approval --approve--> approved --(runner)--> deploying --> success | failed
//	pending_approval --reject---> rejected
//	pending_approval --cancel---> cancelled
//	failed / cancelled --retry--> approved --(runner)--> deploying ...
//
// CommitResolver 按「服务 + 分支」查真实的最新提交。
//
// 返回空串表示服务未绑定 GitLab，发布单不记录 commit sha；
// 绑定了 GitLab 的服务，发布单里记录的是可追溯的真实 commit。
// 用函数注入而不是让 releases 依赖 integrations 包，保持模块边界单向。
type CommitResolver func(ctx context.Context, serviceID, branch string) (string, string, error)

type Service struct {
	repo      *Repository
	approvals *approvals.Repository
	catalog   *catalog.Service
	jobs      *jobs.Repository
	events    *EventStore
	audit     *audit.Repository
	db        *store.DB
	log       *slog.Logger
	commits   CommitResolver
	// outbox 启用后，发布状态事件与业务写入同事务落库，由后台投递器异步投递。
	// 为空时保持原行为：事务提交后直接写事件流。
	outbox *outbox.Repository
	// platformBuild 表示 PLATFORM_BUILD=kaniko：开启后未绑定 Jenkins 的服务
	// 由平台自己的 Kaniko 构建 Pod 完成构建。
	platformBuild bool
}

// AttachOutbox 启用事务性发件箱。
//
// 用可选注入而不是加构造参数：新建发布、审批、重试的事务边界不变，
// 未启用时行为与历史完全一致（提交后直接广播），便于分批灰度。
func (s *Service) AttachOutbox(repo *outbox.Repository) { s.outbox = repo }

// emitTx 把一条状态事件写进调用方事务。
//
// 返回 needPublish=true 表示没有启用 outbox，调用方必须在事务提交后直接广播，
// 否则前端收不到这次状态变化。
func (s *Service) emitTx(ctx context.Context, tx *sql.Tx, releaseID string, ev Event) (bool, error) {
	ev.ReleaseID = releaseID
	if s.outbox == nil {
		return true, nil
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return false, fmt.Errorf("序列化发布事件失败: %w", err)
	}
	if err := s.outbox.EnqueueTx(ctx, tx, outbox.AggregateRelease, releaseID, ev.Type, payload); err != nil {
		return false, err
	}
	return false, nil
}

// publishAfterCommit 是未启用 outbox 时的回退路径。
func (s *Service) publishAfterCommit(ctx context.Context, releaseID string, ev Event, needed bool) {
	if !needed {
		return
	}
	s.events.Publish(ctx, releaseID, ev)
}

// BuildEngine 返回本次发布实际由谁执行构建：jenkins / platform。
//
// 与 PipelineScript 的判定保持一致，供前端在「构建配置」里直说
// 「这个服务现在是谁在构建」，不必让用户自己从脚本形态里猜。
func (s *Service) BuildEngine(jenkinsBound bool) string {
	if jenkinsBound || !s.platformBuild {
		return "jenkins"
	}
	return "platform"
}

func NewService(
	repo *Repository,
	approvalRepo *approvals.Repository,
	catalogSvc *catalog.Service,
	jobsRepo *jobs.Repository,
	events *EventStore,
	auditRepo *audit.Repository,
	db *store.DB,
	log *slog.Logger,
	commits CommitResolver,
	platformBuild bool,
) *Service {
	return &Service{
		repo:          repo,
		approvals:     approvalRepo,
		catalog:       catalogSvc,
		jobs:          jobsRepo,
		events:        events,
		audit:         auditRepo,
		db:            db,
		log:           log,
		commits:       commits,
		platformBuild: platformBuild,
	}
}

// List 返回发布列表（不含步骤）。
func (s *Service) List(ctx context.Context, f Filter) ([]View, error) {
	rows, err := s.repo.List(ctx, f)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	// 会签进度一次批量取回，避免每行一次 FindByRelease 的 N+1 查询。
	latest, err := s.approvals.LatestByReleases(ctx, ids)
	if err != nil {
		s.log.Warn("批量读取审批进度失败，本次列表不展示会签级次", "error", err)
		latest = nil
	}
	out := make([]View, 0, len(rows))
	for _, row := range rows {
		out = append(out, s.buildView(row, nil, latest[row.ID]))
	}
	return out, nil
}

// Detail 返回发布单详情（含完整流水线）。
func (s *Service) Detail(ctx context.Context, id string) (View, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return View{}, err
	}
	if row == nil {
		return View{}, apperr.NotFound("发布单")
	}
	return s.toView(ctx, *row, true), nil
}

// Stats 汇总发布数据。
func (s *Service) Stats(ctx context.Context) (Stats, error) { return s.repo.Stats(ctx) }

// Delete 删除一条已经结束的发布单。
//
// 只允许删终态（成功 / 失败 / 已取消 / 已拒绝）：进行中的发布单被删掉后
// runner 会失去归属，任务还在跑却查不到记录，所以必须先取消再删。
func (s *Service) Delete(ctx context.Context, id string, actor identity.User) error {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return err
	}
	if row == nil {
		return apperr.NotFound("发布单")
	}
	switch row.Status {
	case StatusSuccess, StatusFailed, StatusCancelled, StatusRejected:
	default:
		return apperr.Conflict("发布单还在进行中，请先取消后再删除")
	}
	if err := s.repo.Delete(ctx, id); err != nil {
		return err
	}
	s.recordAudit(ctx, actor, "release.delete", id,
		fmt.Sprintf("删除发布单 %s %s → %s（%s，由 %s 发起）",
			row.ServiceKey, row.Version, row.Env, row.Status, row.RequestedByName))
	return nil
}

// Create 创建发布单：写发布单、审批单、流水线步骤三步必须原子。
func (s *Service) Create(ctx context.Context, in CreateInput, actor identity.User) (View, error) {
	return s.create(ctx, in, actor, false)
}

// create 是「新建发布」与「一键重新发布」共用的实现。
//
// autoApprove=true 时审批单直接落 approved 并立刻入队：一键发布的语义就是
// 不再打开表单、也不再跑一次审批。整条操作仍然完整落库、留审计、可回放，
// 不会因为跳过人工步骤就变成不可追踪的「暗箱发布」。
func (s *Service) create(ctx context.Context, in CreateInput, actor identity.User, autoApprove bool) (View, error) {
	service, err := s.catalog.MustFind(ctx, in.ServiceID)
	if err != nil {
		return View{}, err
	}
	// 新建发布不再要求选版本：源码构建时用时间戳生成版本号，同时作为镜像 tag。
	// 0.0.0-20261113153045 满足既有的版本号规则，也能按时间自然排序。
	in.Branch = strings.TrimSpace(in.Branch)
	if in.Branch == "" {
		in.Branch = "master"
	}
	in.Version = strings.TrimSpace(in.Version)
	if in.Version == "" {
		// 自动生成的版本是时间戳，不套语义化规则；只有用户手填的才校验。
		in.Version = autoVersion(time.Now())
	} else if !versionPattern.MatchString(in.Version) {
		return View{}, apperr.Validation("版本号需形如 v1.4.2 或 1.4.2（留空则自动生成）", nil)
	}
	// K8s 发布的目标（集群 / 命名空间 / 负载）完全由本次表单给出，
	// 不依赖服务目录里的环境目标；只有虚拟机发布才必须先配好主机组。
	targetCfg, err := s.catalog.FindTarget(ctx, in.ServiceID, in.Env)
	if err != nil {
		isK8s := in.Target.Type == deploy.TypeK8s
		var appErr *apperr.Error
		if !isK8s || !errors.As(err, &appErr) || appErr.Code != apperr.CodeNotFound {
			return View{}, err
		}
	}

	// 目标类型缺省为虚拟机：历史客户端不带 target 时仍能正常提单。
	// 服务目录里配置的主机组与端口作为兜底，让老发布单在详情页里也有可读的目标信息。
	target := in.Target
	if target.Type == "" {
		target.Type = deploy.TypeVM
	}
	if target.Type == deploy.TypeVM && target.AnsibleGroup == "" && targetCfg.AnsibleGroup != "" {
		target.AnsibleGroup = targetCfg.AnsibleGroup
	}
	// 首次发布的 YAML 是配置主体：先按 YAML 里的 kind/name/namespace 补齐坐标，
	// 再走统一校验，避免前端漏传 Deployment / 命名空间时被误判为非法。
	if err := target.NormalizeManifest(); err != nil {
		return View{}, apperr.Validation(err.Error(), nil)
	}
	if err := target.Validate(); err != nil {
		return View{}, apperr.Validation(err.Error(), nil)
	}
	// 前端把镜像来源放在 target.registryId 里；发布单同时冗余一列，
	// 执行器无需解析完整 Target 就能找到仓库，也让历史单保持可读。
	if in.RegistryID == "" {
		in.RegistryID = target.RegistryID
	}

	active, err := s.repo.HasActive(ctx, in.ServiceID, in.Env)
	if err != nil {
		return View{}, err
	}
	if active != nil {
		return View{}, apperr.Conflict(fmt.Sprintf(
			"该服务在 %s 环境已有进行中的发布单（%s / %s）", in.Env, active.Version, active.Status))
	}

	releaseID := uuid.NewString()
	approvalID := uuid.NewString()
	now := clock.Now()
	status := StatusPendingApproval
	approvalStatus := approvals.StatusPending
	if autoApprove {
		status, approvalStatus = StatusApproved, approvals.StatusApproved
	}
	commit := in.sourceCommit

	// 会签链：清洗后落库。空链退化为单级审批。
	chain := normalizeChain(in.ApprovalChain)
	chainTotal := 1
	if len(chain) > 0 {
		chainTotal = len(chain)
	}
	// 灰度序列：清洗后落库。空表示不灰度。
	weights := normalizeWeights(in.GrayWeights)

	// 绑定了 GitLab 的服务取真实提交；无法解析时留空，由平台构建记录实际提交，
	// 不能因为代码仓库抖动就让整个发布流程提不了单。
	if !in.SkipBuild && s.commits != nil {
		if sha, _, err := s.commits(ctx, in.ServiceID, in.Branch); err == nil && sha != "" {
			commit = sha
		} else if err != nil {
			s.log.Warn("读取 GitLab 最新提交失败，将在构建时记录提交", "serviceId", in.ServiceID, "reason", err)
		}
	}

	// 镜像地址在提单这一刻定格：之后仓库地址、服务 key 或版本再变，
	// 这条发布单记录的仍然是它当初真正部署的那个镜像，历史才可复现。
	image := strings.TrimSpace(in.Image)
	if image == "" {
		image = target.Image(service.Key, in.Version)
	}

	defs := PipelineFor(target.Type, in.SkipBuild)
	steps := make([]StepRow, 0, len(defs))
	for _, def := range defs {
		steps = append(steps, StepRow{
			ID:        uuid.NewString(),
			ReleaseID: releaseID,
			Seq:       def.Seq,
			Name:      def.Name,
		})
	}

	releaseRow := Row{
		RollbackFrom: in.rollbackFrom, RollbackToVersion: in.rollbackVersion,
		ID:              releaseID,
		ServiceID:       service.ID,
		Env:             in.Env,
		Version:         in.Version,
		Branch:          in.Branch,
		CommitSHA:       commit,
		Status:          status,
		RequestedBy:     actor.ID,
		RequestedByName: actor.Name,
		CreatedAt:       now,
		UpdatedAt:       now,
		TargetType:      target.Type,
		Target:          target,
		DryRun:          in.DryRun,
		SkipBuild:       in.SkipBuild,
		RegistryID:      in.RegistryID,
		RedeployFrom:    in.RedeployFrom,
		Image:           image,
		Pipeline:        in.Pipeline,
		Language:        in.Language,
		ApprovalChain:   encodeChain(chain),
		GrayWeights:     encodeWeights(weights),
	}
	approvalRow := approvals.Row{
		ID:              approvalID,
		ReleaseID:       releaseID,
		Status:          approvalStatus,
		RequestedBy:     actor.ID,
		RequestedByName: actor.Name,
		CreatedAt:       now,
		Seq:             1,
		Total:           chainTotal,
		LevelName:       levelName(chain, 0),
	}
	approvedEvent := Event{Type: "release.updated", Status: StatusApproved}
	var needPublish bool
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		var txErr error
		needPublish, txErr = s.insertReleaseTx(ctx, tx, releaseRow, approvalRow, steps, autoApprove,
			"一键重新发布：复用已发布配置，自动放行")
		return txErr
	})
	if err != nil {
		return View{}, releaseConflict(err)
	}

	mode := "预演"
	if !in.DryRun {
		mode = "真实执行"
	}
	action, detail := "release.create",
		fmt.Sprintf("%s %s → %s（分支 %s，目标 %s，%s）",
			service.Key, in.Version, in.Env, in.Branch, target.Summary(), mode)
	// 立即发布 / 回滚复用历史配置：即使重新走审批，审计里也标注「一键重新发布」来源。
	if in.RedeployFrom != "" {
		action = "release.redeploy"
		build := "跳过构建"
		if !in.SkipBuild {
			build = "重新构建"
		}
		approveNote := "自动放行审批"
		if !autoApprove {
			approveNote = "重新进入待审批"
		}
		detail = fmt.Sprintf("一键重新发布：复用发布单 %s 的配置（%s %s → %s，目标 %s，镜像 %s，%s，%s，%s）",
			in.RedeployFrom, service.Key, in.Version, in.Env, target.Summary(),
			image, mode, build, approveNote)
	}
	if autoApprove {
		s.publishAfterCommit(ctx, releaseID, approvedEvent, needPublish)
	}
	s.log.Info("发布单已创建", "releaseId", releaseID, "service", service.Key,
		"env", in.Env, "version", in.Version, "requestedBy", actor.ID, "autoApprove", autoApprove)
	s.recordAudit(ctx, actor, action, releaseID, detail)

	return s.Detail(ctx, releaseID)
}

// insertReleaseTx 把一条发布单的初始状态完整写进调用方事务。
//
// 抽出来是为了让「正常提单」与「回滚提单」共用同一段写入逻辑。回滚必须在
// 锁定来源单的同一个事务里建单：否则「读到 success → 期间来源单转为失败 →
// 仍建出回滚单」这种漂移在生产上无法复现，也无法解释。
//
// autoApprove=true 时同时投递任务、写审批决策和状态事件，三件事与建单同生共死。
func (s *Service) insertReleaseTx(ctx context.Context, tx *sql.Tx, row Row, approval approvals.Row,
	steps []StepRow, autoApprove bool, approveNote string) (bool, error) {
	if err := s.repo.Insert(ctx, tx, row); err != nil {
		return false, err
	}
	if err := s.approvals.Insert(ctx, tx, approval); err != nil {
		return false, err
	}
	needPublish := false
	if autoApprove {
		if _, err := s.jobs.EnqueueTx(ctx, tx, jobs.KindRelease, row.ID); err != nil {
			return false, err
		}
		if err := s.approvals.Decide(ctx, tx, approval.ID, approvals.StatusApproved,
			row.RequestedBy, row.RequestedByName, approveNote); err != nil {
			return false, err
		}
		if err := s.repo.UpdateInTx(ctx, tx, row.ID, Patch{
			ApprovedBy:     &row.RequestedBy,
			ApprovedByName: &row.RequestedByName,
			ApprovedAt:     &row.CreatedAt,
		}); err != nil {
			return false, err
		}
		var err error
		needPublish, err = s.emitTx(ctx, tx, row.ID, Event{Type: "release.updated", Status: StatusApproved})
		if err != nil {
			return false, err
		}
	}
	if err := s.repo.InsertSteps(ctx, tx, steps); err != nil {
		return false, err
	}
	return needPublish, nil
}

// Latest 返回某服务在某环境最近一条可复用的终态发布单，供「立即发布」确认框展示配置。
func (s *Service) Latest(ctx context.Context, serviceID, env string) (View, error) {
	row, err := s.repo.LatestTerminal(ctx, serviceID, env)
	if err != nil {
		return View{}, err
	}
	if row == nil {
		return View{}, apperr.NotFound("该服务在此环境可复用的发布记录")
	}
	return s.toView(ctx, *row, false), nil
}

// PipelineScript 渲染「这次发布到底在哪儿执行」。
//
// 返回的第二个值是执行引擎：jenkins（绑定 Jenkins，脚本是 Jenkinsfile）
// 或 platform（没绑 Jenkins，脚本描述平台自己的 Kaniko 构建 Pod）。
//
// 只读、不落库：脚本完全由入参推导，避免和历史发布单形成第二份真相。
// 发布表单允许直接输入新服务名（服务目录里还没有实体），因此除了 serviceId，
// 也接受调用方带来的 serviceKey / serviceName 作为兜底；环境目标缺失不算错误——
// 首次发布时它本来就可能还没配好，缺的那部分会以 inventory/$ENV 之类的占位出现。
func (s *Service) PipelineScript(ctx context.Context, in ScriptInput) (string, string, error) {
	service, err := s.catalog.MustFind(ctx, in.ServiceID)
	found := err == nil
	if err != nil {
		// 只有「服务不存在」可以退到调用方带来的 key；数据库等错误照常抛出。
		var appErr *apperr.Error
		if !errors.As(err, &appErr) || appErr.Code != apperr.CodeNotFound {
			return "", "", err
		}
		if strings.TrimSpace(in.ServiceKey) == "" {
			return "", "", err
		}
	}
	if found {
		in.ServiceKey = service.Key
		in.ServiceName = service.Name
		// 语言：调用方（构建配置弹窗，用户正在改下拉）给的优先，
		// 没给就用服务目录里存的。它决定渲染哪套语言的通用 Jenkinsfile。
		if strings.TrimSpace(in.Runtime) == "" {
			in.Runtime = service.Runtime
		}
		// 平台内构建脚本要展示 clone 源与 Dockerfile 位置：这两项本来就属于
		// 服务目录的构建配置，调用方不需要（也不应该）重复传一遍。
		in.RepoURL = service.RepoURL
		in.DockerfilePath = service.DockerfilePath
		// 构建参数要进 Jenkinsfile 的 --build-arg：内网环境下 Dockerfile 的基础镜像
		// 往往靠 BASE_IMAGE 指向 Harbor，漏了它构建就会去外网拉镜像直到超时。
		in.BuildArgs = parseBuildArgs(service.BuildArgs)
		// 构建工具链的服务级覆盖：调用方（构建配置弹窗正在编辑）给的优先，
		// 没给就用服务目录里存的；都为空表示沿用「构建工具链」页面里的默认值。
		if strings.TrimSpace(in.BuildImage) == "" {
			in.BuildImage = service.BuildImage
		}
		if strings.TrimSpace(in.BuildCommands) == "" {
			in.BuildCommands = service.BuildCommands
		}
		if strings.TrimSpace(in.BuildBaseImage) == "" {
			in.BuildBaseImage = service.BuildBaseImage
		}
		// 制品类型以调用方为准；没传就用服务目录里设定的默认（image / jar / war）。
		if strings.TrimSpace(in.ArtifactType) == "" {
			in.ArtifactType = service.ArtifactType
		}
		// 健康检查地址以服务目录为准，除非调用方显式覆盖。
		if strings.TrimSpace(in.HealthURL) == "" {
			in.HealthURL = service.HealthCheckURL
		}
		if target, err := s.catalog.FindTarget(ctx, in.ServiceID, in.Env); err == nil {
			if strings.TrimSpace(in.AnsibleGroup) == "" {
				in.AnsibleGroup = target.AnsibleGroup
			}
			in.Port = target.Port
		}
	}
	if strings.TrimSpace(in.Branch) == "" {
		in.Branch = "master"
	}
	if strings.TrimSpace(in.ServiceName) == "" {
		in.ServiceName = in.ServiceKey
	}
	// 脚本里要说清楚「这次发布到底由谁执行」：绑了 Jenkins 就是 Jenkinsfile，
	// 没绑就是平台内构建（Kaniko 构建 Pod）。同一个渲染器，出口不同。
	// 只有「服务没绑 Jenkins」且「本实例开启了平台内构建」时才是平台脚本；
	// 否则用户看到的仍应是 Jenkinsfile——那是它真实会被执行的东西。
	jenkinsBound := found && s.catalog.JenkinsBound(ctx, in.ServiceID)
	platformBuild := s.platformBuild && found && !jenkinsBound
	// Engine=jenkins 是「纯预览」覆盖：让没绑 Jenkins 的服务也能看到同一套配置的
	// Jenkinsfile（编译容器、命令、stage 完全一致），只换渲染出口，不改真实执行路径。
	previewAsJenkins := strings.TrimSpace(in.Engine) == "jenkins"
	in.PlatformBuild = platformBuild && !previewAsJenkins
	engine := s.BuildEngine(jenkinsBound)
	if previewAsJenkins {
		// 这段脚本确实是 Jenkinsfile，界面据此显示「由 Jenkins 执行」的说明。
		engine = "jenkins"
	}
	return Script(in), engine, nil
}

// Redeploy 以指定历史发布单为模板，一键复用它的目标、镜像与命令重新执行。
func (s *Service) Redeploy(ctx context.Context, templateID string, in RedeployInput, actor identity.User) (View, error) {
	row, err := s.repo.FindByID(ctx, templateID)
	if err != nil {
		return View{}, err
	}
	if row == nil {
		return View{}, apperr.NotFound("发布单")
	}
	if !isTerminal(row.Status) {
		return View{}, apperr.StateInvalid("该发布单仍在进行中（" + row.Status + "），请等结束后再重新发布")
	}
	return s.redeployFrom(ctx, *row, in, actor)
}

// RedeployByService 从服务目录直接发起：按「服务 + 环境」找最近一次配置。
func (s *Service) RedeployByService(ctx context.Context, serviceID, env string, in RedeployInput, actor identity.User) (View, error) {
	row, err := s.repo.LatestTerminal(ctx, serviceID, env)
	if err != nil {
		return View{}, err
	}
	if row == nil {
		return View{}, apperr.NotFound("该服务在此环境可复用的发布记录，请先新建一次发布")
	}
	return s.redeployFrom(ctx, *row, in, actor)
}

func (s *Service) redeployFrom(ctx context.Context, tmpl Row, in RedeployInput, actor identity.User) (View, error) {
	version := strings.TrimSpace(in.Version)
	if version == "" {
		version = tmpl.Version
	}
	if !versionPattern.MatchString(version) {
		return View{}, apperr.Validation("版本号需形如 v1.4.2 或 1.4.2", nil)
	}

	// 目标整体沿用模板；HostIDs 是切片，复制一份避免与模板共享底层数组。
	target := tmpl.Target
	target.HostIDs = append([]string{}, tmpl.Target.HostIDs...)
	if in.Target != nil {
		// 先合并再校验：前端可能只传命名空间 + 服务名称，集群来自模板，
		// 单独校验 override 会把合法请求判成「缺少集群」。
		target = deploy.Merge(target, *in.Target)
	}
	// 再次发布只改镜像：首次发布保存的 YAML 是建工作负载用的，
	// 回放它会把手改过的副本数、探针等一并覆盖，所以这里必须清空。
	target.Manifest = ""
	if err := target.Validate(); err != nil {
		return View{}, apperr.Validation(err.Error(), nil)
	}

	registryID := strings.TrimSpace(in.RegistryID)
	if registryID == "" {
		registryID = tmpl.RegistryID
	}
	dryRun := tmpl.DryRun
	if in.DryRun != nil {
		dryRun = *in.DryRun
	}
	// 默认跳过构建：调用一键发布的前提就是代码已最新、制品已在镜像仓库。
	skipBuild := true
	if in.SkipBuild != nil {
		skipBuild = *in.SkipBuild
	}

	// 镜像来源优先级：显式指定的镜像 > 模板当年记录的镜像（版本相同）> 现算。
	// 这样「只改版本号」时会得到新 tag 的镜像，而「什么都不改」时连模板里
	// 手填过的私有仓库地址都原样保留。
	image := strings.TrimSpace(in.Image)
	if image == "" {
		if version == tmpl.Version && tmpl.Image != "" {
			image = tmpl.Image
		} else {
			image = target.Image(strings.TrimSpace(tmpl.ServiceKey), version)
		}
	}
	if !skipBuild {
		image, _, _ = strings.Cut(image, "@")
	}
	if repo, _ := deploy.SplitImageReference(image); repo != "" {
		target.ImageRepo = repo
	}

	// autoApprove=false：立即发布也重新进入待审批，而不是复用上次配置直接放行。
	// 回滚仍走 Rollback（保持自动放行），这里只收紧「一键重新发布」。
	return s.create(ctx, CreateInput{
		ServiceID:    tmpl.ServiceID,
		Env:          tmpl.Env,
		Version:      version,
		Branch:       tmpl.Branch,
		Target:       target,
		DryRun:       dryRun,
		SkipBuild:    skipBuild,
		RegistryID:   registryID,
		RedeployFrom: tmpl.ID,
		Image:        image,
		Pipeline:     pipelineForRedeploy(tmpl, in),
		// 语言沿用模板单：立即发布是「同一套流水线再来一次」，
		// 否则用户上次选的 Node 模板会被服务默认的 Java 覆盖。
		Language: tmpl.Language,
	}, actor, false)
}

// pipelineForRedeploy 决定「立即发布」这次用什么 Jenkinsfile。
// 显式传了就用传的（包括主动清空 → 回默认）；否则沿用模板里的自定义脚本。
func pipelineForRedeploy(tmpl Row, in RedeployInput) string {
	if in.Pipeline != nil {
		return *in.Pipeline
	}
	return tmpl.Pipeline
}

// Approve 审批通过。多级会签时逐级推进：本级通过后若还有下一级，发布单保持在
// pending_approval 等待下一级审批；最后一级通过后才把任务投递给执行器。
// HTTP 立即返回，流水线异步跑。
func (s *Service) Approve(ctx context.Context, approvalID string, actor identity.User, comment string) (View, error) {
	approval, release, err := s.loadDecision(ctx, approvalID)
	if err != nil {
		return View{}, err
	}
	if err := auth.AssertNotSelfApproval(approval.RequestedBy, actor.ID, actor.Role); err != nil {
		return View{}, err
	}

	now := clock.Now()
	// 是否是最后一级会签：Seq 已到达 Total（1-based 序号）。
	finalLevel := approval.Seq >= approval.Total
	// needPublish 只在未启用 outbox 时为 true（事务提交后直接广播）。
	var needPublish bool

	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := s.lockDecision(ctx, tx, approval); err != nil {
			return err
		}
		if finalLevel {
			if _, err := s.jobs.EnqueueTx(ctx, tx, jobs.KindRelease, release.ID); err != nil {
				return err
			}
			if err := s.approvals.Decide(ctx, tx, approvalID, approvals.StatusApproved, actor.ID, actor.Name, comment); err != nil {
				return err
			}
			status := StatusApproved
			if err := s.repo.UpdateInTx(ctx, tx, release.ID, Patch{
				Status:         &status,
				ApprovedBy:     &actor.ID,
				ApprovedByName: &actor.Name,
				ApprovedAt:     &now,
			}); err != nil {
				return err
			}
			// 最终审批：状态、审批决策、任务投递、待发事件必须同生共死。
			var emitErr error
			needPublish, emitErr = s.emitTx(ctx, tx, release.ID, Event{Type: "release.updated", Status: StatusApproved})
			return emitErr
		}
		// 中间级：记录本级决策，推进会签链到下一级，发布单保持待审批。
		if err := s.approvals.Advance(ctx, tx, approvalID, actor.ID, actor.Name, comment); err != nil {
			return err
		}
		var emitErr error
		needPublish, emitErr = s.emitTx(ctx, tx, release.ID, Event{Type: "release.updated", Status: StatusPendingApproval})
		return emitErr
	})
	if err != nil {
		return View{}, err
	}

	if finalLevel {
		approveDetail := fmt.Sprintf("%s %s → %s 审批通过%s", release.ServiceKey, release.Version, release.Env, commentSuffix(comment))
		if auth.IsSelfApproval(approval.RequestedBy, actor.ID) {
			approveDetail += "（管理员自审，已豁免职责分离）"
		}
		s.recordAudit(ctx, actor, "release.approve", release.ID, approveDetail)

		s.publishAfterCommit(ctx, release.ID, Event{Type: "release.updated", Status: StatusApproved}, needPublish)
		s.log.Info("发布单审批通过", "releaseId", release.ID, "approver", actor.ID)
	} else {
		nextSeq := approval.Seq + 1
		nextName := levelName(decodeChain(release.ApprovalChain), nextSeq-1)
		s.recordAudit(ctx, actor, "release.approve.level",
			release.ID, fmt.Sprintf("会签第 %d/%d 级通过%s，流转到第 %d 级（%s）",
				approval.Seq, approval.Total, commentSuffix(comment), nextSeq, nextName))
		s.publishAfterCommit(ctx, release.ID, Event{Type: "release.updated", Status: StatusPendingApproval}, needPublish)
		s.log.Info("会签推进", "releaseId", release.ID, "level", approval.Seq, "total", approval.Total, "approver", actor.ID)
	}

	return s.Detail(ctx, release.ID)
}

// Reject 驳回发布单。
func (s *Service) Reject(ctx context.Context, approvalID string, actor identity.User, comment string) (View, error) {
	approval, release, err := s.loadDecision(ctx, approvalID)
	if err != nil {
		return View{}, err
	}
	if err := auth.AssertNotSelfApproval(approval.RequestedBy, actor.ID, actor.Role); err != nil {
		return View{}, err
	}

	now := clock.Now()
	rejectedEvent := Event{Type: "release.finished", Status: StatusRejected}
	var needPublish bool
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		if err := s.lockDecision(ctx, tx, approval); err != nil {
			return err
		}
		if err := s.approvals.Decide(ctx, tx, approvalID, approvals.StatusRejected, actor.ID, actor.Name, comment); err != nil {
			return err
		}
		status := StatusRejected
		if err := s.repo.UpdateInTx(ctx, tx, release.ID, Patch{
			Status:       &status,
			RejectReason: &comment,
			FinishedAt:   &now,
		}); err != nil {
			return err
		}
		var emitErr error
		needPublish, emitErr = s.emitTx(ctx, tx, release.ID, rejectedEvent)
		return emitErr
	})
	if err != nil {
		return View{}, err
	}

	rejectDetail := "驳回原因：" + comment
	if auth.IsSelfApproval(approval.RequestedBy, actor.ID) {
		rejectDetail += "（管理员自审，已豁免职责分离）"
	}
	s.recordAudit(ctx, actor, "release.reject", release.ID, rejectDetail)
	s.publishAfterCommit(ctx, release.ID, rejectedEvent, needPublish)
	s.log.Info("发布单被驳回", "releaseId", release.ID, "approver", actor.ID)

	return s.Detail(ctx, release.ID)
}

// Retry 重试失败或已取消的发布单。不需要重新走审批。
func (s *Service) Retry(ctx context.Context, releaseID string, actor identity.User) (View, error) {
	release, err := s.repo.FindByID(ctx, releaseID)
	if err != nil {
		return View{}, err
	}
	if release == nil {
		return View{}, apperr.NotFound("发布单")
	}
	if release.Status != StatusFailed && release.Status != StatusCancelled {
		return View{}, apperr.StateInvalid("只有 failed / cancelled 状态可重试，当前为 " + release.Status)
	}

	retryEvent := Event{Type: "release.updated", Status: StatusApproved}
	var needPublish bool
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE releases SET status=?, failure_reason=NULL, finished_at=NULL, updated_at=? WHERE id=? AND status IN ('failed','cancelled')", StatusApproved, clock.Now(), releaseID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return apperr.Conflict("发布状态已变化")
		}
		var busy int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM jobs WHERE kind=? AND ref_id=? AND status IN ('running','queued')", jobs.KindRelease, releaseID).Scan(&busy); err != nil {
			return err
		}
		if busy != 0 {
			return apperr.Conflict("上一次任务正在收尾")
		}
		if _, err := s.jobs.EnqueueTx(ctx, tx, jobs.KindRelease, releaseID); err != nil {
			return err
		}
		var emitErr error
		needPublish, emitErr = s.emitTx(ctx, tx, releaseID, retryEvent)
		return emitErr
	})
	if err != nil {
		return View{}, releaseConflict(err)
	}
	s.recordAudit(ctx, actor, "release.retry", releaseID, "重试发布 "+release.Version)
	s.publishAfterCommit(ctx, releaseID, retryEvent, needPublish)
	s.log.Info("发布单重试", "releaseId", releaseID, "operator", actor.ID)

	return s.Detail(ctx, releaseID)
}

// RollbackInput 是指定版本回滚的入参。
type RollbackInput struct {
	// ToVersion 是回滚目标版本。留空时由 handler 从目标发布单推导。
	ToVersion string
	// GrayWeights 可选：回滚也支持灰度放量；空表示一次性回滚。
	GrayWeights []int
}

// Rollback 从历史发布单回滚到指定版本。
//
// 回滚本质是「一次反向发布」：创建一条新的回滚单，复用目标坐标，把镜像
// 换成回滚目标版本，然后立即投递执行（回滚也要走审批？不——回滚是应急
// 操作，走审批会让故障现场拖得更久；这里沿用「一键发布」的自动放行语义，
// 但完整落库、留审计，保证可追溯）。
func (s *Service) Rollback(ctx context.Context, sourceID string, in RollbackInput, actor identity.User) (View, error) {
	var (
		viewID      string
		needPublish bool
		fromVersion string
		toVersion   string
		serviceKey  string
		envName     string
	)

	// 整个回滚决策在同一个事务里完成：锁来源单 → 校验状态 → 查历史制品 → 建回滚单。
	// 原实现是「先读来源单、再调 create 另开事务」，两个事务之间来源单可能被改
	// （例如被取消、被另一次发布覆盖），却仍然建出一张基于旧快照的回滚单。
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		src, err := scanRow(tx.QueryRowContext(ctx, selectRelease+" WHERE r.id=? FOR UPDATE", sourceID))
		if errors.Is(err, sql.ErrNoRows) {
			return apperr.NotFound("发布单")
		}
		if err != nil {
			return err
		}
		// 只有成功的发布单才有「可回滚」的目标；失败/取消/驳回的没有稳定的线上版本。
		if src.Status != StatusSuccess {
			return apperr.StateInvalid("只有成功状态的发布单可回滚，当前为 " + src.Status)
		}
		// 预演单只是流程演练，目标环境里并没有这次版本，不能作为回滚基线。
		if src.DryRun {
			return apperr.StateInvalid("预演单没有真实发布，不能作为回滚基线")
		}
		if isRollback(src.RollbackFrom) {
			return apperr.StateInvalid("不能对回滚单再次回滚，请选择一条原始发布单")
		}

		// 回滚目标版本：显式指定 > 来源单的版本。
		targetVersion := strings.TrimSpace(in.ToVersion)
		if targetVersion == "" {
			targetVersion = src.Version
		}
		if !versionPattern.MatchString(targetVersion) {
			return apperr.Validation("回滚目标版本号需形如 v1.4.2 或 1.4.2", nil)
		}

		// 目标镜像：用回滚目标版本重新推导（复用来源单的目标坐标与镜像仓库）。
		target := src.Target
		target.HostIDs = append([]string{}, src.Target.HostIDs...)
		// 回滚只调整镜像 tag，不回放首次创建时的 YAML。
		target.Manifest = ""
		if err := target.Validate(); err != nil {
			return apperr.Validation(err.Error(), nil)
		}
		image := releaseImage(src)
		commit := src.CommitSHA
		if targetVersion != src.Version {
			// 只认「原始成功发布单」：回滚单的镜像未必对应它自己记录的版本号，
			// 拿回滚单当历史基线会把更早的制品又套回来。
			history, err := scanRow(tx.QueryRowContext(ctx, selectRelease+
				" WHERE r.service_id=? AND r.env=? AND r.version=? AND r.status='success' AND r.dry_run=0 AND r.rollback_from='' ORDER BY r.finished_at DESC,r.id DESC LIMIT 1",
				src.ServiceID, src.Env, targetVersion))
			switch {
			case err == nil:
				image = releaseImage(history)
				commit = history.CommitSHA
			case errors.Is(err, sql.ErrNoRows):
				image = target.Image(src.ServiceKey, targetVersion)
				commit = ""
			default:
				return err
			}
		}

		now := clock.Now()
		viewID = uuid.NewString()
		defs := PipelineFor(target.Type, true)
		steps := make([]StepRow, 0, len(defs))
		for _, def := range defs {
			steps = append(steps, StepRow{
				ID:        uuid.NewString(),
				ReleaseID: viewID,
				Seq:       def.Seq,
				Name:      def.Name,
			})
		}

		var txErr error
		needPublish, txErr = s.insertReleaseTx(ctx, tx, Row{
			RollbackFrom: src.ID, RollbackToVersion: targetVersion,
			ID:              viewID,
			ServiceID:       src.ServiceID,
			Env:             src.Env,
			Version:         targetVersion,
			Branch:          src.Branch,
			CommitSHA:       commit,
			Status:          StatusApproved,
			RequestedBy:     actor.ID,
			RequestedByName: actor.Name,
			CreatedAt:       now,
			UpdatedAt:       now,
			TargetType:      target.Type,
			Target:          target,
			DryRun:          false,
			SkipBuild:       true,
			RegistryID:      src.RegistryID,
			RedeployFrom:    src.ID,
			Image:           image,
			Pipeline:        src.Pipeline,
			// 回滚沿用来源单的语言：回滚的是同一份代码的同一条流水线。
			Language:    src.Language,
			GrayWeights: encodeWeights(normalizeWeights(in.GrayWeights)),
		}, approvals.Row{
			ID:              uuid.NewString(),
			ReleaseID:       viewID,
			Status:          approvals.StatusApproved,
			RequestedBy:     actor.ID,
			RequestedByName: actor.Name,
			CreatedAt:       now,
			Seq:             1,
			Total:           1,
			LevelName:       levelName(nil, 0),
		}, steps, true, "回滚：复用历史制品，自动放行")
		if txErr != nil {
			return txErr
		}

		fromVersion, toVersion, serviceKey, envName = src.Version, targetVersion, src.ServiceKey, src.Env
		return nil
	})
	if err != nil {
		return View{}, releaseConflict(err)
	}

	s.publishAfterCommit(ctx, viewID, Event{Type: "release.updated", Status: StatusApproved}, needPublish)
	s.recordAudit(ctx, actor, "release.rollback", viewID,
		fmt.Sprintf("回滚：%s %s 从 %s 回滚到 %s", serviceKey, envName, fromVersion, toVersion))
	s.log.Info("已发起回滚", "rollbackId", viewID, "from", sourceID, "toVersion", toVersion)

	return s.Detail(ctx, viewID)
}

func releaseConflict(err error) error {
	var dbErr *mysql.MySQLError
	if errors.As(err, &dbErr) && dbErr.Number == 1062 && strings.Contains(dbErr.Message, "uk_release_active") {
		return apperr.Conflict("该服务在此环境已有活动发布")
	}
	return err
}

func isRollback(rollbackFrom string) bool {
	return strings.TrimSpace(rollbackFrom) != ""
}

// Cancel 取消发布单。
//
// 两种语义：
//   - 待审批阶段：直接撤回，审批单同步置为 rejected（避免留下无人处理的待办）
//   - 执行阶段：打取消标记，执行器在下一个检查点停下
func (s *Service) Cancel(ctx context.Context, releaseID string, actor identity.User) (View, error) {
	release, err := s.repo.FindByID(ctx, releaseID)
	if err != nil {
		return View{}, err
	}
	if release == nil {
		return View{}, apperr.NotFound("发布单")
	}

	switch release.Status {
	case StatusPendingApproval:
		approval, err := s.approvals.FindByRelease(ctx, releaseID)
		if err != nil {
			return View{}, err
		}
		now := clock.Now()
		err = s.db.Tx(ctx, func(tx *sql.Tx) error {
			if approval != nil {
				if err := s.lockDecision(ctx, tx, approval); err != nil {
					return err
				}
				if err := s.approvals.Decide(ctx, tx, approval.ID, approvals.StatusRejected,
					actor.ID, actor.Name, "提交人撤回"); err != nil {
					return err
				}
			}
			status := StatusCancelled
			reason := "提交人撤回"
			return s.repo.UpdateInTx(ctx, tx, releaseID, Patch{
				Status:        &status,
				FailureReason: &reason,
				FinishedAt:    &now,
			})
		})
		if err != nil {
			return View{}, err
		}
		s.recordAudit(ctx, actor, "release.cancel", releaseID, "提交人撤回发布单")
		s.events.Publish(ctx, releaseID, Event{Type: "release.finished", ReleaseID: releaseID, Status: StatusCancelled})

	case StatusDeploying, StatusApproved, StatusRollingBack:
		affected, err := s.jobs.RequestCancel(ctx, jobs.KindRelease, releaseID)
		if err != nil {
			return View{}, err
		}
		if affected == 0 {
			return View{}, apperr.StateInvalid("该发布单没有可取消的进行中任务")
		}
		// 立即把发布单落成 cancelled：执行器收到取消后还要等构建/部署的当前步骤退出，
		// 那段时间里如果状态仍是 deploying，界面就会一直显示「发布中」。
		// 这里先改状态并跳过未完成的步骤，执行器随后的收尾不会再覆盖终态。
		now := clock.Now()
		cancelled := StatusCancelled
		reason := "执行中取消"
		if err := s.repo.Update(ctx, releaseID, Patch{
			Status: &cancelled, FailureReason: &reason, FinishedAt: &now,
		}); err != nil {
			return View{}, err
		}
		if steps, stepErr := s.repo.ListSteps(ctx, releaseID); stepErr == nil {
			for _, step := range steps {
				if step.Status != StepRunning && step.Status != StepPending {
					continue
				}
				detail := strings.TrimSpace(step.Detail)
				if step.Status == StepRunning {
					detail = strings.TrimSpace(detail + "\n== 已取消：等待执行器退出")
				}
				_ = s.repo.UpdateStep(ctx, step.ID, StepPatch{
					Status: ptr(StepSkipped), Detail: &detail, FinishedAt: &now,
				})
			}
		}
		s.recordAudit(ctx, actor, "release.cancel", releaseID, "执行中取消")
		s.events.Publish(ctx, releaseID, Event{Type: "release.finished", ReleaseID: releaseID, Status: StatusCancelled})

	default:
		return View{}, apperr.StateInvalid("当前状态 " + release.Status + " 不可取消")
	}

	return s.Detail(ctx, releaseID)
}

func (s *Service) lockDecision(ctx context.Context, tx *sql.Tx, expected *approvals.Row) error {
	var status, releaseStatus string
	var seq int
	err := tx.QueryRowContext(ctx, "SELECT a.status,a.seq,r.status FROM approvals a JOIN releases r ON r.id=a.release_id WHERE a.id=? FOR UPDATE", expected.ID).Scan(&status, &seq, &releaseStatus)
	if err != nil {
		return err
	}
	if status != approvals.StatusPending || releaseStatus != StatusPendingApproval || seq != expected.Seq {
		return apperr.Conflict("审批状态已变化，请刷新")
	}
	return nil
}

// loadDecision 做审批前的公共校验：审批单与发布单都必须处于可决策状态。
func (s *Service) loadDecision(ctx context.Context, approvalID string) (*approvals.Row, *Row, error) {
	approval, err := s.approvals.FindByID(ctx, approvalID)
	if err != nil {
		return nil, nil, err
	}
	if approval == nil {
		return nil, nil, apperr.NotFound("审批单")
	}
	if approval.Status != approvals.StatusPending {
		return nil, nil, apperr.StateInvalid("审批单已是 " + approval.Status + " 状态")
	}

	release, err := s.repo.FindByID(ctx, approval.ReleaseID)
	if err != nil {
		return nil, nil, err
	}
	if release == nil {
		return nil, nil, apperr.NotFound("发布单")
	}
	if release.Status != StatusPendingApproval {
		return nil, nil, apperr.StateInvalid("发布单当前状态为 " + release.Status)
	}
	return approval, release, nil
}

// releaseImage 返回发布单实际使用的镜像：优先行内快照，
// 历史数据没有这一列时按 target + version 现算，保证老单仍有可读的镜像地址。
func releaseImage(row Row) string {
	if image := strings.TrimSpace(row.Image); image != "" {
		return image
	}
	return row.Target.Image(row.ServiceKey, row.Version)
}

func (s *Service) toView(ctx context.Context, row Row, includeSteps bool) View {
	steps := []StepView{}
	if includeSteps {
		if list, err := s.repo.ListSteps(ctx, row.ID); err == nil {
			for _, step := range list {
				steps = append(steps, StepView{
					ID:         step.ID,
					Seq:        step.Seq,
					Name:       step.Name,
					Status:     step.Status,
					Detail:     step.Detail,
					StartedAt:  nullable(step.StartedAt),
					FinishedAt: nullable(step.FinishedAt),
				})
			}
		}
	}

	// 会签进度：从审批单读当前级次（详情页需要展示「第几级/共几级」）。
	var approval *approvals.Row
	if found, err := s.approvals.FindByRelease(ctx, row.ID); err == nil {
		approval = found
	}
	return s.buildView(row, steps, approval)
}

func (s *Service) buildView(row Row, steps []StepView, approval *approvals.Row) View {
	if steps == nil {
		steps = []StepView{}
	}
	view := View{
		TargetType:        row.TargetType,
		Target:            row.Target,
		DryRun:            row.DryRun,
		SkipBuild:         row.SkipBuild,
		RegistryID:        row.RegistryID,
		RedeployFrom:      row.RedeployFrom,
		Image:             releaseImage(row),
		Pipeline:          row.Pipeline,
		ID:                row.ID,
		ServiceID:         row.ServiceID,
		ServiceName:       row.ServiceName,
		ServiceKey:        row.ServiceKey,
		JenkinsJob:        row.JenkinsJob,
		Env:               row.Env,
		Version:           row.Version,
		Branch:            row.Branch,
		CommitSHA:         row.CommitSHA,
		Status:            row.Status,
		RequestedBy:       row.RequestedBy,
		RequestedByName:   row.RequestedByName,
		ApprovedByName:    nullable(row.ApprovedByName),
		ApprovedAt:        nullable(row.ApprovedAt),
		RejectReason:      nullable(row.RejectReason),
		FailureReason:     nullable(row.FailureReason),
		StartedAt:         nullable(row.StartedAt),
		FinishedAt:        nullable(row.FinishedAt),
		CreatedAt:         row.CreatedAt,
		UpdatedAt:         row.UpdatedAt,
		Steps:             steps,
		Running:           row.Status == StatusDeploying || row.Status == StatusApproved || row.Status == StatusRollingBack,
		ApprovalChain:     decodeChain(row.ApprovalChain),
		GrayWeights:       decodeWeights(row.GrayWeights),
		RollbackFrom:      row.RollbackFrom,
		RollbackToVersion: row.RollbackToVersion,
	}
	// 会签进度：由调用方一次取回（列表批量查、详情单条查）。
	if approval != nil {
		view.ApprovalSeq = approval.Seq
		view.ApprovalTotal = approval.Total
		view.ApprovalLevel = approval.LevelName
		if view.ApprovalLevel == "" && len(view.ApprovalChain) > 0 && approval.Seq <= len(view.ApprovalChain) {
			view.ApprovalLevel = view.ApprovalChain[approval.Seq-1]
		}
	}
	if view.ApprovalSeq == 0 {
		view.ApprovalSeq = 1
	}
	if view.ApprovalTotal == 0 {
		view.ApprovalTotal = 1
	}
	if row.HasBuildNo {
		buildNo := row.JenkinsBuildNo
		view.JenkinsBuildNo = &buildNo
	}
	return view
}

func (s *Service) recordAudit(ctx context.Context, actor identity.User, action, targetID, detail string) {
	err := s.audit.Record(ctx, audit.Entry{
		ActorID:    actor.ID,
		ActorName:  actor.Name,
		Action:     action,
		TargetType: "release",
		TargetID:   targetID,
		Detail:     detail,
	})
	if err != nil {
		// 审计写失败不回滚主流程：操作已经生效了，回滚只会让数据更难解释。
		s.log.Error("写审计失败", "action", action, "targetId", targetID, "error", err)
	}
}

func commentSuffix(comment string) string {
	if comment == "" {
		return ""
	}
	return "：" + comment
}

func encodeChain(chain []string) string {
	if len(chain) == 0 {
		return ""
	}
	raw, err := json.Marshal(chain)
	if err != nil {
		return ""
	}
	return string(raw)
}

func decodeChain(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" || raw == "null" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func encodeWeights(weights []int) string {
	if len(weights) == 0 {
		return ""
	}
	raw, err := json.Marshal(weights)
	if err != nil {
		return ""
	}
	return string(raw)
}

func decodeWeights(raw string) []int {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" || raw == "null" {
		return nil
	}
	var out []int
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

// normalizeWeights 清洗灰度序列：去掉 0 与重复、按升序排列、补上 100 收尾。
// 返回空切片表示「不灰度」。非法值（<=0 或 >100）会被剔除。
func normalizeWeights(weights []int) []int {
	if len(weights) == 0 {
		return nil
	}
	seen := map[int]bool{}
	out := make([]int, 0, len(weights)+1)
	for _, w := range weights {
		if w <= 0 || w > 100 || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	if len(out) == 0 {
		return nil
	}
	// 升序排列保证灰度只能「逐渐放量」，不能先 100% 再缩回 10%。
	sortInts(out)
	// 没有 100 收尾时补上，保证灰度最终能全量接管流量。
	if out[len(out)-1] != 100 {
		out = append(out, 100)
	}
	return out
}

func sortInts(a []int) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// normalizeChain 清洗会签链：去掉空白级名，去重。
// 返回 nil 表示退化为单级审批。
func normalizeChain(chain []string) []string {
	if len(chain) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(chain))
	for _, name := range chain {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// levelName 返回会签链第 seq（0-based）级的名称；链为空时返回空串。
func levelName(chain []string, seq int) string {
	if seq < 0 || seq >= len(chain) {
		return ""
	}
	return chain[seq]
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

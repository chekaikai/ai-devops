package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/pipeline/dsl"
	"github.com/pcxx/ops-platform/internal/pipeline/engine"
	"github.com/pcxx/ops-platform/internal/pipeline/events"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

// SourceReader 读取服务代码仓库里的流水线文件（由 catalog 模块实现）。
type SourceReader interface {
	ReadFile(ctx context.Context, serviceID, branch, path string) (content []byte, commit string, err error)
	// DefaultBranch 返回服务配置的默认分支，用于绑定仓库时分支留空的场景。
	DefaultBranch(ctx context.Context, serviceID string) (string, error)
}

// varPattern 与 GitHub Actions / GitLab CI 的变量命名保持一致，
// 同时保证它出现在条件表达式 `vars.KEY` 里不会产生歧义。
var varPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// Service 是流水线的应用服务：校验、事务编排、审计。
// 调度与执行细节全部在 engine 包里，这里不碰 DAG。
type Service struct {
	repo          *Repository
	jobs          *jobs.Repository
	plugins       *plugins.Manager
	audit         *audit.Repository
	log           *slog.Logger
	source        SourceReader
	modelProvider ModelProvider
}

func NewService(repo *Repository, jobsRepo *jobs.Repository, manager *plugins.Manager, auditRepo *audit.Repository, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{repo: repo, jobs: jobsRepo, plugins: manager, audit: auditRepo, log: log}
}

// SetSourceReader 注入代码仓库读取器（装配阶段调用，单测可以留空）。
func (s *Service) SetSourceReader(reader SourceReader) { s.source = reader }

// SetModelProvider 注入大模型配置解析器（用于失败日志 AI 根因诊断）。
func (s *Service) SetModelProvider(p ModelProvider) { s.modelProvider = p }

// PipelineInput 是创建 / 更新流水线的入参。
// YAML 非空时优先使用 YAML 解析出的定义（可视化表单仍走 Definition）。
type PipelineInput struct {
	Name        string
	Description string
	Enabled     *bool
	Definition  model.Definition
	YAML        string
	Source      *SourceInput
	Note        string
}

// SourceInput 是流水线仓库绑定（sourceType=git）的配置。
// Commit 只由服务端在读仓库时回填，不接受外部指定。
type SourceInput struct {
	ServiceID string `json:"serviceId"`
	Branch    string `json:"branch"`
	Path      string `json:"path"`
	Commit    string `json:"-"`
}

// ImportInput 是「从 Git 仓库导入流水线」的入参。
type ImportInput struct {
	Name        string
	Description string
	Enabled     *bool
	ServiceID   string
	Branch      string
	Path        string
	Note        string
}

// RunInput 是触发一次执行的入参。
type RunInput struct {
	delivery    *gitlabDelivery
	gitDelivery *gitDelivery
	Version     int
	Variables   map[string]string
	Trigger     string
}

// Detail 是流水线详情：头信息 + 最新配置 + 版本列表 + 变量（密钥已掩码）。
type Detail struct {
	model.Pipeline
	Definition   model.Definition `json:"definition"`
	YAML         string           `json:"yaml"`
	Versions     []VersionInfo    `json:"versions"`
	Variables    []model.Variable `json:"variables"`
	WebhookPath  string           `json:"webhookPath,omitempty"`
	WebhookToken string           `json:"webhookToken,omitempty"`
}

func (s *Service) List(ctx context.Context) ([]model.Pipeline, error) {
	return s.repo.ListPipelines(ctx)
}

func (s *Service) Get(ctx context.Context, id string) (*Detail, error) {
	p, def, _, err := s.repo.LatestDefinition(ctx, id)
	if err != nil {
		return nil, err
	}
	versions, err := s.repo.ListVersions(ctx, id)
	if err != nil {
		return nil, err
	}
	vars, err := s.repo.ListVariables(ctx, id)
	if err != nil {
		return nil, err
	}
	detail := &Detail{Pipeline: *p, Definition: *def, Versions: versions, Variables: vars}
	if raw, err := s.repo.VersionYAML(ctx, id, p.LatestVersion); err == nil && strings.TrimSpace(raw) != "" {
		detail.YAML = raw
	} else if rendered, err := dsl.Render(*def); err == nil {
		detail.YAML = rendered
	}
	if p.SourceType == model.SourceGit {
		detail.WebhookPath = "/api/v1/webhooks/git/" + p.ID
		detail.WebhookToken = p.WebhookToken
	}
	return detail, nil
}

// Create 创建流水线并写入 v1。
func (s *Service) Create(ctx context.Context, in PipelineInput, actor identity.User) (*Detail, error) {
	name, description, def, sourceYAML, err := s.validateInput(ctx, in)
	if err != nil {
		return nil, err
	}
	now := clock.Now()
	p := &model.Pipeline{
		ID:            uuid.NewString(),
		Name:          name,
		Description:   description,
		Enabled:       in.Enabled == nil || *in.Enabled,
		CreatedAt:     now,
		UpdatedAt:     now,
		LatestVersion: 1,
		SourceType:    model.SourceInline,
	}
	if in.Source != nil {
		if err := applySource(p, in.Source); err != nil {
			return nil, err
		}
	}
	if err := s.repo.CreatePipeline(ctx, p, def, in.Note, actorName(actor), sourceYAML); err != nil {
		return nil, err
	}
	s.record(ctx, actor, "pipeline.create", p.ID, "创建流水线 "+p.Name)
	return s.Get(ctx, p.ID)
}

// Update 追加一个新版本。每次都产生版本快照，历史执行永远可回放。
func (s *Service) Update(ctx context.Context, id string, in PipelineInput, actor identity.User) (*Detail, error) {
	current, err := s.repo.GetPipeline(ctx, id)
	if err != nil {
		return nil, err
	}
	name, description, def, sourceYAML, err := s.validateInput(ctx, in)
	if err != nil {
		return nil, err
	}
	version, _, err := s.repo.AddVersion(ctx, id, def, in.Note, actorName(actor), name, description, in.Enabled, sourceYAML)
	if err != nil {
		return nil, err
	}
	if in.Source != nil {
		updated := *current
		if err := applySource(&updated, in.Source); err != nil {
			return nil, err
		}
		if err := s.repo.UpdateSource(ctx, id, &updated); err != nil {
			return nil, err
		}
	}
	s.record(ctx, actor, "pipeline.update", id, fmt.Sprintf("更新流水线 %s 到 v%d", name, version))
	return s.Get(ctx, id)
}

func (s *Service) Delete(ctx context.Context, id string, actor identity.User) error {
	p, err := s.repo.GetPipeline(ctx, id)
	if err != nil {
		return err
	}
	active, err := s.repo.ActiveExecutions(ctx, id)
	if err != nil {
		return err
	}
	if active > 0 {
		return apperr.Conflict("仍有执行中的流水线，请先取消或等待结束")
	}
	if err := s.repo.DeletePipeline(ctx, id); err != nil {
		return err
	}
	s.record(ctx, actor, "pipeline.delete", id, "删除流水线 "+p.Name+"（含历史执行）")
	return nil
}

// SetVariables 全量覆盖变量。密钥值只在写入时出现在请求体里，之后接口只返回掩码。
func (s *Service) SetVariables(ctx context.Context, id string, vars []model.Variable, actor identity.User) ([]model.Variable, error) {
	if _, err := s.repo.GetPipeline(ctx, id); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(vars))
	total := 0
	cleaned := make([]model.Variable, 0, len(vars))
	for _, v := range vars {
		key := strings.TrimSpace(v.Key)
		if !varPattern.MatchString(key) {
			return nil, apperr.Validation(fmt.Sprintf("变量名 %q 不合法（字母或下划线开头，只含字母数字下划线）", v.Key), nil)
		}
		if seen[key] {
			return nil, apperr.Validation("变量名重复："+key, nil)
		}
		seen[key] = true
		if len(v.Value) > 4096 {
			return nil, apperr.Validation("变量 "+key+" 的值不能超过 4096 个字符", nil)
		}
		total += len(key) + len(v.Value)
		cleaned = append(cleaned, model.Variable{Key: key, Value: v.Value, Secret: v.Secret})
	}
	if total > 64*1024 {
		return nil, apperr.Validation("变量总大小超过 64KB 上限", nil)
	}
	if err := s.repo.SaveVariables(ctx, id, cleaned); err != nil {
		return nil, err
	}
	s.record(ctx, actor, "pipeline.variables", id, fmt.Sprintf("更新 %d 个变量", len(cleaned)))
	return s.repo.ListVariables(ctx, id)
}

// Run 用指定版本（默认最新）创建一次执行，并把任务投进队列。
func (s *Service) Run(ctx context.Context, id string, in RunInput, actor identity.User) (*model.Execution, error) {
	p, err := s.repo.GetPipeline(ctx, id)
	if err != nil {
		return nil, err
	}
	if !p.Enabled {
		return nil, apperr.StateInvalid("流水线已停用，请先启用")
	}

	version := in.Version
	if version == 0 {
		version = p.LatestVersion
	}
	def, versionID, err := s.repo.VersionDefinition(ctx, id, version)
	if err != nil {
		return nil, err
	}
	if _, err := s.checkDefinition(*def); err != nil {
		return nil, err
	}

	if len(in.Variables) > 100 {
		return nil, apperr.Validation("单次执行的变量不能超过 100 个", nil)
	}
	_, secretKeys, err := s.repo.LoadVariables(ctx, id)
	if err != nil {
		return nil, err
	}
	overrides := make(map[string]string, len(in.Variables))
	for key, value := range in.Variables {
		key = strings.TrimSpace(key)
		if !varPattern.MatchString(key) {
			return nil, apperr.Validation("变量名 "+key+" 不合法", nil)
		}
		if secretKeys[key] {
			// 密钥不落执行快照：需要改值请到变量配置里更新，或者后续用密钥插件。
			return nil, apperr.Validation("变量 "+key+" 是密钥变量，不能在单次执行里覆盖", nil)
		}
		if len(value) > 4096 {
			return nil, apperr.Validation("变量 "+key+" 的值不能超过 4096 个字符", nil)
		}
		overrides[key] = value
	}

	trigger := strings.TrimSpace(in.Trigger)
	if trigger == "" {
		trigger = "manual"
	}
	if len(trigger) > 32 {
		trigger = trigger[:32]
	}

	ex := &model.Execution{
		ID:           uuid.NewString(),
		PipelineID:   p.ID,
		PipelineName: p.Name,
		VersionID:    versionID,
		Version:      def.Version,
		Status:       model.StatusQueued,
		Trigger:      trigger,
		Actor:        actorName(actor), RequesterID: actor.ID,
		Variables: overrides,
		Snapshot:  *def,
		CreatedAt: clock.Now(),
	}
	if err := s.repo.CreateExecution(ctx, ex, func(ctx context.Context, tx *sql.Tx) error {
		if d := in.delivery; d != nil {
			if _, err := tx.ExecContext(ctx, "INSERT INTO pipeline_gitlab_deliveries (project_id,delivery_id,execution_id,event_kind,git_ref,commit_sha,created_at) VALUES (?,?,?,?,?,?,?)", d.project, d.id, ex.ID, d.kind, d.ref, d.commit, ex.CreatedAt); err != nil {
				return err
			}
		}
		if d := in.gitDelivery; d != nil {
			if _, err := tx.ExecContext(ctx, "INSERT INTO pipeline_git_deliveries (pipeline_id,commit_sha,branch,execution_id,created_at) VALUES (?,?,?,?,?)", ex.PipelineID, d.commit, d.branch, ex.ID, ex.CreatedAt); err != nil {
				return err
			}
		}

		_, err := s.jobs.EnqueueTx(ctx, tx, jobs.KindPipeline, ex.ID)
		return err
	}); err != nil {
		return nil, err
	}
	s.record(ctx, actor, "pipeline.run", ex.ID, fmt.Sprintf("触发流水线 %s v%d", p.Name, ex.Version))
	return ex, nil
}

// Retry 用同一条执行的配置与变量重新跑一次，而不是复用旧执行记录：
// 旧记录是历史事实（失败时间、日志、制品），不能被覆盖。
func (s *Service) Retry(ctx context.Context, executionID string, actor identity.User) (*model.Execution, error) {
	old, err := s.repo.LoadExecution(ctx, executionID)
	if err != nil {
		return nil, err
	}
	if old.Trigger == "rollback" {
		return nil, apperr.StateInvalid("请从原部署记录重新发起回滚")
	}
	if !old.Status.Terminal() {
		return nil, apperr.StateInvalid("执行尚未结束，不能重试")
	}
	p, err := s.repo.GetPipeline(ctx, old.PipelineID)
	if err != nil {
		return nil, err
	}
	def, versionID, err := s.repo.VersionDefinition(ctx, old.PipelineID, old.Version)
	if err != nil {
		return nil, err
	}
	if _, err := s.checkDefinition(*def); err != nil {
		return nil, err
	}
	ex := &model.Execution{
		ID:           uuid.NewString(),
		PipelineID:   p.ID,
		PipelineName: p.Name,
		VersionID:    versionID,
		Version:      def.Version,
		Status:       model.StatusQueued,
		Trigger:      "retry",
		Actor:        actorName(actor), RequesterID: actor.ID,
		Variables: old.Variables,
		Snapshot:  *def,
		CreatedAt: clock.Now(),
	}
	if err := s.repo.CreateExecution(ctx, ex, func(ctx context.Context, tx *sql.Tx) error {
		_, err := s.jobs.EnqueueTx(ctx, tx, jobs.KindPipeline, ex.ID)
		return err
	}); err != nil {
		return nil, err
	}
	s.record(ctx, actor, "pipeline.retry", ex.ID, "重试执行 "+executionID)
	return ex, nil
}

// Cancel 请求取消。
//
// 两步缺一不可：
//  1. 落取消标记并同步收敛执行状态为 canceled；
//  2. 通知任务队列停下在途任务。
//
// 为什么不能只依赖引擎在调度点读标记（历史 bug）：
//   - queued/pending：任务还在队列里，dispatcher 领取后发现取消标记会直接
//     MarkCancelled 短路，根本不会调用 handler，引擎没有机会读标记；
//   - waiting_approval：审批等待时没有活动任务，引擎也不会被调度。
//
// 这两种情况下标记无人消费，执行会永久卡在非终态。因此这里必须主动收敛，
// 与引擎自己的取消路径幂等（双方对已终态都不再改写）。
func (s *Service) Cancel(ctx context.Context, executionID string, actor identity.User) error {
	ex, err := s.repo.LoadExecution(ctx, executionID)
	if err != nil {
		return err
	}
	if ex.Status.Terminal() {
		return apperr.StateInvalid("执行已结束")
	}

	// 标记 + 收敛必须在同一个服务调用里完成：先收敛状态，再通知队列。
	// repo.CancelExecution 落 cancel_requested 标记与事件；engine.CancelExecution
	// 把执行/步骤/阶段收敛为终态。顺序保证即使队列通知失败，状态也不会悬空。
	if err := s.repo.CancelExecution(ctx, executionID); err != nil {
		return err
	}
	if _, err := engine.CancelExecution(ctx, s.repo, executionID); err != nil {
		return err
	}
	if _, err := s.jobs.RequestCancel(ctx, jobs.KindPipeline, executionID); err != nil {
		// 队列通知失败时状态已收敛，在途任务下一轮仍会读到取消标记停下。
		s.log.Warn("通知任务队列取消失败，执行状态已收敛；在途任务会在下一个调度点停下",
			"execution", executionID, "error", err)
	}
	s.record(ctx, actor, "pipeline.cancel", executionID, "取消执行")
	return nil
}

// ApprovalView 是审批中心里的一条流水线审批记录。
type ApprovalView struct {
	ID              string `json:"id"`
	ExecutionID     string `json:"executionId"`
	PipelineID      string `json:"pipelineId"`
	PipelineName    string `json:"pipelineName"`
	ExecutionStatus string `json:"executionStatus"`
	StepKey         string `json:"stepKey"`
	StepName        string `json:"stepName"`
	Status          string `json:"status"`
	RequestedAt     string `json:"requestedAt"`
	DecidedAt       string `json:"decidedAt"`
	DecidedBy       string `json:"decidedBy"`
	Comment         string `json:"comment"`
}

// ApprovalListResult 供审批中心一次拿到列表与待办数。
type ApprovalListResult struct {
	Items        []ApprovalView `json:"items"`
	PendingCount int            `json:"pendingCount"`
}

// ListApprovals 汇总全部流水线的审批记录，让审批不再散落在各个执行详情里。
func (s *Service) ListApprovals(ctx context.Context, status string) (ApprovalListResult, error) {
	status = strings.TrimSpace(status)
	switch status {
	case "", model.ApprovalPending, model.ApprovalApproved, model.ApprovalRejected:
	default:
		return ApprovalListResult{}, apperr.Validation("status 只能是 pending / approved / rejected", nil)
	}
	rows, err := s.repo.ListApprovalItems(ctx, status)
	if err != nil {
		return ApprovalListResult{}, err
	}
	pending, err := s.repo.CountPendingApprovals(ctx)
	if err != nil {
		return ApprovalListResult{}, err
	}
	items := make([]ApprovalView, 0, len(rows))
	for _, row := range rows {
		items = append(items, ApprovalView{
			ID: row.ID, ExecutionID: row.ExecutionID, PipelineID: row.PipelineID,
			PipelineName: row.PipelineName, ExecutionStatus: row.ExecutionStatus,
			StepKey: row.StepKey, StepName: row.StepName, Status: row.Status,
			RequestedAt: row.RequestedAt, DecidedAt: row.DecidedAt,
			DecidedBy: row.DecidedBy, Comment: row.Comment,
		})
	}
	return ApprovalListResult{Items: items, PendingCount: pending}, nil
}

// Approve 通过审批并重新投递执行任务。
func (s *Service) Approve(ctx context.Context, executionID, stepKey string, actor identity.User, comment string) error {
	if len([]rune(comment)) > 1024 {
		return apperr.Validation("审批备注不能超过 1024 个字符", nil)
	}
	if err := s.repo.DecideApproval(ctx, executionID, stepKey, model.ApprovalApproved, actor, comment,
		func(ctx context.Context, tx *sql.Tx) error {
			_, err := s.jobs.EnqueueTx(ctx, tx, jobs.KindPipeline, executionID)
			return err
		}); err != nil {
		return err
	}
	s.record(ctx, actor, "pipeline.approve", executionID, "审批通过步骤 "+stepKey)
	return nil
}

// Reject 驳回审批。必须写原因：驳回是给人看的，没有原因等于没通知。
func (s *Service) Reject(ctx context.Context, executionID, stepKey string, actor identity.User, comment string) error {
	comment = strings.TrimSpace(comment)
	if len([]rune(comment)) < 2 {
		return apperr.Validation("驳回必须填写原因", nil)
	}
	if len([]rune(comment)) > 1024 {
		return apperr.Validation("驳回原因不能超过 1024 个字符", nil)
	}
	if err := s.repo.DecideApproval(ctx, executionID, stepKey, model.ApprovalRejected, actor, comment, nil); err != nil {
		return err
	}
	s.record(ctx, actor, "pipeline.reject", executionID, "驳回步骤 "+stepKey)
	return nil
}

func (s *Service) Execution(ctx context.Context, executionID string) (*model.ExecutionDetail, error) {
	ex, err := s.repo.LoadExecution(ctx, executionID)
	if err != nil {
		return nil, err
	}
	stages, err := s.repo.LoadStages(ctx, executionID)
	if err != nil {
		return nil, err
	}
	steps, err := s.repo.LoadSteps(ctx, executionID)
	if err != nil {
		return nil, err
	}
	stepList := make([]model.StepExecution, 0, len(steps))
	for _, stage := range ex.Snapshot.Stages {
		for _, step := range stage.Steps {
			if st, ok := steps[step.Key]; ok {
				stepList = append(stepList, *st)
			}
		}
	}
	approvals, err := s.repo.ListApprovals(ctx, executionID)
	if err != nil {
		return nil, err
	}
	artifacts, err := s.repo.ListArtifacts(ctx, executionID)
	if err != nil {
		return nil, err
	}
	stageList := make([]model.StageExecution, 0, len(stages))
	for _, st := range stages {
		stageList = append(stageList, *st)
	}
	return &model.ExecutionDetail{
		Execution: *ex,
		Stages:    stageList,
		Steps:     stepList,
		Approvals: approvals,
		Artifacts: artifacts,
	}, nil
}

func (s *Service) Executions(ctx context.Context, pipelineID string, limit int) ([]model.Execution, error) {
	return s.repo.ListExecutions(ctx, pipelineID, limit)
}

// VersionDefinition 返回指定版本的配置，供「对比版本 / 按旧版重跑」使用。
func (s *Service) VersionDefinition(ctx context.Context, pipelineID string, version int) (*model.Definition, string, error) {
	if _, err := s.repo.GetPipeline(ctx, pipelineID); err != nil {
		return nil, "", err
	}
	return s.repo.VersionDefinition(ctx, pipelineID, version)
}

// VersionYAML 返回指定版本保存的 YAML，缺失时按定义重新渲染。
func (s *Service) VersionYAML(ctx context.Context, pipelineID string, version int) (string, error) {
	def, _, err := s.VersionDefinition(ctx, pipelineID, version)
	if err != nil {
		return "", err
	}
	if raw, err := s.repo.VersionYAML(ctx, pipelineID, version); err == nil && strings.TrimSpace(raw) != "" {
		return raw, nil
	}
	return dsl.Render(*def)
}

func (s *Service) Events(ctx context.Context, executionID string, after int64, limit int) ([]events.Event, error) {
	if _, err := s.repo.LoadExecution(ctx, executionID); err != nil {
		return nil, err
	}
	return s.repo.Publisher().Since(ctx, executionID, after, limit)
}

func (s *Service) Stream(ctx context.Context, executionID string, lastID int64, w http.ResponseWriter) error {
	if _, err := s.repo.LoadExecution(ctx, executionID); err != nil {
		return err
	}
	return s.repo.Publisher().Stream(ctx, w, executionID, lastID)
}

func (s *Service) PluginList() []plugins.Metadata {
	if s.plugins == nil {
		return nil
	}
	return s.plugins.List()
}

// ── 校验与审计 ──────────────────────────────────────────────

func (s *Service) validateInput(ctx context.Context, in PipelineInput) (name, description string, def model.Definition, sourceYAML string, err error) {
	name = strings.TrimSpace(in.Name)
	description = strings.TrimSpace(in.Description)
	if len([]rune(in.Note)) > 512 {
		err = apperr.Validation("版本说明不能超过 512 个字符", nil)
		return
	}

	if strings.TrimSpace(in.YAML) != "" {
		result, parseErr := s.ParseYAML(in.YAML)
		if parseErr != nil {
			err = parseErr
			return
		}
		def = result.Definition
		sourceYAML = in.YAML
		if name == "" {
			name = result.Name
		}
		if description == "" && result.Description != "" {
			description = result.Description
		}
	} else {
		validated, checkErr := s.checkDefinition(in.Definition)
		if checkErr != nil {
			err = checkErr
			return
		}
		def = validated
	}
	if err = model.ValidateName(name); err != nil {
		err = apperr.Validation(err.Error(), nil)
		return
	}
	if len([]rune(description)) > 1024 {
		err = apperr.Validation("描述不能超过 1024 个字符", nil)
		return
	}
	if strings.TrimSpace(sourceYAML) == "" {
		if rendered, renderErr := dsl.Render(def); renderErr == nil {
			sourceYAML = rendered
		}
	}
	return name, description, def, sourceYAML, nil
}

// checkDefinition 做结构校验 + 插件存在性校验。
//
// 插件是否存在放在「保存时」而不是「运行时」检查：让用户在编辑页面就看到
// 「这个插件没装」，而不是等执行到一半才失败。
func (s *Service) checkDefinition(def model.Definition) (model.Definition, error) {
	if err := engine.Validate(def); err != nil {
		var ve *engine.ValidationError
		if errors.As(err, &ve) {
			return def, apperr.Validation(ve.Error(), ve.Problems)
		}
		return def, apperr.Validation(err.Error(), nil)
	}
	var badVars []string
	for key, value := range def.Variables {
		if !varPattern.MatchString(key) {
			badVars = append(badVars, fmt.Sprintf("变量名 %q 不合法（字母或下划线开头，只含字母数字下划线）", key))
		}
		if len(value) > 4096 {
			badVars = append(badVars, fmt.Sprintf("变量 %s 的值不能超过 4096 个字符", key))
		}
	}
	if len(badVars) > 0 {
		return def, apperr.Validation("流水线变量不合法", badVars)
	}
	if s.plugins != nil {
		var missing []string
		for _, stage := range def.Stages {
			for _, step := range stage.Steps {
				if step.Plugin == "" {
					continue
				}
				if _, err := s.plugins.Resolve(step.Plugin); err != nil {
					missing = append(missing, fmt.Sprintf("步骤 %s 引用了未注册的插件 %s", step.Key, step.Plugin))
				}
			}
		}
		if len(missing) > 0 {
			return def, apperr.Validation("流水线引用了未注册的插件", missing)
		}
	}
	return def, nil
}

func (s *Service) record(ctx context.Context, actor identity.User, action, targetID, detail string) {
	if s.audit == nil {
		return
	}
	entry := audit.Entry{
		ActorID:    actor.ID,
		ActorName:  actor.Name,
		Action:     action,
		TargetType: "pipeline",
		TargetID:   targetID,
		Detail:     detail,
		CreatedAt:  clock.Now(),
	}
	if err := s.audit.Record(ctx, entry); err != nil {
		// 审计失败不回滚主流程：流水线已经创建成功，因为审计写失败而报错
		// 只会让用户重复提交。错误留在日志里由运维补录。
		s.log.Error("写流水线审计失败", "action", action, "target", targetID, "error", err)
	}
}

func actorName(actor identity.User) string {
	if strings.TrimSpace(actor.Name) != "" {
		return actor.Name
	}
	if strings.TrimSpace(actor.Email) != "" {
		return actor.Email
	}
	return actor.ID
}

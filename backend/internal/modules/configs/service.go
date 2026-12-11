package configs

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/jobs"
	"github.com/pcxx/ops-platform/internal/modules/audit"
	"github.com/pcxx/ops-platform/internal/modules/catalog"
	"github.com/pcxx/ops-platform/internal/ports"
)

// secretPattern 用于在列表页提示「这份配置里有敏感字段」，只做提示，不做脱敏。
var secretPattern = regexp.MustCompile(`(?i)(password|passwd|secret|token|access_key|private_key)\s*[:=]`)

// DeploymentBrief 是下发记录的摘要。
type DeploymentBrief struct {
	ID           string  `json:"id"`
	Status       string  `json:"status"`
	OperatorName string  `json:"operatorName"`
	CreatedAt    string  `json:"createdAt"`
	FinishedAt   *string `json:"finishedAt,omitempty"`
	Output       string  `json:"output,omitempty"`
}

// View 是配置项的对外表示（列表用，不含正文）。
type View struct {
	ID             string           `json:"id"`
	ServiceID      string           `json:"serviceId"`
	ServiceName    string           `json:"serviceName"`
	ServiceKey     string           `json:"serviceKey"`
	Env            string           `json:"env"`
	Name           string           `json:"name"`
	Format         string           `json:"format"`
	Version        int              `json:"version"`
	UpdatedBy      string           `json:"updatedBy"`
	UpdatedAt      string           `json:"updatedAt"`
	LineCount      int              `json:"lineCount"`
	HasSecrets     bool             `json:"hasSecrets"`
	LastDeployment *DeploymentBrief `json:"lastDeployment"`
}

// Detail 是配置项详情（含正文与最近下发记录）。
type Detail struct {
	View
	Content     string            `json:"content"`
	Deployments []DeploymentBrief `json:"deployments"`
}

// CreateInput 是新建配置的入参。
type CreateInput struct {
	ServiceID string
	Env       string
	Name      string
	Format    string
	Content   string
}

// Service 是配置管理服务。
type Service struct {
	repo    *Repository
	catalog *catalog.Service
	jobs    *jobs.Repository
	bundle  ports.Bundle
	audit   *audit.Repository
	log     *slog.Logger
	// deployMode 是配置下发的实际执行模式：mock 或 real。
	// 与 bundle.Mode（Jenkins/构建的 ADAPTER_MODE）解耦，因为配置下发后端可独立切换。
	deployMode string
}

func NewService(repo *Repository, catalogSvc *catalog.Service, jobsRepo *jobs.Repository,
	bundle ports.Bundle, auditRepo *audit.Repository, log *slog.Logger) *Service {
	return &Service{repo: repo, catalog: catalogSvc, jobs: jobsRepo, bundle: bundle, audit: auditRepo, log: log, deployMode: bundle.Mode}
}

// SetDeployMode 由装配层设置配置下发的真实模式（ssh/ansible → real，mock → mock）。
func (s *Service) SetDeployMode(mode string) { s.deployMode = mode }

// AdapterMode 返回当前下发的执行模式：mock 或 real。
// 前端据此在 mock 模式下明确标注「模拟下发」，避免把假的下发结果当成真实落地。
func (s *Service) AdapterMode() string { return s.deployMode }

// List 返回配置列表。
func (s *Service) List(ctx context.Context, f Filter) ([]View, error) {
	rows, err := s.repo.List(ctx, f)
	if err != nil {
		return nil, err
	}
	latest, err := s.repo.LatestPerConfig(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]View, 0, len(rows))
	for _, row := range rows {
		var latestRow *DeploymentRow
		if item, ok := latest[row.ID]; ok {
			latestRow = &item
		}
		out = append(out, toView(row, latestRow))
	}
	return out, nil
}

// Detail 返回配置详情。
func (s *Service) Detail(ctx context.Context, id string) (Detail, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	if row == nil {
		return Detail{}, apperr.NotFound("配置项")
	}

	deployments, err := s.repo.ListDeployments(ctx, id, 10)
	if err != nil {
		return Detail{}, err
	}
	items := make([]DeploymentBrief, 0, len(deployments))
	for _, item := range deployments {
		brief := DeploymentBrief{
			ID:           item.ID,
			Status:       item.Status,
			OperatorName: item.OperatorName,
			CreatedAt:    item.CreatedAt,
			Output:       item.Output,
		}
		if item.FinishedAt != "" {
			finished := item.FinishedAt
			brief.FinishedAt = &finished
		}
		items = append(items, brief)
	}

	var latestRow *DeploymentRow
	if len(deployments) > 0 {
		latestRow = &deployments[0]
	}

	detail := Detail{
		View:        toView(*row, latestRow),
		Content:     row.Content,
		Deployments: items,
	}
	return detail, nil
}

// Create 新建配置项。
func (s *Service) Create(ctx context.Context, in CreateInput, actor identity.User) (Detail, error) {
	service, err := s.catalog.MustFind(ctx, in.ServiceID)
	if err != nil {
		return Detail{}, err
	}
	if _, err := s.catalog.FindTarget(ctx, in.ServiceID, in.Env); err != nil {
		return Detail{}, err
	}

	existing, err := s.repo.FindUnique(ctx, in.ServiceID, in.Env, in.Name)
	if err != nil {
		return Detail{}, err
	}
	if existing != nil {
		return Detail{}, apperr.Conflict("同名配置项已存在")
	}

	id := uuid.NewString()
	now := clock.Now()
	if err := s.repo.Insert(ctx, Row{
		ID:        id,
		ServiceID: in.ServiceID,
		Env:       in.Env,
		Name:      in.Name,
		Format:    in.Format,
		Content:   in.Content,
		UpdatedBy: actor.Name,
		UpdatedAt: now,
		CreatedAt: now,
	}); err != nil {
		return Detail{}, err
	}

	s.recordAudit(ctx, actor, "config.create", id, fmt.Sprintf("%s/%s/%s", service.Key, in.Env, in.Name))
	return s.Detail(ctx, id)
}

// Update 更新配置正文，版本号自增。
func (s *Service) Update(ctx context.Context, id, content string, actor identity.User) (Detail, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return Detail{}, err
	}
	if row == nil {
		return Detail{}, apperr.NotFound("配置项")
	}

	if err := s.repo.UpdateContent(ctx, id, content, actor.Name, clock.Now()); err != nil {
		return Detail{}, err
	}
	s.recordAudit(ctx, actor, "config.update", id,
		fmt.Sprintf("%s/%s/%s → v%d", row.ServiceKey, row.Env, row.Name, row.Version+1))
	return s.Detail(ctx, id)
}

// Deploy 触发下发：立即返回部署 ID，实际执行交给任务队列。
func (s *Service) Deploy(ctx context.Context, id string, actor identity.User) (string, error) {
	config, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return "", err
	}
	if config == nil {
		return "", apperr.NotFound("配置项")
	}

	target, err := s.catalog.FindTarget(ctx, config.ServiceID, config.Env)
	if err != nil {
		return "", err
	}

	inFlight, err := s.repo.HasInFlight(ctx, id)
	if err != nil {
		return "", err
	}
	if inFlight {
		return "", apperr.StateInvalid("该配置已有进行中的下发任务，请稍后再试")
	}

	deploymentID := uuid.NewString()
	if err := s.repo.InsertDeployment(ctx, DeploymentRow{
		ID:           deploymentID,
		ConfigID:     id,
		ServiceID:    config.ServiceID,
		Env:          config.Env,
		Status:       "queued",
		TargetGroup:  target.AnsibleGroup,
		OperatorID:   actor.ID,
		OperatorName: actor.Name,
		CreatedAt:    clock.Now(),
	}); err != nil {
		return "", err
	}

	if _, err := s.jobs.Enqueue(ctx, jobs.KindConfigDeploy, deploymentID); err != nil {
		return "", err
	}

	s.recordAudit(ctx, actor, "config.deploy", id,
		fmt.Sprintf("%s/%s/%s v%d → %s", config.ServiceKey, config.Env, config.Name, config.Version, target.AnsibleGroup))
	s.log.Info("配置下发已入队", "deploymentId", deploymentID, "configId", id)
	return deploymentID, nil
}

// DeploymentDetail 返回下发记录，供详情页与 SSE 流使用。
func (s *Service) DeploymentDetail(ctx context.Context, id string) (DeploymentBrief, error) {
	row, err := s.repo.FindDeployment(ctx, id)
	if err != nil {
		return DeploymentBrief{}, err
	}
	if row == nil {
		return DeploymentBrief{}, apperr.NotFound("下发记录")
	}
	brief := DeploymentBrief{
		ID:           row.ID,
		Status:       row.Status,
		OperatorName: row.OperatorName,
		CreatedAt:    row.CreatedAt,
		Output:       row.Output,
	}
	if row.FinishedAt != "" {
		finished := row.FinishedAt
		brief.FinishedAt = &finished
	}
	return brief, nil
}

// DeploymentExists 判断下发记录是否存在，供 SSE 建流前做 404 检查。
func (s *Service) DeploymentExists(ctx context.Context, id string) (bool, error) {
	return s.repo.DeploymentExists(ctx, id)
}

// DeploymentOutputFrom 供 SSE 增量拉取日志：offset 是已发送的字符数。
func (s *Service) DeploymentOutputFrom(ctx context.Context, id string, offset int) (string, string, bool, error) {
	return s.repo.DeploymentOutputFrom(ctx, id, offset)
}

func (s *Service) recordAudit(ctx context.Context, actor identity.User, action, targetID, detail string) {
	err := s.audit.Record(ctx, audit.Entry{
		ActorID:    actor.ID,
		ActorName:  actor.Name,
		Action:     action,
		TargetType: "config",
		TargetID:   targetID,
		Detail:     detail,
	})
	if err != nil {
		s.log.Error("写审计失败", "action", action, "targetId", targetID, "error", err)
	}
}

func toView(row Row, latest *DeploymentRow) View {
	view := View{
		ID:          row.ID,
		ServiceID:   row.ServiceID,
		ServiceName: row.ServiceName,
		ServiceKey:  row.ServiceKey,
		Env:         row.Env,
		Name:        row.Name,
		Format:      row.Format,
		Version:     row.Version,
		UpdatedBy:   row.UpdatedBy,
		UpdatedAt:   row.UpdatedAt,
		LineCount:   len(strings.Split(row.Content, "\n")),
		HasSecrets:  secretPattern.MatchString(row.Content),
	}
	if latest != nil {
		view.LastDeployment = &DeploymentBrief{
			ID:           latest.ID,
			Status:       latest.Status,
			OperatorName: latest.OperatorName,
			CreatedAt:    latest.CreatedAt,
		}
	}
	return view
}

// ── 下发执行器 ──────────────────────────────────────────────

// DeployRunner 执行配置下发任务。
type DeployRunner struct {
	repo   *Repository
	bundle ports.Bundle
	log    *slog.Logger
}

func NewDeployRunner(repo *Repository, bundle ports.Bundle, log *slog.Logger) *DeployRunner {
	return &DeployRunner{repo: repo, bundle: bundle, log: log}
}

// Handle 执行一次下发。
func (r *DeployRunner) Handle(ctx context.Context, job jobs.Job) error {
	dbctx := context.WithoutCancel(ctx)

	deployment, err := r.repo.FindDeployment(dbctx, job.RefID)
	if err != nil {
		return err
	}
	if deployment == nil {
		return fmt.Errorf("下发记录 %s 不存在", job.RefID)
	}

	config, err := r.repo.FindByID(dbctx, deployment.ConfigID)
	if err != nil {
		return err
	}
	if config == nil {
		return fmt.Errorf("配置项 %s 不存在", deployment.ConfigID)
	}

	if err := r.repo.SetDeploymentStatus(dbctx, deployment.ID, "running"); err != nil {
		return err
	}

	result, runErr := r.bundle.Automation.RunPlaybook(ctx, ports.PlaybookRequest{
		Playbook: "config-sync.yml",
		Limit:    fmt.Sprintf("%s-%s", deployment.TargetGroup, deployment.Env),
		Content:  config.Content,
		FilePath: config.Name,
		ExtraVars: map[string]string{
			"SERVICE_KEY":    config.ServiceKey,
			"ENV":            config.Env,
			"CONFIG_NAME":    config.Name,
			"CONFIG_VERSION": fmt.Sprintf("%d", config.Version),
		},
	})

	finishedAt := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	output := result.Output
	status := "success"
	if runErr != nil || result.Status != "success" {
		status = "failed"
		if output == "" && runErr != nil {
			output = runErr.Error()
		}
	}

	if err := r.repo.UpdateDeployment(dbctx, deployment.ID, status, result.TaskID, output, finishedAt); err != nil {
		return err
	}
	if status == "failed" {
		return fmt.Errorf("配置下发失败：%s", strings.TrimSpace(strings.Split(output, "\n")[0]))
	}

	r.log.Info("配置下发完成", "deploymentId", deployment.ID, "config", config.Name)
	return nil
}

// RecoverInterrupted 把上次进程遗留的 queued/running 下发记录标记为失败。
func (r *DeployRunner) RecoverInterrupted(ctx context.Context, _ []jobs.Job) error {
	rows, err := r.repo.ListRunningDeployments(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	for _, row := range rows {
		output := strings.TrimSpace(row.Output + "\n执行进程重启，任务中断（可重试）")
		if err := r.repo.UpdateDeployment(ctx, row.ID, "failed", row.AnsibleTask, output, now); err != nil {
			return err
		}
	}
	if len(rows) > 0 {
		r.log.Warn("已收敛中断的配置下发", "count", len(rows))
	}
	return nil
}

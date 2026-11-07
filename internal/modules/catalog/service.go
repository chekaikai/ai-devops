package catalog

import (
	"context"
	"strings"

	"github.com/pcxx/ops-platform/internal/apperr"
)

// TargetView 是发布目标的对外表示。
type TargetView struct {
	Env          string `json:"env"`
	AnsibleGroup string `json:"ansibleGroup"`
	Port         int    `json:"port"`
	Replicas     int    `json:"replicas"`
}

// ServiceView 是服务的对外表示。
type ServiceView struct {
	ID             string       `json:"id"`
	Key            string       `json:"key"`
	Name           string       `json:"name"`
	Owner          string       `json:"owner"`
	RepoURL        string       `json:"repoUrl"`
	JenkinsJob     string       `json:"jenkinsJob"`
	Runtime        string       `json:"runtime"`
	DeployMode     string       `json:"deployMode"`
	ArtifactType   string       `json:"artifactType"`
	HealthCheckURL string       `json:"healthCheckUrl"`
	Targets        []TargetView `json:"targets"`
}

type Service struct {
	repo *Repository
}

func NewService(repo *Repository) *Service { return &Service{repo: repo} }

// List 返回全部服务及其环境目标。
func (s *Service) List(ctx context.Context) ([]ServiceView, error) {
	rows, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	targets, err := s.repo.AllTargets(ctx)
	if err != nil {
		return nil, err
	}

	grouped := make(map[string][]TargetView, len(rows))
	for _, t := range targets {
		grouped[t.ServiceID] = append(grouped[t.ServiceID], TargetView{
			Env:          t.Env,
			AnsibleGroup: t.AnsibleGroup,
			Port:         t.Port,
			Replicas:     t.Replicas,
		})
	}

	out := make([]ServiceView, 0, len(rows))
	for _, row := range rows {
		view := toView(row)
		if list, ok := grouped[row.ID]; ok {
			view.Targets = list
		} else {
			// 返回空数组而不是 null：前端 target.map() 遇到 null 会直接崩。
			view.Targets = []TargetView{}
		}
		out = append(out, view)
	}
	return out, nil
}

// Detail 返回单个服务。
func (s *Service) Detail(ctx context.Context, id string) (ServiceView, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return ServiceView{}, err
	}
	if row == nil {
		return ServiceView{}, apperr.NotFound("服务")
	}
	targets, err := s.repo.AllTargets(ctx)
	if err != nil {
		return ServiceView{}, err
	}
	view := toView(*row)
	view.Targets = []TargetView{}
	for _, t := range targets {
		if t.ServiceID == row.ID {
			view.Targets = append(view.Targets, TargetView{
				Env:          t.Env,
				AnsibleGroup: t.AnsibleGroup,
				Port:         t.Port,
				Replicas:     t.Replicas,
			})
		}
	}
	return view, nil
}

// MustFind 供其它模块使用：不存在直接返回业务错误，省掉重复判断。
func (s *Service) MustFind(ctx context.Context, id string) (ServiceRow, error) {
	row, err := s.repo.FindByID(ctx, id)
	if err != nil {
		return ServiceRow{}, err
	}
	if row == nil {
		return ServiceRow{}, apperr.NotFound("服务")
	}
	return *row, nil
}

// FindTarget 返回环境目标，不存在时返回业务错误（提示里带上环境名，便于定位）。
func (s *Service) FindTarget(ctx context.Context, serviceID, env string) (TargetRow, error) {
	row, err := s.repo.FindTarget(ctx, serviceID, env)
	if err != nil {
		return TargetRow{}, err
	}
	if row == nil {
		return TargetRow{}, apperr.NotFound(env + " 环境的发布目标")
	}
	return *row, nil
}

// MetaInput 是可更新的服务基本属性。制品类型限定 image / jar / war。
type MetaInput struct {
	Runtime      string `json:"runtime"`
	DeployMode   string `json:"deployMode"`
	ArtifactType string `json:"artifactType"`
	HealthURL    string `json:"healthCheckUrl"`
}

// UpdateMeta 更新服务的基本属性并返回最新视图。
func (s *Service) UpdateMeta(ctx context.Context, id string, in MetaInput) (ServiceView, error) {
	if _, err := s.MustFind(ctx, id); err != nil {
		return ServiceView{}, err
	}
	runtime := strings.TrimSpace(in.Runtime)
	deployMode := strings.TrimSpace(in.DeployMode)
	artifactType := strings.TrimSpace(in.ArtifactType)
	healthURL := strings.TrimSpace(in.HealthURL)
	if artifactType == "" {
		artifactType = "image"
	}
	switch artifactType {
	case "image", "jar", "war":
	default:
		return ServiceView{}, apperr.Validation("制品类型只能是 image / jar / war", nil)
	}
	if err := s.repo.UpdateMeta(ctx, id, runtime, deployMode, artifactType, healthURL); err != nil {
		return ServiceView{}, err
	}
	return s.Detail(ctx, id)
}

func toView(row ServiceRow) ServiceView {
	return ServiceView{
		ID:             row.ID,
		Key:            row.Key,
		Name:           row.Name,
		Owner:          row.Owner,
		RepoURL:        row.RepoURL,
		JenkinsJob:     row.JenkinsJob,
		Runtime:        row.Runtime,
		DeployMode:     row.DeployMode,
		ArtifactType:   row.ArtifactType,
		HealthCheckURL: row.HealthCheckURL,
	}
}

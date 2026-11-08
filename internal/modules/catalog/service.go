package catalog

import (
	"context"
	"strings"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/cryptox"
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
	// 平台内构建配置（不依赖外部 Jenkins）。
	DockerfilePath string `json:"dockerfilePath"`
	BuildArgs      string `json:"buildArgs"`
	HasGitCred     bool   `json:"hasGitCred"` // 是否已配置 git 访问凭据（凭据本身不回传）
	Targets        []TargetView `json:"targets"`
}

type Service struct {
	repo   *Repository
	cipher *cryptox.Cipher
}

func NewService(repo *Repository, cipher *cryptox.Cipher) *Service {
	return &Service{repo: repo, cipher: cipher}
}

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
		DockerfilePath: row.DockerfilePath,
		BuildArgs:      row.BuildArgs,
		HasGitCred:     row.GitCredential != "",
	}
}

// BuildConfigInput 是平台内构建配置的更新入参。
type BuildConfigInput struct {
	DockerfilePath string `json:"dockerfilePath"`
	BuildArgs      string `json:"buildArgs"`
	// GitCredential 留空表示不修改；传入 "*" 表示清空。
	GitCredential string `json:"gitCredential"`
}

// UpdateBuildConfig 更新服务的平台内构建配置并返回最新视图。
// git 凭据在落库前用 cipher 加密，读取时只回传「是否已配置」标志。
func (s *Service) UpdateBuildConfig(ctx context.Context, id string, in BuildConfigInput) (ServiceView, error) {
	if _, err := s.MustFind(ctx, id); err != nil {
		return ServiceView{}, err
	}
	dockerfilePath := strings.TrimSpace(in.DockerfilePath)
	buildArgs := strings.TrimSpace(in.BuildArgs)

	var encrypted string
	if in.GitCredential == "*" {
		encrypted = "" // 清空
	} else if strings.TrimSpace(in.GitCredential) != "" {
		if s.cipher == nil {
			return ServiceView{}, apperr.Internal("未配置凭据加密密钥", nil)
		}
		enc, err := s.cipher.Encrypt(strings.TrimSpace(in.GitCredential))
		if err != nil {
			return ServiceView{}, apperr.Internal("加密 git 凭据失败", err)
		}
		encrypted = enc
	} else {
		// 留空：不修改。读取现有值保持不动。
		existing, err := s.MustFind(ctx, id)
		if err != nil {
			return ServiceView{}, err
		}
		encrypted = existing.GitCredential
	}

	if err := s.repo.UpdateBuildConfig(ctx, id, dockerfilePath, buildArgs, encrypted); err != nil {
		return ServiceView{}, err
	}
	return s.Detail(ctx, id)
}

// GitCredential 返回服务配置的 git 访问凭据明文（供构建引擎 clone 私有仓库）。
// 仅供内部构建链路调用，绝不通过 HTTP 暴露。
func (s *Service) GitCredential(ctx context.Context, id string) (string, error) {
	row, err := s.MustFind(ctx, id)
	if err != nil {
		return "", err
	}
	if row.GitCredential == "" {
		return "", nil
	}
	if s.cipher == nil {
		return "", apperr.Internal("未配置凭据加密密钥", nil)
	}
	return s.cipher.Decrypt(row.GitCredential)
}

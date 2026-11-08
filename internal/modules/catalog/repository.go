// Package catalog 是服务目录：平台里「能发布什么」的唯一事实来源。
//
// 与主机域分开的原因：主机是「机器」，服务是「业务单元」，
// 一次发布只关心服务与其环境目标，不关心机器清单。
package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/store"
)

// ServiceRow 是 services 表的一行。
type ServiceRow struct {
	ID         string
	Key        string
	Name       string
	Owner      string
	RepoURL    string
	JenkinsJob string
	Runtime    string
	DeployMode string
	// ArtifactType 描述虚拟机如何交付制品：image / jar / war，默认 image。
	ArtifactType   string
	HealthCheckURL string
	// 平台内构建配置（不依赖外部 Jenkins）：
	DockerfilePath string // 仓库内 Dockerfile 相对路径，空串 = 根目录 Dockerfile
	BuildArgs      string // JSON 数组，形如 ["K=V","A=B"]
	GitCredential  string // git 访问凭据密文，空串 = 公开仓库或走 GitLab 集成
	CreatedAt      string
}

// TargetRow 是某个服务在某个环境的发布目标。
type TargetRow struct {
	ID           string
	ServiceID    string
	Env          string
	AnsibleGroup string
	Port         int
	Replicas     int
}

type Repository struct {
	db *store.DB
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

// List 返回全部服务。
func (r *Repository) List(ctx context.Context) ([]ServiceRow, error) {
	const q = `SELECT id, key, name, owner, repo_url, jenkins_job, runtime, deploy_mode, artifact_type, health_check_url,
		dockerfile_path, build_args, git_credential, created_at
		FROM services ORDER BY key`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("查询服务列表失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]ServiceRow, 0, 16)
	for rows.Next() {
		var s ServiceRow
		if err := rows.Scan(&s.ID, &s.Key, &s.Name, &s.Owner, &s.RepoURL,
			&s.JenkinsJob, &s.Runtime, &s.DeployMode, &s.ArtifactType, &s.HealthCheckURL,
			&s.DockerfilePath, &s.BuildArgs, &s.GitCredential, &s.CreatedAt); err != nil {
			return nil, fmt.Errorf("扫描服务失败: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// FindByID 返回单个服务，不存在时返回 (nil, nil)。
func (r *Repository) FindByID(ctx context.Context, id string) (*ServiceRow, error) {
	const q = `SELECT id, key, name, owner, repo_url, jenkins_job, runtime, deploy_mode, artifact_type, health_check_url,
		dockerfile_path, build_args, git_credential, created_at
		FROM services WHERE id = ?`
	var s ServiceRow
	err := r.db.QueryRowContext(ctx, q, id).Scan(&s.ID, &s.Key, &s.Name, &s.Owner, &s.RepoURL,
		&s.JenkinsJob, &s.Runtime, &s.DeployMode, &s.ArtifactType, &s.HealthCheckURL,
		&s.DockerfilePath, &s.BuildArgs, &s.GitCredential, &s.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询服务失败: %w", err)
	}
	return &s, nil
}

// AllTargets 返回所有服务的环境目标，用于一次性拼装列表（避免 N+1）。
func (r *Repository) AllTargets(ctx context.Context) ([]TargetRow, error) {
	const q = `SELECT id, service_id, env, ansible_group, port, replicas FROM service_targets`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("查询发布目标失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []TargetRow
	for rows.Next() {
		var t TargetRow
		if err := rows.Scan(&t.ID, &t.ServiceID, &t.Env, &t.AnsibleGroup, &t.Port, &t.Replicas); err != nil {
			return nil, fmt.Errorf("扫描发布目标失败: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// FindTarget 返回某服务在某环境的发布目标，不存在时返回 (nil, nil)。
func (r *Repository) FindTarget(ctx context.Context, serviceID, env string) (*TargetRow, error) {
	const q = `SELECT id, service_id, env, ansible_group, port, replicas
		FROM service_targets WHERE service_id = ? AND env = ?`
	var t TargetRow
	err := r.db.QueryRowContext(ctx, q, serviceID, env).
		Scan(&t.ID, &t.ServiceID, &t.Env, &t.AnsibleGroup, &t.Port, &t.Replicas)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询发布目标失败: %w", err)
	}
	return &t, nil
}

// UpdateMeta 更新服务的基本属性（运行时 / 部署方式 / 制品类型 / 健康地址）。
// 这些字段决定发布表单与流水线脚本长什么样，但修改成本低，服务目录就地改。
func (r *Repository) UpdateMeta(ctx context.Context, id string, runtime, deployMode, artifactType, healthURL string) error {
	const q = `UPDATE services SET runtime = ?, deploy_mode = ?, artifact_type = ?, health_check_url = ? WHERE id = ?`
	res, err := r.db.ExecContext(ctx, q, runtime, deployMode, artifactType, healthURL, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.NotFound("服务")
	}
	return nil
}

// UpdateBuildConfig 更新服务的平台内构建配置（Dockerfile 路径 / 构建参数 / git 凭据密文）。
func (r *Repository) UpdateBuildConfig(ctx context.Context, id, dockerfilePath, buildArgs, gitCredential string) error {
	const q = `UPDATE services SET dockerfile_path = ?, build_args = ?, git_credential = ? WHERE id = ?`
	res, err := r.db.ExecContext(ctx, q, dockerfilePath, buildArgs, gitCredential, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apperr.NotFound("服务")
	}
	return nil
}

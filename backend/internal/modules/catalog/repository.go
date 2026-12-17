// Package catalog 是服务目录：平台里「能发布什么」的唯一事实来源。
//
// 与主机域分开的原因：主机是「机器」，服务是「业务单元」，
// 一次发布只关心服务与其环境目标，不关心机器清单。
package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/clock"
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
	// DefaultBranch 是平台内构建默认拉取的分支，空值按 master 处理。
	DefaultBranch string
	// 平台内构建配置（不依赖外部 Jenkins）：
	DockerfilePath string // 仓库内 Dockerfile 相对路径，空串 = 根目录 Dockerfile
	BuildArgs      string // JSON 数组，形如 ["K=V","A=B"]
	GitCredential  string // git 访问凭据密文，空串 = 公开仓库或走 GitLab 集成
	// 构建工具链的服务级覆盖：留空表示沿用「构建工具链」页面里的默认值。
	// 版本差异来自项目本身（同一个 Java，A 服务用 8、B 服务用 17），所以粒度到服务。
	BuildImage     string // 编译容器镜像，空 = 用工具链默认
	BuildCommands  string // 编译命令，多行；空 = 用工具链默认
	BuildBaseImage string // Dockerfile 的 BASE_IMAGE 覆盖，空 = 用工具链默认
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
	const q = `SELECT id, service_key, name, owner, repo_url, jenkins_job, runtime, deploy_mode, artifact_type, health_check_url,
		default_branch, dockerfile_path, build_args, git_credential, build_image, build_commands, build_base_image, created_at
		FROM services ORDER BY service_key`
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
			&s.DefaultBranch, &s.DockerfilePath, &s.BuildArgs, &s.GitCredential,
			&s.BuildImage, &s.BuildCommands, &s.BuildBaseImage, &s.CreatedAt); err != nil {
			return nil, fmt.Errorf("扫描服务失败: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// FindByKey 按服务标识查询，不存在时返回 (nil, nil)。
func (r *Repository) FindByKey(ctx context.Context, key string) (*ServiceRow, error) {
	const q = `SELECT id, service_key, name, owner, repo_url, jenkins_job, runtime, deploy_mode, artifact_type, health_check_url,
		default_branch, dockerfile_path, build_args, git_credential, build_image, build_commands, build_base_image, created_at
		FROM services WHERE service_key = ?`
	var s ServiceRow
	err := r.db.QueryRowContext(ctx, q, key).Scan(&s.ID, &s.Key, &s.Name, &s.Owner, &s.RepoURL,
		&s.JenkinsJob, &s.Runtime, &s.DeployMode, &s.ArtifactType, &s.HealthCheckURL,
		&s.DefaultBranch, &s.DockerfilePath, &s.BuildArgs, &s.GitCredential,
		&s.BuildImage, &s.BuildCommands, &s.BuildBaseImage, &s.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询服务失败: %w", err)
	}
	return &s, nil
}

// Insert 新增一个服务。发布表单里「直接输入新服务名」走这条路径。
//
// 同时预置 prod / staging / test 三个环境目标：发布单创建时会校验环境目标，
// 没有目标的告警现场建一个空目标比让用户先去别处补配置更合理。
func (r *Repository) Insert(ctx context.Context, row ServiceRow) error {
	return r.db.Tx(ctx, func(tx *sql.Tx) error {
		const q = `INSERT INTO services (id, service_key, name, owner, repo_url, jenkins_job, runtime,
			deploy_mode, artifact_type, health_check_url, default_branch, dockerfile_path, build_args, git_credential,
			build_image, build_commands, build_base_image, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
		if _, err := tx.ExecContext(ctx, q,
			row.ID, row.Key, row.Name, row.Owner, row.RepoURL, row.JenkinsJob, row.Runtime,
			row.DeployMode, row.ArtifactType, row.HealthCheckURL, row.DefaultBranch, row.DockerfilePath,
			row.BuildArgs, row.GitCredential, row.BuildImage, row.BuildCommands, row.BuildBaseImage, row.CreatedAt); err != nil {
			return fmt.Errorf("新增服务失败: %w", err)
		}
		for _, env := range []string{"prd", "dev", "qas"} {
			const tq = `INSERT INTO service_targets (id, service_id, env, ansible_group, port, replicas, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`
			if _, err := tx.ExecContext(ctx, tq,
				uuid.NewString(), row.ID, env, env+"-app", 8080, 1, row.CreatedAt); err != nil {
				return fmt.Errorf("新增服务环境目标失败: %w", err)
			}
		}
		return nil
	})
}

// ReplaceTargets 覆盖某服务的全部环境目标。
// 环境目标数量很少（通常 1~3 条），整体替换比逐条 diff 简单且不会残留旧环境。
func (r *Repository) ReplaceTargets(ctx context.Context, serviceID string, targets []TargetRow) error {
	return r.db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM service_targets WHERE service_id = ?`, serviceID); err != nil {
			return fmt.Errorf("清理服务环境目标失败: %w", err)
		}
		const q = `INSERT INTO service_targets (id, service_id, env, ansible_group, port, replicas, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`
		for _, t := range targets {
			if _, err := tx.ExecContext(ctx, q,
				t.ID, serviceID, t.Env, t.AnsibleGroup, t.Port, t.Replicas, clock.Now()); err != nil {
				return fmt.Errorf("保存服务环境目标失败: %w", err)
			}
		}
		return nil
	})
}

// FindByID 返回单个服务，不存在时返回 (nil, nil)。
func (r *Repository) FindByID(ctx context.Context, id string) (*ServiceRow, error) {
	const q = `SELECT id, service_key, name, owner, repo_url, jenkins_job, runtime, deploy_mode, artifact_type, health_check_url,
		default_branch, dockerfile_path, build_args, git_credential, build_image, build_commands, build_base_image, created_at
		FROM services WHERE id = ?`
	var s ServiceRow
	err := r.db.QueryRowContext(ctx, q, id).Scan(&s.ID, &s.Key, &s.Name, &s.Owner, &s.RepoURL,
		&s.JenkinsJob, &s.Runtime, &s.DeployMode, &s.ArtifactType, &s.HealthCheckURL,
		&s.DefaultBranch, &s.DockerfilePath, &s.BuildArgs, &s.GitCredential,
		&s.BuildImage, &s.BuildCommands, &s.BuildBaseImage, &s.CreatedAt)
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

// targetTypeK8s 与 releases.target_type 的取值保持一致。
const targetTypeK8s = "k8s"

// ServiceTargetRow 是某个服务最近一次成功发布的目标。
type ServiceTargetRow struct {
	ServiceID   string
	TargetType  string // k8s / vm
	ClusterID   string
	ClusterName string
	Namespace   string
	Deployment  string
	Workload    string
	// ImageRepo 是最近一次发布里配的镜像仓库（不含 tag）。
	// 界面用它渲染脚本预览：少了它，预览只能落到占位地址，和实际仓库对不上。
	ImageRepo string
}

// LatestTargets 一次性取每个服务「实际在用」的发布目标，避免 N+1。
// 取值规则：优先最近一次成功发布；从未成功过的服务回退到最近一次真实发布。
// 这样 K8s 服务即使最新一次发布失败（例如 Pod CrashLoopBackOff），
// 只要历史上成功发布过 K8s，卡片仍显示 K8s 而不是默认的 ansible。
// 预演单不参与判断。
func (r *Repository) LatestTargets(ctx context.Context) (map[string]ServiceTargetRow, error) {
	const q = `SELECT service_id, target_type, target_json FROM (
			SELECT service_id, target_type, target_json,
				ROW_NUMBER() OVER (
					PARTITION BY service_id
					ORDER BY (status = 'success') DESC, created_at DESC
				) AS rn
			FROM releases
			WHERE dry_run = 0
		) t WHERE t.rn = 1`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("查询最近一次发布目标失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]ServiceTargetRow)
	for rows.Next() {
		var (
			serviceID, targetType, targetJSON string
			row                               ServiceTargetRow
		)
		if err := rows.Scan(&serviceID, &targetType, &targetJSON); err != nil {
			return nil, fmt.Errorf("扫描最近一次发布目标失败: %w", err)
		}
		// 同一时间戳可能有多条，保留先查到的那条即可。
		if _, exists := out[serviceID]; exists {
			continue
		}
		row.ServiceID, row.TargetType = serviceID, targetType
		if targetType == targetTypeK8s {
			var target struct {
				ClusterID  string `json:"clusterId"`
				Namespace  string `json:"namespace"`
				Deployment string `json:"deployment"`
				Workload   string `json:"workloadKind"`
				ImageRepo  string `json:"imageRepo"`
			}
			if err := json.Unmarshal([]byte(targetJSON), &target); err == nil {
				row.ClusterID, row.Namespace = target.ClusterID, target.Namespace
				row.Deployment, row.Workload = target.Deployment, target.Workload
				row.ImageRepo = target.ImageRepo
			}
		}
		out[serviceID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	names, _ := r.clusterNames(ctx)
	for id, row := range out {
		if name, ok := names[row.ClusterID]; ok {
			row.ClusterName = name
			out[id] = row
		}
	}
	return out, nil
}

func (r *Repository) clusterNames(ctx context.Context) (map[string]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, name FROM k8s_clusters`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[string]string)
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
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
//
// 不能拿 RowsAffected==0 当「服务不存在」：MySQL 对「改成本来就是这些值」的
// UPDATE 返回 0 行受影响，而服务明明在。存在性由调用方 MustFind 先行校验。
func (r *Repository) UpdateMeta(ctx context.Context, id string, runtime, deployMode, artifactType, healthURL string) error {
	const q = `UPDATE services SET runtime = ?, deploy_mode = ?, artifact_type = ?, health_check_url = ? WHERE id = ?`
	_, err := r.db.ExecContext(ctx, q, runtime, deployMode, artifactType, healthURL, id)
	return err
}

// SetDeployMode 只更新部署方式这一列，供发布成功后回写，避免误伤其他元数据。
func (r *Repository) SetDeployMode(ctx context.Context, id, mode string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE services SET deploy_mode = ? WHERE id = ?`, mode, id)
	return err
}

// UpdateBuildConfig 更新服务的平台内构建配置（语言 / 代码地址 / 默认分支 / Dockerfile 路径 / 构建参数 / git 凭据密文）。
//
// 同 UpdateMeta：值没变时 MySQL 返回 0 行受影响，不代表服务不存在，
// 发布弹窗「新建服务 + 立刻提交」正好会走这条路径，不能误报「服务不存在」。
func (r *Repository) UpdateBuildConfig(ctx context.Context, id, repoURL, defaultBranch, dockerfilePath, buildArgs, gitCredential, runtime, buildImage, buildCommands, buildBaseImage string) error {
	const q = `UPDATE services SET repo_url = ?, default_branch = ?, dockerfile_path = ?, build_args = ?, git_credential = ?, runtime = ?,
		build_image = ?, build_commands = ?, build_base_image = ? WHERE id = ?`
	_, err := r.db.ExecContext(ctx, q, repoURL, defaultBranch, dockerfilePath, buildArgs, gitCredential, runtime,
		buildImage, buildCommands, buildBaseImage, id)
	return err
}

// HasActiveReleases 判断服务是否有正在进行中的发布（待审批 / 已批准 / 发布中 / 回滚中）。
// 这类发布单被删掉后 runner 会失去归属，所以删除服务前必须先拦住。
func (r *Repository) HasActiveReleases(ctx context.Context, serviceID string) (bool, error) {
	const q = `SELECT COUNT(*) FROM releases
		WHERE service_id = ? AND status IN ('pending_approval', 'approved', 'deploying', 'rolling_back')`
	var n int
	if err := r.db.QueryRowContext(ctx, q, serviceID).Scan(&n); err != nil {
		return false, fmt.Errorf("查询服务发布状态失败: %w", err)
	}
	return n > 0, nil
}

// Delete 删除服务目录条目及其全部发布历史。
// releases.service_id 是 RESTRICT 外键，不能直接删服务；release_events 没有外键，
// 需要显式清理，release_steps / approvals 会随发布单级联删除，service_targets 随服务级联删除。
func (r *Repository) Delete(ctx context.Context, serviceID string) error {
	return r.db.Tx(ctx, func(tx *sql.Tx) error {
		const events = `DELETE FROM release_events
			WHERE release_id IN (SELECT id FROM releases WHERE service_id = ?)`
		if _, err := tx.ExecContext(ctx, events, serviceID); err != nil {
			return fmt.Errorf("清理服务发布事件失败: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM releases WHERE service_id = ?`, serviceID); err != nil {
			return fmt.Errorf("删除服务发布记录失败: %w", err)
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM services WHERE id = ?`, serviceID)
		if err != nil {
			return fmt.Errorf("删除服务失败: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return apperr.NotFound("服务")
		}
		return nil
	})
}

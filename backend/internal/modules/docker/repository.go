// Package docker 纳管远端 Docker 环境：环境登记、连通性探测、容器与镜像操作。
//
// 连接方式与 hosts 模块保持一致：走 SSH 到目标机器上执行 docker CLI。
// 不直连 Docker Engine API 的原因很实际——生产环境通常只放通 22 端口，
// 而 dockerd 监听在 unix socket 上，额外暴露 2375/2376 属于净增攻击面。
package docker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

// ErrNotFound 是仓储层的「查无此行」哨兵，服务层据此转成 404。
var ErrNotFound = errors.New("未找到 Docker 环境")

// HostRow 是 docker_hosts 表的一行。
type HostRow struct {
	ID            string
	Name          string
	IP            string
	SSHPort       int
	SSHUser       string
	SSHPassword   string // 密文（enc:v1: 前缀），空串表示未单独配置
	DockerVersion string
	Description   string
	Status        string // connected | failed | unknown
	LastCheckedAt string
	LastError     string
	CreatedAt     string
	UpdatedAt     string
}

// HostInput 是新建/更新的入参。Password 为空表示「保持原值」。
type HostInput struct {
	Name        string
	IP          string
	SSHPort     int
	SSHUser     string
	SSHPassword string
	Description string
}

type Repository struct{ db *store.DB }

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

const columns = `id, name, ip, ssh_port, ssh_user, ssh_password, docker_version, description,
	status, last_checked_at, last_error, created_at, updated_at`

func scan(row interface{ Scan(...any) error }) (HostRow, error) {
	var out HostRow
	err := row.Scan(&out.ID, &out.Name, &out.IP, &out.SSHPort, &out.SSHUser, &out.SSHPassword,
		&out.DockerVersion, &out.Description, &out.Status, &out.LastCheckedAt, &out.LastError,
		&out.CreatedAt, &out.UpdatedAt)
	return out, err
}

func (r *Repository) List(ctx context.Context) ([]HostRow, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+columns+` FROM docker_hosts ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("查询 Docker 环境失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]HostRow, 0, 8)
	for rows.Next() {
		row, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("扫描 Docker 环境失败: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *Repository) FindByID(ctx context.Context, id string) (HostRow, error) {
	row, err := scan(r.db.QueryRowContext(ctx, `SELECT `+columns+` FROM docker_hosts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return HostRow{}, ErrNotFound
	}
	if err != nil {
		return HostRow{}, fmt.Errorf("查询 Docker 环境失败: %w", err)
	}
	return row, nil
}

func (r *Repository) Create(ctx context.Context, row HostRow) error {
	const q = `INSERT INTO docker_hosts (id, name, ip, ssh_port, ssh_user, ssh_password, docker_version,
		description, status, last_checked_at, last_error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := r.db.ExecContext(ctx, q, row.ID, row.Name, row.IP, row.SSHPort, row.SSHUser, row.SSHPassword,
		row.DockerVersion, row.Description, row.Status, row.LastCheckedAt, row.LastError, row.CreatedAt, row.UpdatedAt)
	if err != nil {
		return fmt.Errorf("写入 Docker 环境失败: %w", err)
	}
	return nil
}

func (r *Repository) Update(ctx context.Context, row HostRow) error {
	const q = `UPDATE docker_hosts
		SET name = ?, ip = ?, ssh_port = ?, ssh_user = ?, ssh_password = ?, description = ?, updated_at = ?
		WHERE id = ?`
	res, err := r.db.ExecContext(ctx, q, row.Name, row.IP, row.SSHPort, row.SSHUser, row.SSHPassword,
		row.Description, clock.Now(), row.ID)
	if err != nil {
		return fmt.Errorf("更新 Docker 环境失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *Repository) Delete(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM docker_hosts WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除 Docker 环境失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateStatus 记录一次探测结果。version 为空时不覆盖已有版本号，
// 避免网络抖动把「已知的 Docker 版本」冲成空串。
func (r *Repository) UpdateStatus(ctx context.Context, id, status, version, lastError string) error {
	const q = `UPDATE docker_hosts
		SET status = ?, docker_version = CASE WHEN ? <> '' THEN ? ELSE docker_version END,
		    last_checked_at = ?, last_error = ?, updated_at = ?
		WHERE id = ?`
	now := clock.Now()
	_, err := r.db.ExecContext(ctx, q, status, version, version, now, lastError, now, id)
	if err != nil {
		return fmt.Errorf("更新探测状态失败: %w", err)
	}
	return nil
}

// NameExists 用于在唯一键冲突前给出可读的错误信息。
func (r *Repository) NameExists(ctx context.Context, name, excludeID string) (bool, error) {
	var id string
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM docker_hosts WHERE name = ? AND id <> ? LIMIT 1`, name, excludeID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("检查环境名称失败: %w", err)
	}
	return true, nil
}

// Package hosts 只负责「这台机器是什么」：名称、IP、环境、分组等元数据。
//
// 刻意不在这里处理 SSH 连接与指标采集——那两件事分别属于 connectivity 与 metrics。
// 拆分依据是变更原因不同：加一个「机房」字段只动这里，
// 换一种认证方式只动 connectivity，调采集频率只动 metrics。
package hosts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/store"
)

// Row 是 hosts 表的一行。字段名与列名一一对应，不做嵌套。
type Row struct {
	ID           string
	Name         string
	IP           string
	Env          string
	GroupName    string
	OS           string
	CPUCores     int
	MemMB        int
	Status       string
	AgentVersion string
	SSHUser      string
	SSHPassword  string
	SSHPort      int
	LastSeen     sql.NullString
	CreatedAt    string
	// 最近一次探测结果：巡检用它识别「status 还写着 online、但 SSH 其实已失联」的主机。
	LastProbeAt     string
	LastProbeStatus string
	LastProbeError  string
}

// Filter 是列表查询条件。
type Filter struct {
	Env     string
	Status  string
	Keyword string
}

// Patch 是部分更新。用指针区分「没传」和「传了空值」——
// 这是允许把 ssh_user 清空回退全局配置的前提。
type Patch struct {
	Name         *string
	IP           *string
	Env          *string
	GroupName    *string
	OS           *string
	CPUCores     *int
	MemMB        *int
	Status       *string
	AgentVersion *string
	SSHUser      *string
	SSHPassword  *string
	SSHPort      *int
}

type Repository struct {
	db *store.DB
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

const selectColumns = `id, name, ip, env, group_name, os, cpu_cores, mem_mb, status, agent_version,
                       ssh_user, ssh_password, ssh_port, last_seen, created_at,
                       last_probe_at, last_probe_status, last_probe_error`

func (r *Repository) List(ctx context.Context, f Filter) ([]Row, error) {
	where := []string{"1=1"}
	args := []any{}

	if f.Env != "" {
		where = append(where, "env = ?")
		args = append(args, f.Env)
	}
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, f.Status)
	}
	if f.Keyword != "" {
		// 关键词同时匹配名称与 IP：运维找人时通常只记得其中一个。
		where = append(where, "(name LIKE ? OR ip LIKE ?)")
		like := "%" + f.Keyword + "%"
		args = append(args, like, like)
	}

	q := "SELECT " + selectColumns + " FROM hosts WHERE " + strings.Join(where, " AND ") + " ORDER BY name"
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询主机失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Row
	for rows.Next() {
		row, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ListScope 只取指标采集所需的列（名称、IP、SSH 凭据），
// 用于按环境过滤时补齐全量采集范围，避免整表重查宽行。
func (r *Repository) ListScope(ctx context.Context) ([]Row, error) {
	const q = "SELECT name, ip, ssh_user, ssh_password, ssh_port FROM hosts ORDER BY name"
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("查询主机采集范围失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Row
	for rows.Next() {
		var row Row
		if err := rows.Scan(&row.Name, &row.IP, &row.SSHUser, &row.SSHPassword, &row.SSHPort); err != nil {
			return nil, fmt.Errorf("读取主机采集范围失败: %w", err)
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// ListByGroup 返回某个主机组下的全部主机，供配置下发（SSH 直连）定位目标。
func (r *Repository) ListByGroup(ctx context.Context, group string) ([]Row, error) {
	q := "SELECT " + selectColumns + " FROM hosts WHERE group_name = ? ORDER BY name"
	rows, err := r.db.QueryContext(ctx, q, group)
	if err != nil {
		return nil, fmt.Errorf("查询主机组失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Row
	for rows.Next() {
		row, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *Repository) FindByID(ctx context.Context, id string) (*Row, error) {
	q := "SELECT " + selectColumns + " FROM hosts WHERE id = ?"
	return r.queryOne(ctx, q, id)
}

func (r *Repository) FindByName(ctx context.Context, name string) (*Row, error) {
	q := "SELECT " + selectColumns + " FROM hosts WHERE name = ?"
	return r.queryOne(ctx, q, name)
}

func (r *Repository) FindByIP(ctx context.Context, ip string) (*Row, error) {
	q := "SELECT " + selectColumns + " FROM hosts WHERE ip = ? LIMIT 1"
	return r.queryOne(ctx, q, ip)
}

func (r *Repository) queryOne(ctx context.Context, q string, args ...any) (*Row, error) {
	var row Row
	var lastSeen sql.NullString
	err := r.db.QueryRowContext(ctx, q, args...).Scan(
		&row.ID, &row.Name, &row.IP, &row.Env, &row.GroupName, &row.OS,
		&row.CPUCores, &row.MemMB, &row.Status, &row.AgentVersion,
		&row.SSHUser, &row.SSHPassword, &row.SSHPort, &lastSeen, &row.CreatedAt,
		&row.LastProbeAt, &row.LastProbeStatus, &row.LastProbeError,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取主机失败: %w", err)
	}
	row.LastSeen = lastSeen
	return &row, nil
}

func (r *Repository) Insert(ctx context.Context, row Row) error {
	const q = `INSERT INTO hosts (id, name, ip, env, group_name, os, cpu_cores, mem_mb, status,
	                             agent_version, ssh_user, ssh_password, ssh_port, last_seen, created_at)
	           VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := r.db.ExecContext(ctx, q,
		row.ID, row.Name, row.IP, row.Env, row.GroupName, row.OS,
		row.CPUCores, row.MemMB, row.Status, row.AgentVersion,
		row.SSHUser, row.SSHPassword, row.SSHPort, row.LastSeen, row.CreatedAt)
	if err != nil {
		return fmt.Errorf("新增主机失败: %w", err)
	}
	return nil
}

// Update 只更新传入的字段。动态拼 SET 是必要的：
// 用 COALESCE 一把梭会把「显式传空串」当成「不修改」，无法清空 SSH 用户回退全局。
func (r *Repository) Update(ctx context.Context, id string, patch Patch) error {
	var sets []string
	var args []any
	add := func(column string, value any) {
		sets = append(sets, column+" = ?")
		args = append(args, value)
	}

	if patch.Name != nil {
		add("name", *patch.Name)
	}
	if patch.IP != nil {
		add("ip", *patch.IP)
	}
	if patch.Env != nil {
		add("env", *patch.Env)
	}
	if patch.GroupName != nil {
		add("group_name", *patch.GroupName)
	}
	if patch.OS != nil {
		add("os", *patch.OS)
	}
	if patch.CPUCores != nil {
		add("cpu_cores", *patch.CPUCores)
	}
	if patch.MemMB != nil {
		add("mem_mb", *patch.MemMB)
	}
	if patch.Status != nil {
		add("status", *patch.Status)
	}
	if patch.AgentVersion != nil {
		add("agent_version", *patch.AgentVersion)
	}
	if patch.SSHUser != nil {
		add("ssh_user", *patch.SSHUser)
	}
	if patch.SSHPassword != nil {
		add("ssh_password", *patch.SSHPassword)
	}
	if patch.SSHPort != nil {
		add("ssh_port", *patch.SSHPort)
	}

	if len(sets) == 0 {
		return nil
	}
	args = append(args, id)
	q := "UPDATE hosts SET " + strings.Join(sets, ", ") + " WHERE id = ?"
	if _, err := r.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("更新主机失败: %w", err)
	}
	return nil
}

// UpdateEncryptedPassword 专用于凭据加密迁移，只改密码列。
func (r *Repository) UpdateEncryptedPassword(ctx context.Context, id, original, cipherText string) error {
	if _, err := r.db.ExecContext(ctx, "UPDATE hosts SET ssh_password = ? WHERE id = ? AND BINARY ssh_password = ?", cipherText, id, original); err != nil {
		return fmt.Errorf("加密主机凭据失败: %w", err)
	}
	return nil
}

// UpdateProbeStatus 回写一次探测结果。巡检引擎据此识别「status 仍为 online、
// 但最近探测已失败」的真实失联主机。
func (r *Repository) UpdateProbeStatus(ctx context.Context, id, at, status, errMsg string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE hosts SET last_probe_at = ?, last_probe_status = ?, last_probe_error = ? WHERE id = ?`,
		at, status, errMsg, id)
	if err != nil {
		return fmt.Errorf("回写主机探测结果失败: %w", err)
	}
	return nil
}

// UpdateFacts 回写探测到的真实规格。
// 只覆盖有值的字段：某台机器读不到 /etc/os-release 时不应该把已有 OS 清空。
func (r *Repository) UpdateFacts(ctx context.Context, id, osName string, cpuCores, memMB int) error {
	sets := make([]string, 0, 3)
	args := make([]any, 0, 4)
	if osName != "" {
		sets = append(sets, "os = ?")
		args = append(args, osName)
	}
	if cpuCores > 0 {
		sets = append(sets, "cpu_cores = ?")
		args = append(args, cpuCores)
	}
	if memMB > 0 {
		sets = append(sets, "mem_mb = ?")
		args = append(args, memMB)
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, id)
	q := "UPDATE hosts SET " + strings.Join(sets, ", ") + " WHERE id = ?"
	if _, err := r.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("回写主机实际规格失败: %w", err)
	}
	return nil
}

// AllForCredentialMigration 取出所有非空密码行，供启动时就地加密。
func (r *Repository) AllForCredentialMigration(ctx context.Context) ([]Row, error) {
	q := "SELECT " + selectColumns + " FROM hosts WHERE ssh_password <> ''"
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("查询待加密凭据失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Row
	for rows.Next() {
		row, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (r *Repository) Delete(ctx context.Context, id string) error {
	if _, err := r.db.ExecContext(ctx, "DELETE FROM hosts WHERE id = ?", id); err != nil {
		return fmt.Errorf("删除主机失败: %w", err)
	}
	return nil
}

// ListGroups 返回已有分组，供前端表单做候选提示。
func (r *Repository) ListGroups(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT DISTINCT group_name FROM hosts WHERE group_name <> '' ORDER BY group_name")
	if err != nil {
		return nil, fmt.Errorf("查询主机组失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	groups := make([]string, 0, 16)
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return nil, fmt.Errorf("扫描主机组失败: %w", err)
		}
		groups = append(groups, g)
	}
	return groups, rows.Err()
}

func scanRow(rows *sql.Rows) (Row, error) {
	var row Row
	var lastSeen sql.NullString
	err := rows.Scan(
		&row.ID, &row.Name, &row.IP, &row.Env, &row.GroupName, &row.OS,
		&row.CPUCores, &row.MemMB, &row.Status, &row.AgentVersion,
		&row.SSHUser, &row.SSHPassword, &row.SSHPort, &lastSeen, &row.CreatedAt,
		&row.LastProbeAt, &row.LastProbeStatus, &row.LastProbeError,
	)
	if err != nil {
		return Row{}, fmt.Errorf("扫描主机行失败: %w", err)
	}
	row.LastSeen = lastSeen
	return row, nil
}

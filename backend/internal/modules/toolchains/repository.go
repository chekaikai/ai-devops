// Package toolchains 维护「某一种语言怎么编」：编译镜像、编译命令、基础镜像。
//
// 为什么放在数据库里而不是代码里：同一个环境里 Java 8 和 Java 17、Node 16 和 Node 20
// 往往同时存在，版本跟随项目走。写死在代码里意味着改一次版本就要重新发版，
// 而版本本身是运维在界面上随手要调的东西。
package toolchains

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pcxx/ops-platform/internal/store"
)

// Row 是 build_toolchains 表的一行。
type Row struct {
	ID       string
	Language string
	Label    string
	// Container 是该语言在 Pod agent 里的编译容器名。
	Container string
	// Image 是编译容器镜像，可写完整地址，也可写相对 Harbor 项目的短名。
	Image string
	// CompileCmds 每行一条命令（落库为一个 TEXT 字段）。
	CompileCmds   string
	BaseImage     string
	CacheImage    string
	ArtifactCheck string
	BuildNote     string
	Sort          int
	Enabled       bool
	CreatedAt     string
	UpdatedAt     string
}

type Repository struct {
	db *store.DB
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

const selectColumns = `id, language, label, container, image, compile_cmds, base_image, cache_image,
	artifact_check, build_note, sort, enabled, created_at, updated_at`

// List 返回全部工具链（含已停用项），按 sort 排序：界面要能编辑停用项。
func (r *Repository) List(ctx context.Context) ([]Row, error) {
	q := `SELECT ` + selectColumns + ` FROM build_toolchains ORDER BY sort, language`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("查询构建工具链失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]Row, 0, 8)
	for rows.Next() {
		row, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// FindByID 查询单条，不存在时返回 (nil, nil)。
func (r *Repository) FindByID(ctx context.Context, id string) (*Row, error) {
	q := `SELECT ` + selectColumns + ` FROM build_toolchains WHERE id = ?`
	row, err := scanRow(r.db.QueryRowContext(ctx, q, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// FindByLanguage 用于新建时查重：语言是服务的选型标识，必须唯一。
func (r *Repository) FindByLanguage(ctx context.Context, language string) (*Row, error) {
	q := `SELECT ` + selectColumns + ` FROM build_toolchains WHERE language = ?`
	row, err := scanRow(r.db.QueryRowContext(ctx, q, language))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func (r *Repository) Insert(ctx context.Context, row Row) error {
	const q = `INSERT INTO build_toolchains (id, language, label, container, image, compile_cmds,
		base_image, cache_image, artifact_check, build_note, sort, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	if _, err := r.db.ExecContext(ctx, q,
		row.ID, row.Language, row.Label, row.Container, row.Image, row.CompileCmds,
		row.BaseImage, row.CacheImage, row.ArtifactCheck, row.BuildNote, row.Sort, row.Enabled,
		row.CreatedAt, row.UpdatedAt); err != nil {
		return fmt.Errorf("新增构建工具链失败: %w", err)
	}
	return nil
}

func (r *Repository) Update(ctx context.Context, row Row) error {
	const q = `UPDATE build_toolchains SET language = ?, label = ?, container = ?, image = ?,
		compile_cmds = ?, base_image = ?, cache_image = ?, artifact_check = ?, build_note = ?,
		sort = ?, enabled = ?, updated_at = ? WHERE id = ?`
	res, err := r.db.ExecContext(ctx, q,
		row.Language, row.Label, row.Container, row.Image, row.CompileCmds,
		row.BaseImage, row.CacheImage, row.ArtifactCheck, row.BuildNote, row.Sort, row.Enabled,
		row.UpdatedAt, row.ID)
	if err != nil {
		return fmt.Errorf("更新构建工具链失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	return nil
}

func (r *Repository) Delete(ctx context.Context, id string) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM build_toolchains WHERE id = ?`, id); err != nil {
		return fmt.Errorf("删除构建工具链失败: %w", err)
	}
	return nil
}

// ServicesUsing 返回仍在用该语言的服务标识。
//
// 删除工具链前必须先问这一句：services.runtime 只存语言字符串（软引用），
// 删掉配置后这些服务会在发布时找不到编译镜像，与其事后排查不如当场拦住。
func (r *Repository) ServicesUsing(ctx context.Context, language string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT service_key FROM services WHERE runtime = ? ORDER BY service_key`, language)
	if err != nil {
		return nil, fmt.Errorf("查询引用该语言的服务失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("扫描服务标识失败: %w", err)
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

func scanRow(sc interface{ Scan(...any) error }) (Row, error) {
	var row Row
	err := sc.Scan(&row.ID, &row.Language, &row.Label, &row.Container, &row.Image, &row.CompileCmds,
		&row.BaseImage, &row.CacheImage, &row.ArtifactCheck, &row.BuildNote, &row.Sort, &row.Enabled,
		&row.CreatedAt, &row.UpdatedAt)
	if err != nil {
		return Row{}, err
	}
	return row, nil
}

// Package approvals 只负责「审批单」这一侧的读写。
//
// 审批决策（通过与驳回）会改变发布单状态，属于发布状态机的一部分，
// 因此决策入口放在 releases.Service 上，本包不反向依赖 releases——
// 依赖方向永远是 releases → approvals。
package approvals

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

// 审批单状态。
const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusRejected = "rejected"
)

// Row 是 approvals 表的一行。
type Row struct {
	ID              string
	ReleaseID       string
	Status          string
	RequestedBy     string
	RequestedByName string
	DecidedBy       string
	DecidedByName   string
	Comment         string
	DecidedAt       string
	CreatedAt       string
	// Seq 表示当前走到会签链的第几级（从 1 开始）；Total 表示总级数。
	// Total=1 时退化为单级审批。
	Seq   int
	Total int
	// LevelName 是当前级的名称（如「运营审批」「安全审批」），空串表示单级。
	LevelName string
}

// RowWithRelease 带发布单与服务信息，供待办列表直接渲染。
type RowWithRelease struct {
	Row
	ServiceName   string
	ServiceKey    string
	Env           string
	Version       string
	ReleaseStatus string
}

type Repository struct {
	db *store.DB
}

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

// Insert 必须在发布单的同一事务里写入，否则会出现「有发布单没审批单」的孤儿数据。
func (r *Repository) Insert(ctx context.Context, tx *sql.Tx, row Row) error {
	const q = `INSERT INTO approvals (id, release_id, status, requested_by, requested_by_name,
		decided_by, decided_by_name, comment, decided_at, created_at, seq, total, level_name)
		VALUES (?, ?, ?, ?, ?, NULL, NULL, '', NULL, ?, ?, ?, ?)`
	_, err := tx.ExecContext(ctx, q, row.ID, row.ReleaseID, row.Status,
		row.RequestedBy, row.RequestedByName, row.CreatedAt, row.Seq, row.Total, row.LevelName)
	if err != nil {
		return fmt.Errorf("写入审批单失败: %w", err)
	}
	return nil
}

// FindByID 查询审批单，不存在时返回 (nil, nil)。
func (r *Repository) FindByID(ctx context.Context, id string) (*Row, error) {
	const q = `SELECT id, release_id, status, requested_by, requested_by_name,
		decided_by, decided_by_name, comment, decided_at, created_at, seq, total, level_name
		FROM approvals WHERE id = ?`
	return r.scanOne(r.db.QueryRowContext(ctx, q, id))
}

// FindByRelease 查询某发布单最新的审批单。
func (r *Repository) FindByRelease(ctx context.Context, releaseID string) (*Row, error) {
	const q = `SELECT id, release_id, status, requested_by, requested_by_name,
		decided_by, decided_by_name, comment, decided_at, created_at, seq, total, level_name
		FROM approvals WHERE release_id = ? ORDER BY created_at DESC LIMIT 1`
	return r.scanOne(r.db.QueryRowContext(ctx, q, releaseID))
}

// LatestByReleases 批量查询多个发布单各自最新的审批单。
// 列表页需要每行的会签进度，逐行 FindByRelease 会造成 N+1 查询。
func (r *Repository) LatestByReleases(ctx context.Context, releaseIDs []string) (map[string]*Row, error) {
	out := make(map[string]*Row, len(releaseIDs))
	if len(releaseIDs) == 0 {
		return out, nil
	}
	// 分批查询，避免单条 SQL 的 IN 列表过长。
	const batchSize = 200
	for start := 0; start < len(releaseIDs); start += batchSize {
		end := start + batchSize
		if end > len(releaseIDs) {
			end = len(releaseIDs)
		}
		chunk := releaseIDs[start:end]
		marks := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			marks[i] = "?"
			args[i] = id
		}
		q := `SELECT id, release_id, status, requested_by, requested_by_name,
			decided_by, decided_by_name, comment, decided_at, created_at, seq, total, level_name
			FROM approvals WHERE release_id IN (` + strings.Join(marks, ",") + `)
			ORDER BY created_at DESC`
		rows, err := r.db.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, fmt.Errorf("批量查询审批单失败: %w", err)
		}
		for rows.Next() {
			row, err := r.scanOne(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			// 结果按 created_at 倒序，每个发布单第一次出现的即最新一条。
			if row != nil {
				if _, ok := out[row.ReleaseID]; !ok {
					out[row.ReleaseID] = row
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("批量查询审批单失败: %w", err)
		}
		rows.Close()
	}
	return out, nil
}

func (r *Repository) scanOne(scanner interface{ Scan(...any) error }) (*Row, error) {
	var (
		row                      Row
		decidedBy, decidedByName sql.NullString
		decidedAt                sql.NullString
	)
	err := scanner.Scan(&row.ID, &row.ReleaseID, &row.Status, &row.RequestedBy, &row.RequestedByName,
		&decidedBy, &decidedByName, &row.Comment, &decidedAt, &row.CreatedAt,
		&row.Seq, &row.Total, &row.LevelName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询审批单失败: %w", err)
	}
	row.DecidedBy = decidedBy.String
	row.DecidedByName = decidedByName.String
	row.DecidedAt = decidedAt.String
	return &row, nil
}

// Decide 写入审批结果，必须与发布单状态变更在同一事务里。
func (r *Repository) Decide(ctx context.Context, tx *sql.Tx, id, status, decidedBy, decidedByName, comment string) error {
	const q = `UPDATE approvals SET status = ?, decided_by = ?, decided_by_name = ?, comment = ?, decided_at = ?
		WHERE id = ?`
	if _, err := tx.ExecContext(ctx, q, status, decidedBy, decidedByName, comment, clock.Now(), id); err != nil {
		return fmt.Errorf("更新审批单失败: %w", err)
	}
	return nil
}

// Advance 推进会签链到下一级：更新当前级的决策结果，并把 seq 加一。
// 用于多级会签里「本级通过但还没到最后一层」的场景。
func (r *Repository) Advance(ctx context.Context, tx *sql.Tx, id string, decidedBy, decidedByName, comment string) error {
	const q = `UPDATE approvals SET decided_by = ?, decided_by_name = ?, comment = ?, decided_at = ?, seq = seq + 1
		WHERE id = ?`
	if _, err := tx.ExecContext(ctx, q, decidedBy, decidedByName, comment, clock.Now(), id); err != nil {
		return fmt.Errorf("推进会签链失败: %w", err)
	}
	return nil
}

// List 返回审批列表（最多 100 条），status 为空表示全部。
func (r *Repository) List(ctx context.Context, status string) ([]RowWithRelease, error) {
	q := `SELECT a.id, a.release_id, a.status, a.requested_by, a.requested_by_name,
			a.decided_by, a.decided_by_name, a.comment, a.decided_at, a.created_at,
			a.seq, a.total, a.level_name,
			s.name, s.service_key, r.env, r.version, r.status
		FROM approvals a
		JOIN releases r ON r.id = a.release_id
		JOIN services s ON s.id = r.service_id`
	args := []any{}
	if status != "" {
		q += " WHERE a.status = ?"
		args = append(args, status)
	}
	q += " ORDER BY a.created_at DESC LIMIT 100"

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询审批列表失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]RowWithRelease, 0, 32)
	for rows.Next() {
		var (
			item                     RowWithRelease
			decidedBy, decidedByName sql.NullString
			decidedAt                sql.NullString
		)
		if err := rows.Scan(&item.ID, &item.ReleaseID, &item.Status, &item.RequestedBy, &item.RequestedByName,
			&decidedBy, &decidedByName, &item.Comment, &decidedAt, &item.CreatedAt,
			&item.Seq, &item.Total, &item.LevelName,
			&item.ServiceName, &item.ServiceKey, &item.Env, &item.Version, &item.ReleaseStatus); err != nil {
			return nil, fmt.Errorf("扫描审批单失败: %w", err)
		}
		item.DecidedBy = decidedBy.String
		item.DecidedByName = decidedByName.String
		item.DecidedAt = decidedAt.String
		out = append(out, item)
	}
	return out, rows.Err()
}

// CountPending 返回待审批数量，供顶栏角标使用。
func (r *Repository) CountPending(ctx context.Context) (int, error) {
	var count int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM approvals WHERE status = 'pending'`).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("统计待审批数量失败: %w", err)
	}
	return count, nil
}

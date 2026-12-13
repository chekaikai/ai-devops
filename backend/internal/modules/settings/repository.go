// Package settings 提供全局设置的运行时读写。
//
// 设计：key-value 落库，改完立即生效（各模块读取时实时查库或在启动时缓存后按需刷新）。
// 只允许管理员修改；敏感项（密钥/密码）不回传前端明文，仅返回「是否已配置」。
package settings

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/store"
)

// Entry 是 settings 表的一行。
type Entry struct {
	Key       string
	Value     string
	UpdatedAt string
}

type Repository struct{ db *store.DB }

func NewRepository(db *store.DB) *Repository { return &Repository{db: db} }

// All 返回全部配置项（含未显式设置的键，用默认值补齐）。
func (r *Repository) All(ctx context.Context) (map[string]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT setting_key, value, updated_at FROM settings`)
	if err != nil {
		return nil, fmt.Errorf("读取全局设置失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]string)
	for rows.Next() {
		var key, value, updatedAt string
		if err := rows.Scan(&key, &value, &updatedAt); err != nil {
			return nil, fmt.Errorf("扫描全局设置失败: %w", err)
		}
		out[key] = value
	}
	return out, rows.Err()
}

// Get 读取单个配置项。第二个返回值表示该键是否显式设置过。
func (r *Repository) Get(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := r.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE setting_key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("读取设置 %s 失败: %w", key, err)
	}
	return value, true, nil
}

// Upsert 写入或更新一批配置项。所有键在一个事务里落库，避免半更新。
func (r *Repository) Upsert(ctx context.Context, values map[string]string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启设置写入事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := clock.Now()
	for key, value := range values {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings (setting_key, value, updated_at) VALUES (?, ?, ?) AS new
			 ON DUPLICATE KEY UPDATE value = new.value, updated_at = new.updated_at`,
			key, value, now); err != nil {
			return fmt.Errorf("写入设置 %s 失败: %w", key, err)
		}
	}
	return tx.Commit()
}

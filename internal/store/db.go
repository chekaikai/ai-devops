// Package store 负责数据库连接、迁移与事务边界。
//
// 选 modernc.org/sqlite 而不是 mattn/go-sqlite3 的原因很实际：
// 前者是纯 Go 实现，不需要 cgo，交叉编译能直接产出静态二进制，
// 也就不存在原生模块 ABI 与运行时版本不匹配的问题。
package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // 注册 "sqlite" 驱动
)

// DB 包装 *sql.DB，额外暴露事务辅助方法。
type DB struct {
	*sql.DB
	path string
}

// Path 返回数据库文件的绝对路径，供日志与运维排查使用。
func (d *DB) Path() string { return d.path }

// Open 打开（必要时创建）SQLite 数据库并应用迁移。
func Open(ctx context.Context, path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}

	// WAL 提升并发读性能；外键必须显式打开（SQLite 默认是关的）；
	// busy_timeout 让并发写等待而不是立刻返回 SQLITE_BUSY。
	dsn := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)",
		url.PathEscape(path),
	)

	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}

	// SQLite 是单写者模型：连接数不宜过多，4 个足够支撑管理后台的并发，
	// 又能让长查询与写入并行。真正的串行化由 busy_timeout 兜底。
	sqlDB.SetMaxOpenConns(4)
	sqlDB.SetMaxIdleConns(4)
	sqlDB.SetConnMaxLifetime(0)

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := sqlDB.PingContext(pingCtx); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("数据库不可用: %w", err)
	}

	db := &DB{DB: sqlDB, path: path}
	if err := migrate(ctx, db); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return db, nil
}

// Tx 在一个事务里执行 fn，出错自动回滚。
// 业务层不需要知道 SQL 细节，只声明「这一段要么全成、要么全不成」。
func (d *DB) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}

	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交事务失败: %w", err)
	}
	return nil
}

// Healthy 供 /ready 探针使用：进程活着不代表能干活，能查库才算就绪。
func (d *DB) Healthy(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var one int
	return d.QueryRowContext(ctx, "SELECT 1").Scan(&one)
}

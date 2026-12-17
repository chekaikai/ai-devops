// Package store 负责数据库连接、迁移与事务边界。
//
// 数据库使用外部 MySQL 8（InnoDB），应用进程本身不持有数据文件：
//   - 容器化后数据库由独立容器/实例提供，应用可以水平扩容；
//   - 时间戳仍以 TEXT/ISO 字符串存储（由 clock 包统一生成），
//     避免 SQLite → MySQL 的时区与扫描类型差异；
//   - 布尔值用 TINYINT，database/sql 能直接扫描进 bool。
package store

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"github.com/go-sql-driver/mysql"
)

// DB 包装 *sql.DB，额外暴露事务辅助方法。
type DB struct {
	*sql.DB
}

// Open 连接 MySQL 并应用迁移。
//
// 连接池按「管理后台」的并发量配置：读多写少、单实例几十个并发足够。
// 启动时会等待数据库就绪（容器编排下 MySQL 往往比应用晚就绪），最多等 60 秒。
// migrationsDir 是迁移 SQL 所在目录（一般来自 MIGRATIONS_DIR 配置）。
func Open(ctx context.Context, dsn string, migrationsDir string) (*DB, error) {
	if dsn == "" {
		return nil, fmt.Errorf("MYSQL_DSN 未配置")
	}

	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("MYSQL_DSN 格式非法: %w", err)
	}
	if cfg.DBName == "" {
		return nil, fmt.Errorf("MYSQL_DSN 缺少数据库名")
	}
	// 时间列统一存 ISO 字符串，不让驱动做 time.Time 转换。
	cfg.ParseTime = false
	cfg.Loc = time.UTC
	// 建连超时：容器编排下网络不通时要快速失败并进入重试，而不是挂住。
	if cfg.Timeout == 0 {
		cfg.Timeout = 5 * time.Second
	}
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	if _, ok := cfg.Params["charset"]; !ok {
		cfg.Params["charset"] = "utf8mb4"
	}

	sqlDB, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}

	sqlDB.SetMaxOpenConns(25)
	sqlDB.SetMaxIdleConns(10)
	sqlDB.SetConnMaxLifetime(30 * time.Minute)
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)

	if err := waitReady(ctx, sqlDB, cfg.Addr); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	db := &DB{DB: sqlDB}
	if err := migrate(ctx, db, migrationsDir); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	slog.Info("MySQL 已连接", "addr", cfg.Addr, "database", cfg.DBName)
	return db, nil
}

// waitReady 处理「应用先启动、数据库后就绪」的常见容器启动顺序。
func waitReady(ctx context.Context, db *sql.DB, addr string) error {
	deadline := time.Now().Add(60 * time.Second)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := db.PingContext(pingCtx)
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("数据库不可用: %w", err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("等待数据库就绪超时（%s）: %w", addr, err)
		}
		slog.Warn("等待 MySQL 就绪", "addr", addr, "error", err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("数据库不可用: %w", err)
		case <-time.After(2 * time.Second):
		}
	}
}

// RedactDSN 返回可安全写进日志的 DSN 摘要（不含密码）。
func RedactDSN(dsn string) string {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return "<invalid MYSQL_DSN>"
	}
	return fmt.Sprintf("%s@%s/%s", cfg.User, cfg.Addr, cfg.DBName)
}

// WithWriteGuard checks ownership under the same transaction lock as each business write.
type guardKey struct{}
type writeGuard func(context.Context, *sql.Tx) error

func WithWriteGuard(ctx context.Context, guard func(context.Context, *sql.Tx) error) context.Context {
	return context.WithValue(ctx, guardKey{}, writeGuard(guard))
}

func (d *DB) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if ctx.Value(guardKey{}) == nil {
		return d.DB.ExecContext(ctx, query, args...)
	}
	var result sql.Result
	err := d.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		result, err = tx.ExecContext(ctx, query, args...)
		return err
	})
	return result, err
}

// Tx 在一个事务里执行 fn，出错自动回滚。
// 业务层不需要知道 SQL 细节，只声明「这一段要么全成、要么全不成」。
func (d *DB) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启事务失败: %w", err)
	}

	defer tx.Rollback()
	if guard, ok := ctx.Value(guardKey{}).(writeGuard); ok {
		if err := guard(ctx, tx); err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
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

package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// TryAdvisoryLock 使用 MySQL GET_LOCK(name, 0) 尝试获取跨副本互斥锁（非阻塞）。
//
// 锁绑定在单条连接上，因此会单独借出一条 *sql.Conn，直到调用方执行 release() 才归还。
// ok == false 表示其它副本正持有该锁，调用方应直接跳过本轮任务。
func (db *DB) TryAdvisoryLock(ctx context.Context, name string) (release func(), ok bool, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("获取分布式锁连接失败(%s): %w", name, err)
	}
	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, `SELECT GET_LOCK(?, 0)`, name).Scan(&got); err != nil {
		_ = conn.Close()
		return nil, false, fmt.Errorf("获取分布式锁失败(%s): %w", name, err)
	}
	if !got.Valid || got.Int64 != 1 {
		_ = conn.Close()
		return nil, false, nil
	}
	return func() {
		relCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(relCtx, `SELECT RELEASE_LOCK(?)`, name)
		_ = conn.Close()
	}, true, nil
}

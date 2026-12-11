package store

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 迁移文件从磁盘目录读取（默认 ./migrations，可用 MIGRATIONS_DIR 覆盖），
// 不编译进二进制。目录不存在时不阻止启动：生产部署靠手动执行
// sql/init.sql（全新）与 sql/update_sql.sql（升级）管理 schema；
// 本地开发如需自动迁移，自行建「编号_名称.sql」目录并指向 MIGRATIONS_DIR。

type migration struct {
	version int
	name    string
	sql     string
}

// migrate 按版本号顺序应用未执行的迁移。
//
// 与 SQLite 版本的区别：MySQL 的 DDL 会隐式提交，不能再把「整份迁移 + 版本记录」
// 包进一个事务里假装原子。这里改为逐条执行，全部成功后才记录版本；中途失败时
// 已执行的 DDL 会保留，人工修好后重跑即可（语句都写成幂等或只执行一次）。
//
// 多副本同时启动时用 MySQL 命名锁串行化迁移，避免两个实例同时建表。
func migrate(ctx context.Context, db *DB, dir string) error {
	if _, err := os.Stat(dir); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("访问迁移目录失败 %q: %w", dir, err)
		}
		// 手动管理模式：SQL 由部署方执行，目录不存在视为「不需要自动迁移」。
		slog.Warn("迁移目录不存在，跳过自动迁移（全新部署请先执行 sql/init.sql）", "dir", dir)
		return nil
	}

	unlock, err := acquireMigrationLock(ctx, db)
	if err != nil {
		return err
	}
	defer unlock()

	list, err := loadMigrations(dir)
	if err != nil {
		return err
	}

	if _, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    INT          NOT NULL,
			name       VARCHAR(191) NOT NULL,
			applied_at VARCHAR(40)  NOT NULL,
			PRIMARY KEY (version)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci
	`); err != nil {
		return fmt.Errorf("创建迁移记录表失败: %w", err)
	}

	applied, err := appliedVersions(ctx, db)
	if err != nil {
		return err
	}

	for _, m := range list {
		if _, ok := applied[m.version]; ok {
			continue
		}
		if err := applyMigration(ctx, db, m); err != nil {
			return err
		}
		slog.Info("migration applied", "version", m.version, "name", m.name)
	}
	return nil
}

// acquireMigrationLock 用 MySQL 的 GET_LOCK 做跨进程互斥。
// 锁随连接释放，因此必须让 GET_LOCK 与 RELEASE_LOCK 走同一条连接：
// database/sql 不保证这一点，所以这里单独取一条连接，执行完再归还。
func acquireMigrationLock(ctx context.Context, db *DB) (func(), error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("获取迁移锁连接失败: %w", err)
	}

	var got int
	if err := conn.QueryRowContext(ctx, `SELECT GET_LOCK('ops_platform_schema_migration', 30)`).Scan(&got); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("获取迁移锁失败: %w", err)
	}
	if got != 1 {
		_ = conn.Close()
		return nil, fmt.Errorf("获取迁移锁超时：另一个实例可能正在执行迁移")
	}

	return func() {
		_, _ = conn.ExecContext(context.Background(), `SELECT RELEASE_LOCK('ops_platform_schema_migration')`)
		_ = conn.Close()
	}, nil
}

func applyMigration(ctx context.Context, db *DB, m migration) error {
	statements, err := splitStatements(m.sql)
	if err != nil {
		return fmt.Errorf("迁移 v%d(%s) 解析失败: %w", m.version, m.name, err)
	}
	for i, stmt := range statements {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("迁移 v%d(%s) 第 %d 条语句执行失败: %w", m.version, m.name, i+1, err)
		}
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
		m.version, m.name, time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("迁移 v%d 记录版本失败: %w", m.version, err)
	}
	return nil
}

func appliedVersions(ctx context.Context, db *DB) (map[int]struct{}, error) {
	rows, err := db.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("读取已应用迁移失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[int]struct{})
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("扫描迁移版本失败: %w", err)
		}
		out[v] = struct{}{}
	}
	return out, rows.Err()
}

// loadMigrations 解析迁移目录下的文件名，约定为 <4 位版本号>_<名称>.sql。
func loadMigrations(dir string) ([]migration, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读取迁移目录失败 %q: %w", dir, err)
	}

	list := make([]migration, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		base := strings.TrimSuffix(entry.Name(), ".sql")
		prefix, name, ok := strings.Cut(base, "_")
		if !ok {
			return nil, fmt.Errorf("迁移文件名不合规（应形如 0001_init.sql）: %s", entry.Name())
		}
		version, err := strconv.Atoi(prefix)
		if err != nil {
			return nil, fmt.Errorf("迁移文件版本号不是数字: %s", entry.Name())
		}
		body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("读取迁移文件失败: %s: %w", entry.Name(), err)
		}
		list = append(list, migration{version: version, name: name, sql: string(body)})
	}

	sort.Slice(list, func(i, j int) bool { return list[i].version < list[j].version })

	// 版本号重复会让「断点续跑」失去意义，启动时直接拒绝。
	for i := 1; i < len(list); i++ {
		if list[i].version == list[i-1].version {
			return nil, fmt.Errorf("迁移版本号重复: v%d", list[i].version)
		}
	}
	return list, nil
}

// splitStatements 把迁移文件切成单条语句。
//
// MySQL 驱动默认不允许一次执行多条语句（multiStatements），而 DDL 又会隐式提交，
// 所以逐条执行最可控。切分时识别单引号、双引号、反引号字符串以及三种注释，
// 避免把字符串里的分号或注释里的分号误当语句结束。
func splitStatements(sqlText string) ([]string, error) {
	var (
		out     []string
		current strings.Builder
		quote   rune // 0 表示不在字符串内
	)

	runes := []rune(sqlText)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]

		if quote != 0 {
			current.WriteRune(ch)
			if ch == '\\' && quote != '`' && i+1 < len(runes) {
				// MySQL 字符串支持反斜杠转义，连下一个字符一起吞掉。
				i++
				current.WriteRune(runes[i])
				continue
			}
			if ch == quote {
				// 连续两个引号是转义，不算结束。
				if i+1 < len(runes) && runes[i+1] == quote {
					i++
					current.WriteRune(runes[i])
					continue
				}
				quote = 0
			}
			continue
		}

		switch {
		case ch == '\'' || ch == '"' || ch == '`':
			quote = ch
			current.WriteRune(ch)

		case ch == '-' && i+1 < len(runes) && runes[i+1] == '-' &&
			(i+2 >= len(runes) || runes[i+2] == ' ' || runes[i+2] == '\t' || runes[i+2] == '\n' || runes[i+2] == '\r'):
			// -- 行注释：跳到行尾，不写入语句（MySQL 要求 -- 后跟空白）。
			for i < len(runes) && runes[i] != '\n' {
				i++
			}
			current.WriteRune('\n')

		case ch == '#':
			for i < len(runes) && runes[i] != '\n' {
				i++
			}
			current.WriteRune('\n')

		case ch == '/' && i+1 < len(runes) && runes[i+1] == '*':
			// 块注释：跳过，直到 */。
			i += 2
			for i+1 < len(runes) && !(runes[i] == '*' && runes[i+1] == '/') {
				i++
			}
			i++ // 停在 '/' 上，循环再 +1
			current.WriteRune('\n')

		case ch == ';':
			if stmt := strings.TrimSpace(current.String()); stmt != "" {
				out = append(out, stmt)
			}
			current.Reset()

		default:
			current.WriteRune(ch)
		}
	}

	if quote != 0 {
		return nil, fmt.Errorf("SQL 中存在未闭合的 %q 字符串", string(quote))
	}
	if stmt := strings.TrimSpace(current.String()); stmt != "" {
		out = append(out, stmt)
	}
	return out, nil
}

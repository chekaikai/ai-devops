// Command migrate-sqlite-to-mysql 把旧版 SQLite 库（data/platform.db）搬到外部 MySQL。
//
// 使用方式：
//
//	MYSQL_DSN='user:pass@tcp(127.0.0.1:3306)/ops_platform?charset=utf8mb4' \
//	  go run ./cmd/migrate-sqlite-to-mysql -sqlite ./data/platform.db
//
// 设计要点：
//   - 目标库 schema：先执行 sql/init.sql，或让 store.Open 按 MIGRATIONS_DIR 目录自动迁移，
//     本工具只搬数据；
//   - 按外键拓扑顺序逐表写入，父表先于子表；
//   - 写入前先统计源库孤儿行（外键指向不存在的父记录），这些行 MySQL 无法接收；
//   - 主键冲突视为「已存在」跳过，可安全重跑；外键拒绝视为孤儿跳过；
//     其他写入错误（截断、类型不符等）直接失败，不会被静默吞掉；
//   - release_events.seq 显式保留原值，SSE 的 Last-Event-ID 回放不断裂。
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
	_ "modernc.org/sqlite"

	"github.com/pcxx/ops-platform/internal/store"
)

// tableSpec 描述一张表的搬运规则。
// renames 处理 MySQL 保留字改名：SQLite 列 -> MySQL 列。其余列同名。
type tableSpec struct {
	name    string
	renames map[string]string
}

// 顺序即外键拓扑顺序：被引用的表必须排在前面。
var tables = []tableSpec{
	{name: "users"},
	{name: "refresh_tokens"},
	{name: "hosts"},
	{name: "services", renames: map[string]string{"key": "service_key"}},
	{name: "service_targets"},
	{name: "releases"},
	{name: "release_steps"},
	{name: "approvals"},
	{name: "configs"},
	{name: "config_deployments"},
	{name: "audit_logs"},
	{name: "jobs"},
	{name: "release_events"},
	{name: "integrations"},
	{name: "k8s_clusters"},
	{name: "prom_datasources"},
	{name: "monitor_panels"},
	{name: "aiops_findings"},
	{name: "image_registries"},
	{name: "aiops_models"},
	{name: "aiops_mcp_agents"},
	{name: "settings", renames: map[string]string{"key": "setting_key"}},
}

// fkRelation 对应 MySQL 基线里的外键约束。用于写入前在源库预检孤儿行：
// 旧 SQLite 没有真正开启外键约束，可能残留指向已删除父记录的子行，
// 这些行到 MySQL 会被外键拒绝，必须显式报出来，而不是悄悄少写。
type fkRelation struct {
	child     string
	childCol  string
	parent    string
	parentCol string
}

var fkRelations = []fkRelation{
	{child: "refresh_tokens", childCol: "user_id", parent: "users", parentCol: "id"},
	{child: "service_targets", childCol: "service_id", parent: "services", parentCol: "id"},
	{child: "releases", childCol: "service_id", parent: "services", parentCol: "id"},
	{child: "release_steps", childCol: "release_id", parent: "releases", parentCol: "id"},
	{child: "approvals", childCol: "release_id", parent: "releases", parentCol: "id"},
	{child: "configs", childCol: "service_id", parent: "services", parentCol: "id"},
	{child: "config_deployments", childCol: "config_id", parent: "configs", parentCol: "id"},
	{child: "monitor_panels", childCol: "datasource_id", parent: "prom_datasources", parentCol: "id"},
}

// migrationsDirDefault 返回迁移 SQL 目录：优先 MIGRATIONS_DIR，缺省 ./migrations。
func migrationsDirDefault() string {
	if v := strings.TrimSpace(os.Getenv("MIGRATIONS_DIR")); v != "" {
		return v
	}
	return "./migrations"
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "[迁移失败] %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	sqlitePath := flag.String("sqlite", "./data/platform.db", "旧 SQLite 数据库文件路径")
	mysqlDSN := flag.String("mysql", os.Getenv("MYSQL_DSN"), "目标 MySQL DSN（默认读 MYSQL_DSN）")
	migrationsDir := flag.String("migrations", migrationsDirDefault(), "迁移 SQL 目录（默认读 MIGRATIONS_DIR 或 ./migrations）")
	dryRun := flag.Bool("dry-run", false, "只统计行数，不写入 MySQL")
	flag.Parse()

	if *mysqlDSN == "" {
		return errors.New("未提供 MYSQL_DSN（-mysql 或环境变量）")
	}
	if _, err := os.Stat(*sqlitePath); err != nil {
		return fmt.Errorf("找不到 SQLite 文件 %s: %w", *sqlitePath, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	src, err := sql.Open("sqlite", "file:"+*sqlitePath+"?mode=ro")
	if err != nil {
		return fmt.Errorf("打开 SQLite 失败: %w", err)
	}
	defer func() { _ = src.Close() }()
	src.SetMaxOpenConns(1) // 只读迁移，单连接足够，也避免 WAL 下的可见性问题。
	if err := src.PingContext(ctx); err != nil {
		return fmt.Errorf("连接 SQLite 失败: %w", err)
	}

	dst, err := store.Open(ctx, *mysqlDSN, *migrationsDir)
	if err != nil {
		return fmt.Errorf("连接 MySQL 失败: %w", err)
	}
	defer func() { _ = dst.Close() }()

	fmt.Printf("源库: %s\n目标: %s\n\n", *sqlitePath, store.RedactDSN(*mysqlDSN))

	orphans, err := reportOrphans(ctx, src)
	if err != nil {
		return err
	}

	var total int64
	for _, spec := range tables {
		exists, err := sqliteTableExists(ctx, src, spec.name)
		if err != nil {
			return err
		}
		if !exists {
			fmt.Printf("- %-22s 源库无此表，跳过\n", spec.name)
			continue
		}

		srcCount, err := countRows(ctx, src, spec.name)
		if err != nil {
			return fmt.Errorf("统计 %s 行数失败: %w", spec.name, err)
		}
		if *dryRun {
			fmt.Printf("- %-22s 源库 %d 行（dry-run，未写入）\n", spec.name, srcCount)
			total += srcCount
			continue
		}

		copied, skipped, orphaned, err := copyTable(ctx, src, dst.DB, spec)
		if err != nil {
			return fmt.Errorf("迁移 %s 失败: %w", spec.name, err)
		}
		total += copied
		fmt.Printf("- %-22s 源库 %d 行，写入 %d 行，主键已存在 %d 行，外键孤儿 %d 行\n",
			spec.name, srcCount, copied, skipped, orphaned)
	}

	if *dryRun {
		fmt.Printf("\ndry-run 完成，源库共 %d 行。去掉 -dry-run 即可写入。\n", total)
		return nil
	}
	fmt.Printf("\n迁移完成，共写入 %d 行。\n", total)
	return verifyCounts(ctx, src, dst.DB, orphans)
}

// reportOrphans 在写入前统计源库里外键指向缺失父记录的行。
// SQLite 默认不强制外键，这些行到 MySQL 必然被拒绝；先报出来，
// 让「目标行数少于源库」有明确解释，而不是当成迁移丢失。
func reportOrphans(ctx context.Context, src *sql.DB) (map[string]int64, error) {
	fmt.Println("孤儿行预检（外键指向不存在的父记录）：")
	counts := make(map[string]int64, len(fkRelations))
	var total int64
	for _, rel := range fkRelations {
		ok, err := sqliteTableExists(ctx, src, rel.child)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		ok, err = sqliteTableExists(ctx, src, rel.parent)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}

		childCols, err := sqliteColumns(ctx, src, rel.child)
		if err != nil {
			return nil, err
		}
		parentCols, err := sqliteColumns(ctx, src, rel.parent)
		if err != nil {
			return nil, err
		}
		// 兼容更早的库结构：关系里引用的列不存在就跳过，不阻断迁移。
		if !containsString(childCols, rel.childCol) || !containsString(parentCols, rel.parentCol) {
			continue
		}

		query := fmt.Sprintf(
			"SELECT COUNT(*) FROM %s c LEFT JOIN %s p ON p.%s = c.%s "+
				"WHERE c.%s IS NOT NULL AND p.%s IS NULL",
			quoteMySQL(rel.child), quoteMySQL(rel.parent), quoteMySQL(rel.parentCol),
			quoteMySQL(rel.childCol), quoteMySQL(rel.childCol), quoteMySQL(rel.parentCol))
		var n int64
		if err := src.QueryRowContext(ctx, query).Scan(&n); err != nil {
			return nil, fmt.Errorf("统计 %s.%s 孤儿行失败: %w", rel.child, rel.childCol, err)
		}
		if n == 0 {
			continue
		}
		counts[rel.child] += n
		total += n
		fmt.Printf("- %-18s %-14s -> %-16s %-10s %d 行\n",
			rel.child, rel.childCol, rel.parent, rel.parentCol, n)
	}
	if total == 0 {
		fmt.Println("  未发现孤儿行。")
	} else {
		fmt.Printf("  共 %d 行无法写入 MySQL，迁移时跳过。\n", total)
	}
	fmt.Println()
	return counts, nil
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func sqliteTableExists(ctx context.Context, db *sql.DB, name string) (bool, error) {
	var n int
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("检查 SQLite 表 %s 失败: %w", name, err)
	}
	return n > 0, nil
}

func countRows(ctx context.Context, db *sql.DB, table string) (int64, error) {
	var n int64
	err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quoteMySQL(table)).Scan(&n)
	return n, err
}

// copyTable 复制一张表。
// 返回写入行数、因主键冲突跳过的行数、因外键缺失跳过的孤儿行数。
// 其他错误（例如字段截断）直接返回，不能靠 INSERT IGNORE 静默吞掉。
func copyTable(ctx context.Context, src *sql.DB, dst *sql.DB, spec tableSpec) (int64, int64, int64, error) {
	srcCols, err := sqliteColumns(ctx, src, spec.name)
	if err != nil {
		return 0, 0, 0, err
	}
	dstCols, err := mysqlColumns(ctx, dst, spec.name)
	if err != nil {
		return 0, 0, 0, err
	}

	var (
		selectExprs []string
		insertCols  []string
	)
	for _, col := range srcCols {
		target := col
		if mapped, ok := spec.renames[col]; ok {
			target = mapped
		}
		if _, ok := dstCols[target]; !ok {
			continue // 源库有、目标基线没有的列：忽略，避免整表失败。
		}
		selectExprs = append(selectExprs, quoteMySQL(col))
		insertCols = append(insertCols, quoteMySQL(target))
	}
	if len(insertCols) == 0 {
		return 0, 0, 0, fmt.Errorf("源表与目标表没有共同列")
	}

	selectSQL := fmt.Sprintf("SELECT %s FROM %s", strings.Join(selectExprs, ", "), quoteMySQL(spec.name))
	rows, err := src.QueryContext(ctx, selectSQL)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("读取源表失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(insertCols)), ", ")
	insertSQL := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		quoteMySQL(spec.name), strings.Join(insertCols, ", "), placeholders)

	tx, err := dst.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("开启目标事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, insertSQL)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("准备写入语句失败: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	var copied, skipped, orphaned int64
	for rows.Next() {
		values := make([]any, len(insertCols))
		ptrs := make([]any, len(insertCols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return 0, 0, 0, fmt.Errorf("扫描源表行失败: %w", err)
		}

		if _, err := stmt.ExecContext(ctx, values...); err != nil {
			var myErr *mysqlDriver.MySQLError
			if errors.As(err, &myErr) {
				switch myErr.Number {
				case 1062: // ER_DUP_ENTRY：目标已有同一主键，可安全重跑。
					skipped++
					continue
				case 1452: // ER_NO_REFERENCED_ROW_2：源库孤儿行，父记录不存在。
					orphaned++
					continue
				}
			}
			return 0, 0, 0, fmt.Errorf("写入目标表失败: %w", err)
		}
		copied++
	}
	if err := rows.Err(); err != nil {
		return 0, 0, 0, fmt.Errorf("读取源表失败: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, 0, fmt.Errorf("提交目标事务失败: %w", err)
	}
	return copied, skipped, orphaned, nil
}

func sqliteColumns(ctx context.Context, db *sql.DB, table string) ([]string, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+quoteMySQL(table)+")")
	if err != nil {
		return nil, fmt.Errorf("读取 SQLite 列失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []string
	for rows.Next() {
		var (
			cid        int
			name       string
			colType    string
			notNull    int
			defaultV   any
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &defaultV, &primaryKey); err != nil {
			return nil, fmt.Errorf("扫描 SQLite 列失败: %w", err)
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func mysqlColumns(ctx context.Context, db *sql.DB, table string) (map[string]struct{}, error) {
	rows, err := db.QueryContext(ctx, "SELECT * FROM "+quoteMySQL(table)+" LIMIT 0")
	if err != nil {
		return nil, fmt.Errorf("读取 MySQL 列失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := make(map[string]struct{}, len(cols))
	for _, c := range cols {
		out[c] = struct{}{}
	}
	return out, nil
}

// verifyCounts 打印源/目标行数对比。
// 目标行数可能更大（例如基线自带的示例仓库）；源库孤儿行会被外键挡下，
// 因此拿「源库行数 - 已确认孤儿数」作为目标下限来核对。
func verifyCounts(ctx context.Context, src, dst *sql.DB, orphans map[string]int64) error {
	fmt.Println("\n行数核对（源 SQLite / 目标 MySQL）：")
	for _, spec := range tables {
		exists, err := sqliteTableExists(ctx, src, spec.name)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		srcCount, err := countRows(ctx, src, spec.name)
		if err != nil {
			return err
		}
		dstCount, err := countRows(ctx, dst, spec.name)
		if err != nil {
			return err
		}

		expected := srcCount - orphans[spec.name]
		note := ""
		if n := orphans[spec.name]; n > 0 {
			note = fmt.Sprintf("  源库孤儿 %d 行已跳过", n)
		}
		if dstCount < expected {
			note += "  <-- 少于预期，请检查"
		}
		fmt.Printf("- %-22s 源 %-7d 目标 %-7d%s\n", spec.name, srcCount, dstCount, note)
	}
	return nil
}

// quoteMySQL 用反引号包住标识符。表名/列名全部来自固定清单或 SQLite 元数据，
// 仍然统一转义反引号，避免关键字（如 key）导致语法错误。
func quoteMySQL(ident string) string {
	return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
}

// Command seed-admin 在「全新空库」里创建第一个管理员。
//
// 旧数据从 SQLite 迁移过来时 users 表已经有人，本工具会直接跳过；
// 它只用于容器首次部署、数据库里一个账号都没有的场景。
//
//	docker compose exec app /app/seed-admin -email admin@pcxx.local -name 管理员 -password 'Admin@12345'
//
// 也可以只给环境变量 BOOTSTRAP_ADMIN_EMAIL / BOOTSTRAP_ADMIN_NAME /
// BOOTSTRAP_ADMIN_PASSWORD，口令从命令行传入会留在 shell history 里，生产环境建议用环境变量。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"github.com/pcxx/ops-platform/internal/clock"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "[创建管理员失败] %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	email := flag.String("email", envOr("BOOTSTRAP_ADMIN_EMAIL", "admin@pcxx.local"), "管理员邮箱")
	name := flag.String("name", envOr("BOOTSTRAP_ADMIN_NAME", "平台管理员"), "管理员姓名")
	password := flag.String("password", os.Getenv("BOOTSTRAP_ADMIN_PASSWORD"), "管理员密码（至少 8 位；建议用环境变量）")
	flag.Parse()

	*email = strings.ToLower(strings.TrimSpace(*email))
	*name = strings.TrimSpace(*name)
	if !strings.Contains(*email, "@") {
		return fmt.Errorf("邮箱格式不合法: %q", *email)
	}
	if *name == "" {
		return fmt.Errorf("管理员姓名不能为空")
	}
	if len([]rune(*password)) < 8 {
		return fmt.Errorf("密码至少 8 个字符（当前 %d）", len([]rune(*password)))
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	db, err := store.Open(ctx, cfg.DatabaseDSN, cfg.MigrationsDir)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return fmt.Errorf("统计现有账号失败: %w", err)
	}
	if count > 0 {
		fmt.Printf("users 表已有 %d 个账号，跳过种子创建。\n", count)
		return nil
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(*password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("生成密码摘要失败: %w", err)
	}

	const q = `INSERT INTO users (id, email, name, password_hash, role, created_at)
	           VALUES (?, ?, ?, ?, 'admin', ?)`
	if _, err := db.ExecContext(ctx, q, uuid.NewString(), *email, *name, string(hash), clock.Now()); err != nil {
		return fmt.Errorf("写入管理员账号失败: %w", err)
	}

	fmt.Printf("管理员已创建：%s（角色 admin）\n", *email)
	return nil
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

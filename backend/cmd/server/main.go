// Command server 是运维发布平台的 API 服务入口。
//
// 启动顺序刻意如此：配置校验 → 日志 → 数据库与迁移 → 业务装配 → 开始监听。
// 任何一步失败都直接退出并打印原因，不允许「带病启动」。
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pcxx/ops-platform/internal/app"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/logging"
	"github.com/pcxx/ops-platform/internal/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "[启动失败] %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	log := logging.New(cfg.LogLevel, cfg.Env)
	log.Info("配置加载完成",
		"env", cfg.Env,
		"database", store.RedactDSN(cfg.DatabaseDSN),
		"metricsBackend", cfg.Adapters.Metrics.Backend,
		"configDeployBackend", cfg.Adapters.ConfigDeploy.Backend,
	)

	// 启动阶段给数据库 75 秒：store.Open 内部会以 2 秒间隔等待 MySQL 就绪
	// （容器编排下数据库往往比应用晚启动），这里只作为最终上限。
	bootCtx, cancelBoot := context.WithTimeout(context.Background(), 75*time.Second)
	defer cancelBoot()

	db, err := store.Open(bootCtx, cfg.DatabaseDSN, cfg.MigrationsDir)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	application, err := app.New(cfg, db, log)
	if err != nil {
		return err
	}
	// defer 顺序：先停后台任务，再关数据库（Close 在 db.Close 之后注册，先执行）。
	defer application.Close()

	// 启动期一次性任务：把历史的明文 SSH 密码加密。
	// 必须赶在开始监听之前完成，否则会有请求读到明文。
	if err := application.Bootstrap(bootCtx); err != nil {
		return fmt.Errorf("启动初始化失败: %w", err)
	}

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           application.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// 读完整个请求（含 body）的上限，避免慢速连接长期占用 goroutine。
		// SSE 只写不读，请求 body 在开始推流前已读完，不受此限制。
		ReadTimeout: 30 * time.Second,
		// 不设 WriteTimeout：SSE 与 WebSocket 是长连接，
		// 由各 handler 自己用 context 控制生命周期。
		IdleTimeout: 120 * time.Second,
	}

	// 优雅退出：收到信号后停止接新连接，给在途请求 20 秒收尾。
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		sig := <-sigCh
		log.Info("收到退出信号，开始优雅关闭", "signal", sig.String())

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Error("优雅关闭超时，强制退出", "error", err)
		}
	}()

	log.Info("HTTP 服务已启动", "addr", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("监听失败: %w", err)
	}

	<-shutdownDone
	log.Info("服务已停止")
	return nil
}

package app

import (
	"bufio"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/modules/artifacts"
	"github.com/pcxx/ops-platform/internal/modules/auth"
)

func (a *App) buildRouter() http.Handler {
	r := chi.NewRouter()

	r.Use(httpapi.RequestContext)
	r.Use(httpapi.Recoverer)
	r.Use(httpapi.SecurityHeaders(a.cfg.IsProduction()))
	r.Use(httpapi.CORS(a.cfg.CORSOrigins))
	r.Use(accessLog(a.log))

	// /health 只反映进程存活；/ready 才验证依赖可用。
	// 这两个语义必须分开，否则数据库挂了会被负载均衡当成「实例健康」继续打流量。
	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		httpapi.WriteJSON(w, http.StatusOK, map[string]any{
			"status":    "ok",
			"uptimeSec": int(time.Since(a.started).Seconds()),
			"metrics":   a.metricsSvc.Source(),
			"runtime":   "go",
		})
	})

	r.Get("/ready", func(w http.ResponseWriter, r *http.Request) {
		if err := a.db.Healthy(r.Context()); err != nil {
			httpapi.WriteJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status":  "not_ready",
				"message": err.Error(),
			})
			return
		}
		httpapi.WriteJSON(w, http.StatusOK, map[string]any{"status": "ready"})
	})

	r.Route("/api", func(api chi.Router) {
		api.Post("/v1/webhooks/gitlab/{pipelineID}", a.pipelineHandler.PipelineGitLabWebhook)
		api.Post("/v1/webhooks/gitlab", a.pipelineHandler.GitLabWebhook(os.Getenv("PIPELINE_GITLAB_SECRET"), os.Getenv("PIPELINE_GITLAB_PROJECT_ID"), os.Getenv("PIPELINE_GITLAB_PIPELINE_ID"), os.Getenv("PIPELINE_GITLAB_REF")))
		api.Post("/v1/webhooks/git/{pipelineID}", a.pipelineHandler.GitPushWebhook())

		// 认证路由必须挂在全局鉴权之前：登录/刷新本身不需要登录态。
		api.Mount("/auth", a.authHandler.Routes())

		// 终端 WebSocket 用一次性票据鉴权，不能走 JWT 中间件
		// （浏览器 WebSocket API 无法设置 Authorization 头）。
		api.Get("/terminal", a.terminalService.HandleWS)
		// Pod 终端同理：票据由 /api/k8s/{id}/pods/{pod}/exec-ticket 签发。
		api.Get("/k8s-terminal", a.k8sHandler.HandleExecWS)
		// 容器终端：票据由 /api/docker/hosts/{id}/containers/{cid}/exec-ticket 签发。
		api.Get("/docker-terminal", a.dockerSvc.HandleExecWS)

		// 制品下载：虚拟机部署时匿名拉取（curl），不能走 JWT。
		// 安全性由 URL 里的 HMAC 签名 + 过期时间保证。
		if a.artifactStore != nil {
			artifactHandler := artifacts.NewHandler(a.artifactStore)
			api.Get("/artifacts/{path}", artifactHandler.Download)
		}

		// 其余全部接口都要登录。
		api.Group(func(protected chi.Router) {
			protected.Use(auth.RequireAuth(a.authService))

			protected.Mount("/hosts", a.hostHandler.Routes())
			protected.Mount("/services", a.catalogHandler.Routes())
			protected.Mount("/releases", a.releaseHandler.Routes())
			protected.Mount("/approvals", a.releaseHandler.ApprovalRoutes())
			protected.Mount("/configs", a.configHandler.Routes())
			protected.Mount("/audit", a.auditHandler.Routes())
			protected.Mount("/dashboard", a.dashboardHandler.Routes())
			protected.Mount("/integrations", a.integrationHandler.Routes())
			protected.Mount("/monitoring", a.monitorHandler.Routes())
			protected.Mount("/k8s", a.k8sHandler.Routes())
			protected.Mount("/docker", a.dockerHandler.Routes())
			protected.Mount("/aiops", a.aiopsHandler.Routes())
			protected.Mount("/assistant", a.assistantHandler.Routes())
			protected.Mount("/users", a.userHandler.Routes())
			protected.Mount("/registries", a.registryHandler.Routes())
			protected.Mount("/build-toolchains", a.toolchainHandler.Routes())
			protected.Mount("/settings", a.settingsHandler.Routes())
			protected.Mount("/pipelines", a.pipelineHandler.Routes())
			protected.Mount("/pipeline-executions", a.pipelineHandler.ExecutionRoutes())

			protected.Get("/ping", func(w http.ResponseWriter, r *http.Request) {
				user, _ := httpapi.UserFrom(r.Context())
				httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true, "user": user})
			})

			// API 文档：返回实际注册的路由表，路由变了文档自动同步。
			protected.Get("/api-docs", httpapi.NewAPIDocsHandler(r).List)

			// 下载中心：登录后浏览并下载平台构建产物（jar/war）。
			// 与 /api/artifacts/{path} 的匿名签名 URL 分开，避免签名过期后按钮失效。
			if a.artifactStore != nil {
				downloads := artifacts.NewHandler(a.artifactStore)
				protected.Get("/downloads", downloads.List)
				protected.Get("/downloads/file", downloads.File)
			}
		})
	})

	a.mountStatic(r)
	return r
}

// mountStatic 托管前端构建产物，让生产环境只需要一个二进制。
// 找不到 dist 时不报错：开发模式由 Vite dev server 提供前端。
func (a *App) mountStatic(r chi.Router) {
	dir := locateWebDist()
	if dir == "" {
		a.log.Warn("未找到 frontend/dist，仅提供 API；开发模式请用 Vite dev server")
		return
	}
	a.log.Info("前端静态资源已挂载", "dir", dir)

	fileServer := http.FileServer(http.Dir(dir))
	// Vite 产物文件名带内容哈希，可以放心长缓存；没有 Nginx 时这层头由 Go 直接给。
	r.Handle("/assets/*", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		fileServer.ServeHTTP(w, req)
	}))
	r.Get("/favicon.ico", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		http.ServeFile(w, req, filepath.Join(dir, "favicon.ico"))
	})

	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		// API 路径必须返回 JSON 错误，不能返回首页 HTML——
		// 否则前端把 HTML 当 JSON 解析，报错信息会变得莫名其妙。
		if strings.HasPrefix(req.URL.Path, "/api/") {
			httpapi.WriteError(w, req, apperr.NotFound("接口"))
			return
		}
		// index.html 不能缓存：否则前端发版后用户仍加载旧的 assets 引用。
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, req, filepath.Join(dir, "index.html"))
	})
}

// locateWebDist 依次尝试几个常见位置，兼容「从仓库根启动」「从 backend 启动」
// 以及容器镜像里把 dist 放在 /app/dist 的布局。
func locateWebDist() string {
	candidates := []string{"dist", "../devops-frontend/dist", "frontend/dist", "../frontend/dist"}
	for _, candidate := range candidates {
		info, err := os.Stat(filepath.Join(candidate, "index.html"))
		if err == nil && !info.IsDir() {
			abs, err := filepath.Abs(candidate)
			if err == nil {
				return abs
			}
			return candidate
		}
	}
	return ""
}

// accessLog 记录每次请求的结果与耗时，跳过健康检查以免刷屏。
func accessLog(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" || r.URL.Path == "/ready" {
				next.ServeHTTP(w, r)
				return
			}
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, r)

			log.Info("http",
				"method", r.Method,
				"path", r.URL.Path,
				"status", rec.status,
				"ms", time.Since(start).Milliseconds(),
				"requestId", httpapi.RequestIDFrom(r.Context()),
			)
		})
	}
}

// statusRecorder 捕获状态码，同时必须把底层 ResponseWriter 的高级能力透传出去。
//
// 这一点很容易踩坑：一旦包装成普通 ResponseWriter，
// WebSocket 升级就拿不到 http.Hijacker，会直接返回 501 Not Implemented；
// SSE 则拿不到 http.Flusher，日志会「攒着不发」。
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.wroteHeader {
		return
	}
	s.status = code
	s.wroteHeader = true
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap 让 http.ResponseController 能拿到底层 writer。
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Hijack 透传给底层连接，WebSocket 升级依赖它。
func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("底层 ResponseWriter 不支持 Hijack，无法升级为 WebSocket")
	}
	return hijacker.Hijack()
}

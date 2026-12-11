package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/pcxx/ops-platform/internal/identity"
)

type ctxKey int

const (
	ctxKeyRequestID ctxKey = iota
	ctxKeyUser
)

// RequestIDFrom 取当前请求的追踪 ID（没有则返回空串）。
func RequestIDFrom(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKeyRequestID).(string); ok {
		return v
	}
	return ""
}

// UserFrom 取当前请求的登录用户。未登录返回零值 + false。
func UserFrom(ctx context.Context) (identity.User, bool) {
	u, ok := ctx.Value(ctxKeyUser).(identity.User)
	return u, ok
}

// WithUser 把登录用户写入 context，供鉴权中间件之后的处理链使用。
func WithUser(ctx context.Context, user identity.User) context.Context {
	return context.WithValue(ctx, ctxKeyUser, user)
}

// RequestContext 为每个请求生成追踪 ID，并回写到响应头。
// 前端报错时会带回这个 ID，日志里能直接定位到那一次请求。
func RequestContext(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if id == "" {
			id = uuid.NewString()
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKeyRequestID, id)))
	})
}

// Recoverer 兜住 panic：一个请求的 bug 不该让整个进程退出。
func Recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("请求 panic",
					"method", r.Method,
					"path", r.URL.Path,
					"requestId", RequestIDFrom(r.Context()),
					"panic", rec,
					"stack", string(debug.Stack()),
				)
				WriteError(w, r, Internal("服务器内部错误", nil))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// SecurityHeaders 给所有响应补上基础安全头。
//
// 不设置完整 CSP：前端是本仓库的 SPA，静态资源、内联样式与 WebSocket
// 需要逐项放行，统一收紧很容易把页面打挂；这里只加与资源加载无关的
// frame-ancestors，防止页面被第三方站点内嵌（点击劫持）。
// HSTS 只在生产环境下发：本地 http 调试时下发会把浏览器锁死。
func SecurityHeaders(production bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
			h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
			h.Set("Content-Security-Policy", "frame-ancestors 'none'")
			if production {
				h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// CORS 按显式白名单放行跨域请求。
// 没有 Origin 头的请求（curl、服务端调用）直接放行——它们不经过浏览器同源策略。
func CORS(allowed []string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin == "" {
				next.ServeHTTP(w, r)
				return
			}
			if !slices.Contains(allowed, origin) {
				slog.Warn("CORS 来源被拒绝", "origin", origin, "path", r.URL.Path)
				WriteError(w, r, Forbidden("CORS 来源不在白名单"))
				return
			}

			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Set("Vary", "Origin")
			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS")
				h.Set("Access-Control-Allow-Headers", "Content-Type,Authorization,X-Request-Id")
				h.Set("Access-Control-Expose-Headers", "X-Request-Id")
				h.Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			h.Set("Access-Control-Expose-Headers", "X-Request-Id")
			next.ServeHTTP(w, r)
		})
	}
}

// RequireRole 是权限闸门，必须挂在 RequireAuth 之后。
func RequireRole(roles ...identity.Role) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, ok := UserFrom(r.Context())
			if !ok {
				WriteError(w, r, Unauthorized("请先登录"))
				return
			}
			if !slices.Contains(roles, user.Role) {
				WriteError(w, r, Forbidden("当前角色无权执行该操作"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Handler 是业务处理器签名：返回 error 由统一入口渲染，
// 避免每个 handler 重复写 if err != nil { http.Error(...) }。
type Handler func(w http.ResponseWriter, r *http.Request) error

// Wrap 把 Handler 适配成标准 http.HandlerFunc。
func Wrap(fn Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			WriteError(w, r, err)
		}
	}
}

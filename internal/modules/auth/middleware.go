package auth

import (
	"net/http"
	"strings"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
)

// RequireAuth 校验 Authorization 头里的 access token，并把操作者写入 context。
// 必须挂在所有业务路由之前。
func RequireAuth(svc *Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := bearerToken(r)
			if token == "" {
				httpapi.WriteError(w, r, apperr.Unauthorized("请先登录"))
				return
			}

			user, err := svc.Authenticate(r.Context(), token)
			if err != nil {
				httpapi.WriteError(w, r, err)
				return
			}

			next.ServeHTTP(w, r.WithContext(httpapi.WithUser(r.Context(), user)))
		})
	}
}

// bearerToken 从 Authorization 头提取令牌。
// 令牌只走请求头、绝不放 URL 查询参数——URL 会进浏览器历史、Nginx 日志和 Referer。
func bearerToken(r *http.Request) string {
	header := r.Header.Get("Authorization")
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

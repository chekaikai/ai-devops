package httpapi

import (
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
)

// RouteDoc 是 API 文档页展示的一条接口记录。
type RouteDoc struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Group  string `json:"group"`
	Public bool   `json:"public"`
}

// APIDocsHandler 通过遍历 chi 实际注册的路由生成接口清单。
//
// 不维护手写 OpenAPI：路由一改，文档立刻跟着变，不会出现「文档过期」。
// 代价是不含请求/响应字段说明，适合做接口速查与联调入口。
type APIDocsHandler struct {
	router chi.Routes
}

func NewAPIDocsHandler(router chi.Routes) *APIDocsHandler {
	return &APIDocsHandler{router: router}
}

// publicPrefixes 是不需要登录的接口前缀：登录/刷新，以及虚拟机/WS 使用的票据式入口。
var publicPrefixes = []string{
	"/api/auth/login",
	"/api/auth/refresh",
	"/api/artifacts/",
	"/api/terminal",
	"/api/k8s-terminal",
	"/api/docker-terminal",
}

func isPublicRoute(route string) bool {
	for _, prefix := range publicPrefixes {
		if strings.HasPrefix(route, prefix) {
			return true
		}
	}
	return false
}

// apiGroup 取 /api/ 后的第一段作为分组，例如 /api/hosts/{id} -> hosts。
func apiGroup(route string) string {
	rest := strings.TrimPrefix(route, "/api/")
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest = rest[:i]
	}
	if rest == "" || rest == "api-docs" {
		return "platform"
	}
	return rest
}

// List 处理 GET /api/api-docs。
func (h *APIDocsHandler) List(w http.ResponseWriter, r *http.Request) {
	routes := make([]RouteDoc, 0, 128)
	_ = chi.Walk(h.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, "/api/") {
			return nil
		}
		routes = append(routes, RouteDoc{
			Method: method,
			Path:   route,
			Group:  apiGroup(route),
			Public: isPublicRoute(route),
		})
		return nil
	})

	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Group != routes[j].Group {
			return routes[i].Group < routes[j].Group
		}
		if routes[i].Path != routes[j].Path {
			return routes[i].Path < routes[j].Path
		}
		return routes[i].Method < routes[j].Method
	})

	WriteJSON(w, http.StatusOK, map[string]any{"items": routes})
}

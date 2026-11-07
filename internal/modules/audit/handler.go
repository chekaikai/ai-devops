package audit

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

// Handler 暴露审计查询接口。审计只读，没有任何写入口：
// 记录由业务模块在操作发生时就地写入，绕过业务直接写审计没有意义。
type Handler struct {
	repo *Repository
}

func NewHandler(repo *Repository) *Handler { return &Handler{repo: repo} }

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	// 审计包含全员操作痕迹，只对管理员开放。
	r.Use(httpapi.RequireRole(identity.RoleAdmin))
	r.Get("/", httpapi.Wrap(h.list))
	return r
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()

	filter := Filter{
		ActorID:  strings.TrimSpace(q.Get("actorId")),
		Action:   strings.TrimSpace(q.Get("action")),
		TargetID: strings.TrimSpace(q.Get("targetId")),
	}

	if raw := q.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 200 {
			return apperr.Validation("limit 必须是 1-200 的整数", nil)
		}
		filter.Limit = limit
	}
	if raw := q.Get("offset"); raw != "" {
		offset, err := strconv.Atoi(raw)
		if err != nil || offset < 0 {
			return apperr.Validation("offset 必须是非负整数", nil)
		}
		filter.Offset = offset
	}

	items, total, err := h.repo.List(r.Context(), filter)
	if err != nil {
		return err
	}
	if items == nil {
		items = []Entry{}
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
	return nil
}

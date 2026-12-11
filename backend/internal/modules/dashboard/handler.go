// Package dashboard 只做聚合，不引入新的业务规则。
// 它的存在是为了让首页一次请求拿到全部 KPI，避免前端串行发五个请求。
package dashboard

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/modules/approvals"
	"github.com/pcxx/ops-platform/internal/modules/hosts"
	"github.com/pcxx/ops-platform/internal/modules/releases"
)

type Handler struct {
	hosts     *hosts.Service
	releases  *releases.Service
	approvals *approvals.Service
}

func NewHandler(hostSvc *hosts.Service, releaseSvc *releases.Service, approvalSvc *approvals.Service) *Handler {
	return &Handler{hosts: hostSvc, releases: releaseSvc, approvals: approvalSvc}
}

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Get("/overview", httpapi.Wrap(h.overview))
	return r
}

func (h *Handler) overview(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()

	overview, err := h.hosts.Overview(ctx, hosts.Filter{})
	if err != nil {
		return err
	}
	stats, err := h.releases.Stats(ctx)
	if err != nil {
		return err
	}
	pending, err := h.approvals.PendingCount(ctx)
	if err != nil {
		return err
	}
	recent, err := h.releases.List(ctx, releases.Filter{Limit: 6})
	if err != nil {
		return err
	}

	httpapi.WriteJSON(w, http.StatusOK, map[string]any{
		"hosts":          overview.Summary,
		"metricsMode":    overview.MetricsMode,
		"metricsSource":  overview.MetricsSource,
		"releases":       stats,
		"approvals":      map[string]any{"pending": pending},
		"recentReleases": recent,
	})
	return nil
}

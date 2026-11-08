package catalog

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

// Handler 是服务目录的 HTTP 入口。
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Get("/", httpapi.Wrap(h.list))
	r.Route("/{serviceID}", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.detail))
		sub.Get("/bindings", httpapi.Wrap(h.bindings))
		sub.With(httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)).
			Put("/bindings", httpapi.Wrap(h.updateBindings))
		sub.With(httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)).
			Patch("/", httpapi.Wrap(h.updateMeta))
		sub.With(httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)).
			Patch("/build-config", httpapi.Wrap(h.updateBuildConfig))
	})
	return r
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.List(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) detail(w http.ResponseWriter, r *http.Request) error {
	view, err := h.svc.Detail(r.Context(), chi.URLParam(r, "serviceID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"service": view})
	return nil
}

func (h *Handler) updateMeta(w http.ResponseWriter, r *http.Request) error {
	var in MetaInput
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	view, err := h.svc.UpdateMeta(r.Context(), chi.URLParam(r, "serviceID"), in)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"service": view})
	return nil
}

func (h *Handler) updateBuildConfig(w http.ResponseWriter, r *http.Request) error {
	var in BuildConfigInput
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	view, err := h.svc.UpdateBuildConfig(r.Context(), chi.URLParam(r, "serviceID"), in)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"service": view})
	return nil
}

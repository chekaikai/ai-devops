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
	// 发布表单的分支下拉：按服务保存的仓库地址 / 凭据读取远端分支。
	// 放在 /{serviceID} 之前声明，静态路径优先，不会被当成服务 ID。
	r.Get("/branches", httpapi.Wrap(h.branches))
	// 发布表单支持“直接输入新服务名”：前端先建目录实体，再建发布单。
	r.With(httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)).
		Post("/", httpapi.Wrap(h.create))
	r.Route("/{serviceID}", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.detail))
		sub.Get("/bindings", httpapi.Wrap(h.bindings))
		// 删除服务目录条目；发布历史一并清理，避免 releases 外键阻塞删除。
		sub.With(httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)).
			Delete("/", httpapi.Wrap(h.remove))
		sub.With(httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)).
			Put("/bindings", httpapi.Wrap(h.updateBindings))
		// 环境目标（prod / staging / test 主机组）在服务目录里维护。
		sub.With(httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)).
			Put("/targets", httpapi.Wrap(h.updateTargets))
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

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var in CreateInput
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Create(r.Context(), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"service": view})
	return nil
}

func (h *Handler) branches(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.ListBranches(r.Context(),
		r.URL.Query().Get("serviceId"), r.URL.Query().Get("repoUrl"))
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

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) error {
	if err := h.svc.Delete(r.Context(), chi.URLParam(r, "serviceID")); err != nil {
		return err
	}
	httpapi.WriteNoContent(w)
	return nil
}

func (h *Handler) updateTargets(w http.ResponseWriter, r *http.Request) error {
	var in []TargetInput
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	view, err := h.svc.SetTargets(r.Context(), chi.URLParam(r, "serviceID"), in)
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

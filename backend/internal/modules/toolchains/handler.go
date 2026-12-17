package toolchains

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Routes 挂载在 /api/build-toolchains。
//
// 读对所有登录用户开放：服务构建配置的下拉要读语言清单。
// 写只给管理员：工具链决定所有服务的编译环境，改错会波及全平台。
func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	admin := httpapi.RequireRole(identity.RoleAdmin)

	r.Get("/", httpapi.Wrap(h.list))
	r.Get("/options", httpapi.Wrap(h.options))
	r.With(admin).Post("/", httpapi.Wrap(h.create))

	r.Route("/{toolchainID}", func(sub chi.Router) {
		sub.With(admin).Put("/", httpapi.Wrap(h.update))
		sub.With(admin).Delete("/", httpapi.Wrap(h.remove))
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

func (h *Handler) options(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.Options(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var in Input
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Create(r.Context(), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"toolchain": view})
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	var in Input
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Update(r.Context(), chi.URLParam(r, "toolchainID"), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"toolchain": view})
	return nil
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Delete(r.Context(), chi.URLParam(r, "toolchainID"), actor); err != nil {
		return err
	}
	httpapi.WriteNoContent(w)
	return nil
}

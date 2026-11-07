package users

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Routes 全部接口都要求管理员角色：用户与权限是最高敏感度操作。
func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(httpapi.RequireRole(identity.RoleAdmin))

	r.Get("/", httpapi.Wrap(h.list))
	r.Post("/", httpapi.Wrap(h.create))

	r.Route("/{userID}", func(sub chi.Router) {
		sub.Patch("/", httpapi.Wrap(h.update))
		sub.Delete("/", httpapi.Wrap(h.remove))
		sub.Post("/password", httpapi.Wrap(h.resetPassword))
	})
	return r
}

type createRequest struct {
	Email    string `json:"email"`
	Name     string `json:"name"`
	Password string `json:"password"`
	Role     string `json:"role"`
}

type updateRequest struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

type passwordRequest struct {
	Password string `json:"password"`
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
	var in createRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Create(r.Context(), CreateInput{
		Email: in.Email, Name: in.Name, Password: in.Password, Role: in.Role,
	}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"user": view})
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	var in updateRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Update(r.Context(), chi.URLParam(r, "userID"),
		UpdateInput{Name: in.Name, Email: in.Email, Role: in.Role}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"user": view})
	return nil
}

func (h *Handler) resetPassword(w http.ResponseWriter, r *http.Request) error {
	var in passwordRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.ResetPassword(r.Context(), chi.URLParam(r, "userID"), in.Password, actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Delete(r.Context(), chi.URLParam(r, "userID"), actor); err != nil {
		return err
	}
	httpapi.WriteNoContent(w)
	return nil
}

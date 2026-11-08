package settings

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Routes 读取对所有登录用户开放；写入仅管理员。
func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Get("/", httpapi.Wrap(h.get))
	r.Patch("/", httpapi.Wrap(h.update))
	r.Post("/test-notify", httpapi.Wrap(h.testNotify))
	return r
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) error {
	view, err := h.svc.Get(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, view)
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	var in UpdateInput
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if !actor.Role.CanWrite() && actor.Role != identity.RoleAdmin {
		return httpapi.Forbidden("仅管理员可修改全局设置")
	}
	if err := h.svc.Update(r.Context(), in, actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) testNotify(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if !actor.Role.CanWrite() && actor.Role != identity.RoleAdmin {
		return httpapi.Forbidden("仅管理员可发送测试通知")
	}
	var in struct {
		Channel string `json:"channel"`
	}
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	if err := h.svc.TestNotification(r.Context(), in.Channel); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

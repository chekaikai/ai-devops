package assistant

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

// Handler 是对话助手的 HTTP 入口。
type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Get("/status", httpapi.Wrap(h.status))
	r.Get("/models", httpapi.Wrap(h.models))
	r.Post("/chat", httpapi.Wrap(h.chat))
	// 变更执行：令牌一次性、绑定发起人，且只有管理员与运维可用。
	r.With(httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)).
		Post("/actions", httpapi.Wrap(h.executeAction))
	return r
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) error {
	st := h.svc.Status(r.Context())
	st.WriteEnabled = h.svc.writeEnabled(r.Context())
	if actor, ok := httpapi.UserFrom(r.Context()); ok {
		st.CanWrite = actor.Role.CanWrite()
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"status": st})
	return nil
}

func (h *Handler) models(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.Models(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) chat(w http.ResponseWriter, r *http.Request) error {
	var in ChatRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())

	reply, err := h.svc.Chat(r.Context(), in, actor)
	if err != nil {
		return err
	}
	if len(in.Messages) > 0 {
		h.svc.record(r.Context(), actor, in.Messages[len(in.Messages)-1].Content, reply.Tools)
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"reply": reply})
	return nil
}

type actionRequest struct {
	Token string `json:"token"`
}

// executeAction 确认执行一个待确认提案。
func (h *Handler) executeAction(w http.ResponseWriter, r *http.Request) error {
	var in actionRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	result, err := h.svc.ExecuteAction(r.Context(), in.Token, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"result": result})
	return nil
}

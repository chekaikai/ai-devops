package assistant

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/httpapi"
)

// Handler 是对话助手的 HTTP 入口。
type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Get("/status", httpapi.Wrap(h.status))
	r.Get("/models", httpapi.Wrap(h.models))
	r.Post("/chat", httpapi.Wrap(h.chat))
	return r
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) error {
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"status": h.svc.Status(r.Context())})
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

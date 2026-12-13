package aiops

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

type Handler struct {
	svc    *Service
	agents *AgentService
}

func NewHandler(svc *Service, agents *AgentService) *Handler {
	return &Handler{svc: svc, agents: agents}
}

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	write := httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)

	r.Get("/findings", httpapi.Wrap(h.list))
	r.Get("/stats", httpapi.Wrap(h.stats))
	r.Get("/rules", httpapi.Wrap(h.rules))
	r.Get("/last-run", httpapi.Wrap(h.lastRun))
	r.Get("/runs", httpapi.Wrap(h.listRuns))
	r.Get("/runs/{runID}", httpapi.Wrap(h.getRun))
	r.With(write).Post("/run", httpapi.Wrap(h.run))

	r.Route("/findings/{findingID}", func(sub chi.Router) {
		sub.With(write).Patch("/status", httpapi.Wrap(h.setStatus))
		sub.With(write).Post("/analyze", httpapi.Wrap(h.analyze))
	})

	// ── 智能体配置：自定义模型 + 自定义 MCP agent ──
	r.Route("/models", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.listModels))
		sub.With(write).Post("/", httpapi.Wrap(h.createModel))
		sub.Route("/{modelID}", func(m chi.Router) {
			m.With(write).Put("/", httpapi.Wrap(h.updateModel))
			m.With(write).Delete("/", httpapi.Wrap(h.deleteModel))
			m.With(write).Post("/test", httpapi.Wrap(h.testModel))
		})
	})

	r.Route("/mcp", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.listAgents))
		sub.With(write).Post("/", httpapi.Wrap(h.createAgent))
		sub.Route("/{agentID}", func(m chi.Router) {
			m.With(write).Put("/", httpapi.Wrap(h.updateAgent))
			m.With(write).Delete("/", httpapi.Wrap(h.deleteAgent))
			m.With(write).Post("/test", httpapi.Wrap(h.testAgent))
		})
	})
	return r
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	items, total, err := h.svc.List(r.Context(), Filter{
		Status: q.Get("status"), Severity: q.Get("severity"), Category: q.Get("category"),
		Limit: queryInt(r, "limit", 50), Offset: queryInt(r, "offset", 0),
	})
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
	return nil
}

func (h *Handler) stats(w http.ResponseWriter, r *http.Request) error {
	stats, err := h.svc.Stats(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"stats": stats})
	return nil
}

func (h *Handler) rules(w http.ResponseWriter, r *http.Request) error {
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"rules": h.svc.Rules()})
	return nil
}

func (h *Handler) lastRun(w http.ResponseWriter, r *http.Request) error {
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"run": h.svc.LastRun()})
	return nil
}

func (h *Handler) listRuns(w http.ResponseWriter, r *http.Request) error {
	items, total, err := h.svc.ListRuns(r.Context(), queryInt(r, "limit", 20), queryInt(r, "offset", 0))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
	return nil
}

func (h *Handler) getRun(w http.ResponseWriter, r *http.Request) error {
	item, err := h.svc.GetRun(r.Context(), chi.URLParam(r, "runID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"run": item})
	return nil
}

func (h *Handler) run(w http.ResponseWriter, r *http.Request) error {
	useLLM := r.URL.Query().Get("llm") != "false"
	var categories []string
	if raw := r.URL.Query().Get("categories"); raw != "" {
		categories = strings.Split(raw, ",")
	}
	result, err := h.svc.Run(r.Context(), useLLM, categories)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"run": result})
	return nil
}

func (h *Handler) setStatus(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Status string `json:"status"`
	}
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	item, err := h.svc.SetStatus(r.Context(), chi.URLParam(r, "findingID"), in.Status, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"finding": item})
	return nil
}

func (h *Handler) analyze(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	item, err := h.svc.AnalyzeOne(r.Context(), chi.URLParam(r, "findingID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"finding": item})
	return nil
}

func queryInt(r *http.Request, key string, fallback int) int {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return fallback
	}
	n := 0
	for _, c := range raw {
		if c < '0' || c > '9' {
			return fallback
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// ── 智能体配置处理器 ──────────────────────────────────────

type modelRequest struct {
	Name      string `json:"name"`
	BaseURL   string `json:"baseUrl"`
	APIKey    string `json:"apiKey"`
	Model     string `json:"model"`
	TimeoutMS int    `json:"timeoutMs"`
	IsDefault bool   `json:"isDefault"`
	Enabled   bool   `json:"enabled"`
}

type agentRequest struct {
	Name        string `json:"name"`
	Transport   string `json:"transport"`
	URL         string `json:"url"`
	Token       string `json:"token"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
}

func (h *Handler) listModels(w http.ResponseWriter, r *http.Request) error {
	items, err := h.agents.ListModels(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) createModel(w http.ResponseWriter, r *http.Request) error {
	var req modelRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	item, err := h.agents.CreateModel(r.Context(), modelInput(req))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"model": item})
	return nil
}

func (h *Handler) updateModel(w http.ResponseWriter, r *http.Request) error {
	var req modelRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	item, err := h.agents.UpdateModel(r.Context(), chi.URLParam(r, "modelID"), modelInput(req))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"model": item})
	return nil
}

func (h *Handler) deleteModel(w http.ResponseWriter, r *http.Request) error {
	if err := h.agents.DeleteModel(r.Context(), chi.URLParam(r, "modelID")); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) testModel(w http.ResponseWriter, r *http.Request) error {
	msg, err := h.agents.TestModel(r.Context(), chi.URLParam(r, "modelID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"message": msg})
	return nil
}

func (h *Handler) listAgents(w http.ResponseWriter, r *http.Request) error {
	items, err := h.agents.ListAgents(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) createAgent(w http.ResponseWriter, r *http.Request) error {
	var req agentRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	item, err := h.agents.CreateAgent(r.Context(), agentInput(req))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"agent": item})
	return nil
}

func (h *Handler) updateAgent(w http.ResponseWriter, r *http.Request) error {
	var req agentRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	item, err := h.agents.UpdateAgent(r.Context(), chi.URLParam(r, "agentID"), agentInput(req))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"agent": item})
	return nil
}

func (h *Handler) deleteAgent(w http.ResponseWriter, r *http.Request) error {
	if err := h.agents.DeleteAgent(r.Context(), chi.URLParam(r, "agentID")); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) testAgent(w http.ResponseWriter, r *http.Request) error {
	msg, err := h.agents.TestAgent(r.Context(), chi.URLParam(r, "agentID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"message": msg})
	return nil
}

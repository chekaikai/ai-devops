package monitoring

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	write := httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)

	r.Get("/screen", httpapi.Wrap(h.screen))
	r.Get("/hosts", httpapi.Wrap(h.hosts))
	r.Get("/datasources", httpapi.Wrap(h.listDatasources))
	r.Get("/panels", httpapi.Wrap(h.listPanels))
	r.Get("/query", httpapi.Wrap(h.query))

	r.With(write).Post("/datasources", httpapi.Wrap(h.createDatasource))
	r.With(write).Post("/panels", httpapi.Wrap(h.createPanel))

	r.Route("/datasources/{dsID}", func(sub chi.Router) {
		sub.With(write).Patch("/", httpapi.Wrap(h.updateDatasource))
		sub.With(write).Delete("/", httpapi.Wrap(h.deleteDatasource))
		sub.Post("/test", httpapi.Wrap(h.testDatasource))
	})
	r.Route("/panels/{panelID}", func(sub chi.Router) {
		sub.With(write).Patch("/", httpapi.Wrap(h.updatePanel))
		sub.With(write).Delete("/", httpapi.Wrap(h.deletePanel))
	})
	return r
}

type datasourceRequest struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	BaseURL   string `json:"baseUrl"`
	AuthType  string `json:"authType"`
	Username  string `json:"username"`
	Secret    string `json:"secret"`
	IsDefault bool   `json:"isDefault"`
	Enabled   bool   `json:"enabled"`
}

type panelRequest struct {
	DatasourceID string  `json:"datasourceId"`
	Title        string  `json:"title"`
	Query        string  `json:"query"`
	Unit         string  `json:"unit"`
	Kind         string  `json:"kind"`
	Span         int     `json:"span"`
	Sort         int     `json:"sort"`
	Warn         float64 `json:"warn"`
	Crit         float64 `json:"crit"`
}

func (h *Handler) screen(w http.ResponseWriter, r *http.Request) error {
	data, err := h.svc.BigScreenData(r.Context(), r.URL.Query().Get("host"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"screen": data})
	return nil
}

func (h *Handler) hosts(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.HostValues(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) listDatasources(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.ListDatasources(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) listPanels(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.ListPanels(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) query(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.QueryExpr(r.Context(),
		r.URL.Query().Get("datasourceId"), r.URL.Query().Get("query"), r.URL.Query().Get("mode"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func decodeDatasource(r *http.Request) (DatasourceInput, error) {
	var in datasourceRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return DatasourceInput{}, err
	}
	return DatasourceInput(in), nil
}

func decodePanel(r *http.Request) (PanelInput, error) {
	var in panelRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return PanelInput{}, err
	}
	return PanelInput(in), nil
}

func (h *Handler) createDatasource(w http.ResponseWriter, r *http.Request) error {
	in, err := decodeDatasource(r)
	if err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.CreateDatasource(r.Context(), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"datasource": view})
	return nil
}

func (h *Handler) updateDatasource(w http.ResponseWriter, r *http.Request) error {
	in, err := decodeDatasource(r)
	if err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.UpdateDatasource(r.Context(), chi.URLParam(r, "dsID"), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"datasource": view})
	return nil
}

func (h *Handler) deleteDatasource(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.DeleteDatasource(r.Context(), chi.URLParam(r, "dsID"), actor); err != nil {
		return err
	}
	httpapi.WriteNoContent(w)
	return nil
}

func (h *Handler) testDatasource(w http.ResponseWriter, r *http.Request) error {
	result, err := h.svc.TestDatasource(r.Context(), chi.URLParam(r, "dsID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"result": result})
	return nil
}

func (h *Handler) createPanel(w http.ResponseWriter, r *http.Request) error {
	in, err := decodePanel(r)
	if err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.CreatePanel(r.Context(), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"panel": view})
	return nil
}

func (h *Handler) updatePanel(w http.ResponseWriter, r *http.Request) error {
	in, err := decodePanel(r)
	if err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.UpdatePanel(r.Context(), chi.URLParam(r, "panelID"), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"panel": view})
	return nil
}

func (h *Handler) deletePanel(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.DeletePanel(r.Context(), chi.URLParam(r, "panelID"), actor); err != nil {
		return err
	}
	httpapi.WriteNoContent(w)
	return nil
}

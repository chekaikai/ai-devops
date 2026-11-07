package k8s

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

	r.Get("/", httpapi.Wrap(h.list))
	r.With(write).Post("/", httpapi.Wrap(h.create))

	r.Route("/{clusterID}", func(sub chi.Router) {
		sub.Get("/summary", httpapi.Wrap(h.summary))
		sub.Get("/options", httpapi.Wrap(h.options))
		sub.Post("/test", httpapi.Wrap(h.test))
		sub.With(write).Patch("/", httpapi.Wrap(h.update))
		sub.With(write).Delete("/", httpapi.Wrap(h.remove))
		sub.With(write).Post("/deployments/{deployment}/scale", httpapi.Wrap(h.scale))
		sub.With(write).Post("/deployments/{deployment}/restart", httpapi.Wrap(h.restart))
	})
	return r
}

type clusterRequest struct {
	Name             string `json:"name"`
	APIServer        string `json:"apiServer"`
	AuthType         string `json:"authType"`
	Token            string `json:"token"`
	Kubeconfig       string `json:"kubeconfig"`
	CACert           string `json:"caCert"`
	SkipTLSVerify    bool   `json:"skipTlsVerify"`
	DefaultNamespace string `json:"defaultNamespace"`
	Enabled          bool   `json:"enabled"`
}

type scaleRequest struct {
	Namespace string `json:"namespace"`
	Replicas  int    `json:"replicas"`
}

type restartRequest struct {
	Namespace string `json:"namespace"`
}

func decodeCluster(r *http.Request) (ClusterInput, error) {
	var in clusterRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return ClusterInput{}, err
	}
	return ClusterInput{
		Name: in.Name, APIServer: in.APIServer, AuthType: in.AuthType,
		Token: in.Token, Kubeconfig: in.Kubeconfig, CACert: in.CACert,
		SkipTLSVerify: in.SkipTLSVerify, DefaultNamespace: in.DefaultNamespace, Enabled: in.Enabled,
	}, nil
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
	in, err := decodeCluster(r)
	if err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Create(r.Context(), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"cluster": view})
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	in, err := decodeCluster(r)
	if err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Update(r.Context(), chi.URLParam(r, "clusterID"), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"cluster": view})
	return nil
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Delete(r.Context(), chi.URLParam(r, "clusterID"), actor); err != nil {
		return err
	}
	httpapi.WriteNoContent(w)
	return nil
}

// options 给发布表单提供「集群里有哪些命名空间 / Deployment」的下拉数据。
func (h *Handler) options(w http.ResponseWriter, r *http.Request) error {
	namespaces, deployments, defaultNamespace, err := h.svc.Options(r.Context(), chi.URLParam(r, "clusterID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{
		"namespaces":       namespaces,
		"deployments":      deployments,
		"defaultNamespace": defaultNamespace,
	})
	return nil
}

func (h *Handler) test(w http.ResponseWriter, r *http.Request) error {
	result, err := h.svc.Test(r.Context(), chi.URLParam(r, "clusterID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"result": result})
	return nil
}

func (h *Handler) summary(w http.ResponseWriter, r *http.Request) error {
	data, err := h.svc.Summary(r.Context(), chi.URLParam(r, "clusterID"), r.URL.Query().Get("namespace"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"summary": data})
	return nil
}

func (h *Handler) scale(w http.ResponseWriter, r *http.Request) error {
	var in scaleRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Scale(r.Context(), chi.URLParam(r, "clusterID"), in.Namespace,
		chi.URLParam(r, "deployment"), in.Replicas, actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) restart(w http.ResponseWriter, r *http.Request) error {
	var in restartRequest
	// 允许空请求体：namespace 是可选的，前端常常直接 POST 不带头。
	_ = httpapi.DecodeJSON(r, &in)
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Restart(r.Context(), chi.URLParam(r, "clusterID"), in.Namespace,
		chi.URLParam(r, "deployment"), actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

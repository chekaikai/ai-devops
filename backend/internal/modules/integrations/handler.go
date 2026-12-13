package integrations

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

// Handler 是集成管理的 HTTP 入口。
// 只解析请求、取操作者、调用服务、写响应；不含任何业务判断。
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	write := httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)

	r.Get("/", httpapi.Wrap(h.list))
	r.With(write).Post("/", httpapi.Wrap(h.create))

	r.Route("/{integrationID}", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.detail))
		sub.With(write).Patch("/", httpapi.Wrap(h.update))
		sub.With(write).Delete("/", httpapi.Wrap(h.remove))
		// 连通性测试会真的去访问外部系统，viewer 也允许读，但不能新增删除。
		sub.Post("/test", httpapi.Wrap(h.test))
		// 查看已保存的凭据明文：只允许管理员，且每次查看都落审计。
		sub.With(httpapi.RequireRole(identity.RoleAdmin)).Get("/secret", httpapi.Wrap(h.revealSecret))
		sub.Get("/jobs", httpapi.Wrap(h.jobs))
		sub.Get("/projects", httpapi.Wrap(h.projects))
		sub.Get("/branches", httpapi.Wrap(h.branches))
		sub.Get("/commits", httpapi.Wrap(h.commits))
	})
	return r
}

type createRequest struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	BaseURL   string `json:"baseUrl"`
	Username  string `json:"username"`
	Secret    string `json:"secret"`
	VerifySSL *bool  `json:"verifySsl"`
	Enabled   *bool  `json:"enabled"`
}

type updateRequest struct {
	Name      *string `json:"name"`
	BaseURL   *string `json:"baseUrl"`
	Username  *string `json:"username"`
	Secret    *string `json:"secret"`
	VerifySSL *bool   `json:"verifySsl"`
	Enabled   *bool   `json:"enabled"`
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.List(r.Context(), r.URL.Query().Get("kind"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) detail(w http.ResponseWriter, r *http.Request) error {
	view, err := h.svc.Detail(r.Context(), chi.URLParam(r, "integrationID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"integration": view})
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var in createRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	verifySSL, enabled := true, true
	if in.VerifySSL != nil {
		verifySSL = *in.VerifySSL
	}
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Create(r.Context(), CreateInput{
		Kind: in.Kind, Name: in.Name, BaseURL: in.BaseURL,
		Username: in.Username, Secret: in.Secret,
		VerifySSL: verifySSL, Enabled: enabled,
	}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"integration": view})
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	var in updateRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Update(r.Context(), chi.URLParam(r, "integrationID"), UpdateInput(in), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"integration": view})
	return nil
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Remove(r.Context(), chi.URLParam(r, "integrationID"), actor); err != nil {
		return err
	}
	httpapi.WriteNoContent(w)
	return nil
}

func (h *Handler) test(w http.ResponseWriter, r *http.Request) error {
	result, err := h.svc.Test(r.Context(), chi.URLParam(r, "integrationID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"result": result})
	return nil
}

// revealSecret 返回集成凭据明文，供「编辑集成」时核对。
// 只有管理员能拿到，并且每次查看都会写一条审计。
func (h *Handler) revealSecret(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	secret, err := h.svc.RevealSecret(r.Context(), chi.URLParam(r, "integrationID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"secret": secret})
	return nil
}

func (h *Handler) jobs(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.JenkinsJobs(r.Context(), chi.URLParam(r, "integrationID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) projects(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.GitLabProjects(r.Context(), chi.URLParam(r, "integrationID"), r.URL.Query().Get("search"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) branches(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.GitLabBranches(r.Context(), chi.URLParam(r, "integrationID"), r.URL.Query().Get("project"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) commits(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.GitLabCommits(r.Context(), chi.URLParam(r, "integrationID"),
		r.URL.Query().Get("project"), r.URL.Query().Get("branch"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

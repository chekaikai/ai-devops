package registries

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Routes 挂载在 /api/registries。
// /options 是静态路径，必须注册在 /{registryID} 之前，避免被当成仓库 ID。
func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	write := httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)

	r.Get("/", httpapi.Wrap(h.list))
	r.Get("/options", httpapi.Wrap(h.options))
	r.With(write).Post("/", httpapi.Wrap(h.create))

	r.Route("/{registryID}", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.detail))
		sub.Post("/test", httpapi.Wrap(h.test))
		sub.Get("/images", httpapi.Wrap(h.images))
		sub.Get("/tags", httpapi.Wrap(h.tags))
		sub.Get("/image-repo", httpapi.Wrap(h.imageRepo))
		// 查看已保存的仓库凭据明文：仅管理员，且每次查看落审计。
		sub.With(httpapi.RequireRole(identity.RoleAdmin)).Get("/secret", httpapi.Wrap(h.revealSecret))
		sub.With(write).Patch("/", httpapi.Wrap(h.update))
		sub.With(write).Delete("/", httpapi.Wrap(h.remove))
		sub.With(write).Post("/default", httpapi.Wrap(h.setDefault))
	})
	return r
}

type registryRequest struct {
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	URL         string `json:"url"`
	ImageHost   string `json:"imageHost"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	Project     string `json:"project"`
	InsecureTLS bool   `json:"insecureTls"`
	Enabled     *bool  `json:"enabled"`
}

func decodeInput(r *http.Request) (Input, error) {
	var in registryRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return Input{}, err
	}
	if len(in.Password) > 4096 || len(in.Name) > 256 {
		return Input{}, apperr.Validation("名称或凭据长度超出限制", nil)
	}
	return Input{
		Name: in.Name, Kind: in.Kind, URL: in.URL, ImageHost: in.ImageHost,
		Username: in.Username, Password: in.Password, Project: in.Project,
		InsecureTLS: in.InsecureTLS,
		// 不传 enabled 时默认启用：新录入的仓库要是默认禁用，用户会以为配置没生效。
		Enabled: in.Enabled == nil || *in.Enabled,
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

func (h *Handler) options(w http.ResponseWriter, r *http.Request) error {
	data, err := h.svc.Options(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, data)
	return nil
}

func (h *Handler) detail(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.List(r.Context())
	if err != nil {
		return err
	}
	id := chi.URLParam(r, "registryID")
	for _, item := range items {
		if item.ID == id {
			httpapi.WriteJSON(w, http.StatusOK, map[string]any{"registry": item})
			return nil
		}
	}
	return apperr.NotFound("镜像仓库")
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	in, err := decodeInput(r)
	if err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Create(r.Context(), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"registry": view})
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	in, err := decodeInput(r)
	if err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Update(r.Context(), chi.URLParam(r, "registryID"), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"registry": view})
	return nil
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Delete(r.Context(), chi.URLParam(r, "registryID"), actor); err != nil {
		return err
	}
	httpapi.WriteNoContent(w)
	return nil
}

func (h *Handler) setDefault(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.SetDefault(r.Context(), chi.URLParam(r, "registryID"), actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) test(w http.ResponseWriter, r *http.Request) error {
	result, err := h.svc.Test(r.Context(), chi.URLParam(r, "registryID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"result": result})
	return nil
}

// revealSecret 返回仓库凭据明文，供「编辑镜像仓库」时核对当前配置。
// 只有管理员能拿到，并且每次查看都会写一条审计。
func (h *Handler) revealSecret(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	secret, err := h.svc.RevealSecret(r.Context(), chi.URLParam(r, "registryID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"secret": secret})
	return nil
}

func (h *Handler) images(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.Images(r.Context(), chi.URLParam(r, "registryID"), r.URL.Query().Get("keyword"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) tags(w http.ResponseWriter, r *http.Request) error {
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if repo == "" {
		return apperr.Validation("请指定镜像名（repo 参数）", nil)
	}
	items, err := h.svc.Tags(r.Context(), chi.URLParam(r, "registryID"), repo)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"repo": repo, "items": items})
	return nil
}

// imageRepo 给发布表单拼「域名/项目/服务名」，避免前端重复实现地址拼接规则。
func (h *Handler) imageRepo(w http.ResponseWriter, r *http.Request) error {
	service := strings.TrimSpace(r.URL.Query().Get("service"))
	if service == "" {
		return apperr.Validation("请指定服务标识（service 参数）", nil)
	}
	value, err := h.svc.ImageRepoFor(r.Context(), chi.URLParam(r, "registryID"), service)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"imageRepo": value})
	return nil
}

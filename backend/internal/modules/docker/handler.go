package docker

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

// Handler 是 docker 模块的 HTTP 入口。
type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	write := httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)

	r.Get("/hosts", httpapi.Wrap(h.list))
	r.With(write).Post("/hosts", httpapi.Wrap(h.create))

	r.Route("/hosts/{hostID}", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.detail))
		sub.With(write).Patch("/", httpapi.Wrap(h.update))
		sub.With(write).Delete("/", httpapi.Wrap(h.remove))
		sub.Post("/test", httpapi.Wrap(h.test))
		sub.Get("/summary", httpapi.Wrap(h.summary))

		sub.Get("/containers", httpapi.Wrap(h.containers))
		sub.Get("/containers/{containerID}/logs", httpapi.Wrap(h.containerLogs))
		sub.Get("/containers/{containerID}/inspect", httpapi.Wrap(h.containerInspect))
		sub.With(write).Post("/containers/{containerID}/action", httpapi.Wrap(h.containerAction))
		sub.With(write).Delete("/containers/{containerID}", httpapi.Wrap(h.removeContainer))
		sub.With(write).Post("/containers/{containerID}/exec-ticket", httpapi.Wrap(h.execTicket))

		sub.Get("/images", httpapi.Wrap(h.images))
		sub.With(write).Post("/images/remove", httpapi.Wrap(h.removeImages))
		sub.With(write).Post("/images/prune", httpapi.Wrap(h.pruneImages))
	})
	return r
}

type hostRequest struct {
	Name        string `json:"name"`
	IPAddress   string `json:"ipAddress"`
	SSHPort     int    `json:"sshPort"`
	SSHUser     string `json:"sshUser"`
	SSHPassword string `json:"sshPassword"`
	Description string `json:"description"`
}

func (in hostRequest) toInput() HostInput {
	return HostInput{
		Name: in.Name, IP: in.IPAddress, SSHPort: in.SSHPort,
		SSHUser: in.SSHUser, SSHPassword: in.SSHPassword, Description: in.Description,
	}
}

type actionRequest struct {
	Action string `json:"action"`
}

type removeContainerRequest struct {
	Force bool `json:"force"`
}

type imageRemoveRequest struct {
	IDs []string `json:"ids"`
}

type logResponse struct {
	Logs string `json:"logs"`
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.List(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) detail(w http.ResponseWriter, r *http.Request) error {
	row, err := h.svc.repo.FindByID(r.Context(), chi.URLParam(r, "hostID"))
	if err != nil {
		return mapRepoError(err)
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"host": toHostView(row)})
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var in hostRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Create(r.Context(), in.toInput(), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"host": view})
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	var in hostRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Update(r.Context(), chi.URLParam(r, "hostID"), in.toInput(), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"host": view})
	return nil
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Remove(r.Context(), chi.URLParam(r, "hostID"), actor); err != nil {
		return err
	}
	httpapi.WriteNoContent(w)
	return nil
}

func (h *Handler) test(w http.ResponseWriter, r *http.Request) error {
	result, err := h.svc.Test(r.Context(), chi.URLParam(r, "hostID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"result": result})
	return nil
}

func (h *Handler) summary(w http.ResponseWriter, r *http.Request) error {
	summary, err := h.svc.Summary(r.Context(), chi.URLParam(r, "hostID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"summary": summary})
	return nil
}

func (h *Handler) containers(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.Containers(r.Context(), chi.URLParam(r, "hostID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) containerAction(w http.ResponseWriter, r *http.Request) error {
	var in actionRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.ContainerAction(r.Context(), chi.URLParam(r, "hostID"), chi.URLParam(r, "containerID"), in.Action, actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) removeContainer(w http.ResponseWriter, r *http.Request) error {
	var in removeContainerRequest
	// 允许空请求体：前端直接 DELETE 时 force 默认 false。
	_ = httpapi.DecodeJSON(r, &in)
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.RemoveContainer(r.Context(), chi.URLParam(r, "hostID"), chi.URLParam(r, "containerID"), in.Force, actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) containerLogs(w http.ResponseWriter, r *http.Request) error {
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	logs, err := h.svc.ContainerLogs(r.Context(), chi.URLParam(r, "hostID"), chi.URLParam(r, "containerID"), tail)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, logResponse{Logs: logs})
	return nil
}

func (h *Handler) containerInspect(w http.ResponseWriter, r *http.Request) error {
	data, err := h.svc.ContainerInspect(r.Context(), chi.URLParam(r, "hostID"), chi.URLParam(r, "containerID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"inspect": data})
	return nil
}

func (h *Handler) execTicket(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.IssueExecTicket(r.Context(), chi.URLParam(r, "hostID"), chi.URLParam(r, "containerID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"ticket": view})
	return nil
}

func (h *Handler) images(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.Images(r.Context(), chi.URLParam(r, "hostID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) removeImages(w http.ResponseWriter, r *http.Request) error {
	var in imageRemoveRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.RemoveImages(r.Context(), chi.URLParam(r, "hostID"), in.IDs, actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) pruneImages(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	out, err := h.svc.PruneImages(r.Context(), chi.URLParam(r, "hostID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"output": out})
	return nil
}

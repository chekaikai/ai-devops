package k8s

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/coder/websocket"
	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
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
	// 草稿测试：用弹窗里还没保存的表单值试连，不落库。
	r.With(write).Post("/test", httpapi.Wrap(h.testDraft))

	r.Route("/{clusterID}", func(sub chi.Router) {
		sub.Get("/summary", httpapi.Wrap(h.summary))
		sub.Get("/options", httpapi.Wrap(h.options))
		sub.Post("/test", httpapi.Wrap(h.test))
		sub.With(write).Get("/config", httpapi.Wrap(h.config))
		sub.With(write).Patch("/", httpapi.Wrap(h.update))
		sub.With(write).Delete("/", httpapi.Wrap(h.remove))
		sub.With(write).Post("/deployments/{deployment}/scale", httpapi.Wrap(h.scale))
		sub.With(write).Post("/deployments/{deployment}/restart", httpapi.Wrap(h.restart))
		sub.Get("/deployments/{deployment}/yaml", httpapi.Wrap(h.deploymentYAML))

		sub.Get("/pods/{pod}/logs", httpapi.Wrap(h.podLogs))
		sub.With(write).Delete("/pods/{pod}", httpapi.Wrap(h.deletePod))
		sub.With(write).Post("/pods/{pod}/exec-ticket", httpapi.Wrap(h.execTicket))

		// 通用资源浏览器：内置资源与 CRD 自定义资源共用同一套接口。
		sub.Get("/resources/kinds", httpapi.Wrap(h.resourceKinds))
		sub.Get("/resources/{kind}", httpapi.Wrap(h.resources))
		sub.With(write).Post("/resources/{kind}", httpapi.Wrap(h.createResource))
		sub.Get("/resources/{kind}/{name}", httpapi.Wrap(h.resourceObject))
		sub.Get("/resources/{kind}/{name}/yaml", httpapi.Wrap(h.resourceYAML))
		sub.With(write).Put("/resources/{kind}/{name}", httpapi.Wrap(h.updateResource))
		// 图形化编辑工作负载：只改表单里的字段，其余配置由服务端从实时对象保留。
		sub.With(write).Put("/resources/{kind}/{name}/workload", httpapi.Wrap(h.updateWorkload))
		// 图形化编辑任意资源：前端提交改动字段（merge patch 语义），服务端合并后 PUT。
		sub.With(write).Put("/resources/{kind}/{name}/form", httpapi.Wrap(h.updateResourceForm))
		sub.With(write).Delete("/resources/{kind}/{name}", httpapi.Wrap(h.deleteResource))
		sub.With(write).Post("/resources/{kind}/{name}/scale", httpapi.Wrap(h.scaleResource))
		sub.With(write).Post("/resources/{kind}/{name}/restart", httpapi.Wrap(h.restartResource))
		sub.Get("/resources/{kind}/{name}/events", httpapi.Wrap(h.resourceEvents))
	})
	return r
}

type clusterRequest struct {
	Name             string `json:"name"`
	Description      string `json:"description"`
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

type execTicketRequest struct {
	Namespace string `json:"namespace"`
	Container string `json:"container"`
}

func decodeCluster(r *http.Request) (ClusterInput, error) {
	var in clusterRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return ClusterInput{}, err
	}
	return ClusterInput(in), nil
}

// draftTestRequest 是「草稿测试」的入参：表单字段 + 可选的已保存集群 ID。
type draftTestRequest struct {
	ClusterID string `json:"clusterId"`
	clusterRequest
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

func (h *Handler) testDraft(w http.ResponseWriter, r *http.Request) error {
	var in draftTestRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	result, err := h.svc.TestDraft(r.Context(), ClusterInput(in.clusterRequest), in.ClusterID)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"result": result})
	return nil
}

func (h *Handler) config(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	data, err := h.svc.Config(r.Context(), chi.URLParam(r, "clusterID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"config": data})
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

func (h *Handler) deploymentYAML(w http.ResponseWriter, r *http.Request) error {
	text, err := h.svc.DeploymentYAML(r.Context(), chi.URLParam(r, "clusterID"),
		r.URL.Query().Get("namespace"), chi.URLParam(r, "deployment"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"yaml": text})
	return nil
}

func (h *Handler) podLogs(w http.ResponseWriter, r *http.Request) error {
	tail := 300
	if raw := r.URL.Query().Get("tailLines"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			tail = n
		}
	}
	text, err := h.svc.PodLogs(r.Context(), chi.URLParam(r, "clusterID"),
		r.URL.Query().Get("namespace"), chi.URLParam(r, "pod"),
		r.URL.Query().Get("container"), tail)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"logs": text, "tailLines": tail})
	return nil
}

func (h *Handler) deletePod(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.DeletePod(r.Context(), chi.URLParam(r, "clusterID"),
		r.URL.Query().Get("namespace"), chi.URLParam(r, "pod"), actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) execTicket(w http.ResponseWriter, r *http.Request) error {
	var in execTicketRequest
	// namespace/container 都可省略；空 namespace 用集群默认值，空容器交给 K8s 选默认容器。
	_ = httpapi.DecodeJSON(r, &in)
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.IssueExecTicket(r.Context(), chi.URLParam(r, "clusterID"),
		in.Namespace, chi.URLParam(r, "pod"), in.Container, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ticket": view})
	return nil
}

// ── 通用资源浏览器 ───────────────────────────────────────────────

type yamlRequest struct {
	YAML string `json:"yaml"`
}

func (h *Handler) resourceKinds(w http.ResponseWriter, r *http.Request) error {
	kinds, warnings, err := h.svc.ResourceKinds(r.Context(), chi.URLParam(r, "clusterID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"kinds": kinds, "warnings": warnings})
	return nil
}

func (h *Handler) resources(w http.ResponseWriter, r *http.Request) error {
	list, err := h.svc.Resources(r.Context(), chi.URLParam(r, "clusterID"), chi.URLParam(r, "kind"),
		r.URL.Query().Get("namespace"), r.URL.Query().Get("labelSelector"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"list": list})
	return nil
}

func (h *Handler) resourceObject(w http.ResponseWriter, r *http.Request) error {
	obj, err := h.svc.ResourceObject(r.Context(), chi.URLParam(r, "clusterID"), chi.URLParam(r, "kind"),
		r.URL.Query().Get("namespace"), chi.URLParam(r, "name"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"object": obj})
	return nil
}

func (h *Handler) resourceYAML(w http.ResponseWriter, r *http.Request) error {
	text, err := h.svc.ResourceYAML(r.Context(), chi.URLParam(r, "clusterID"), chi.URLParam(r, "kind"),
		r.URL.Query().Get("namespace"), chi.URLParam(r, "name"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"yaml": text})
	return nil
}

func (h *Handler) createResource(w http.ResponseWriter, r *http.Request) error {
	var in yamlRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	name, err := h.svc.CreateResource(r.Context(), chi.URLParam(r, "clusterID"), chi.URLParam(r, "kind"),
		r.URL.Query().Get("namespace"), in.YAML, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"name": name})
	return nil
}

func (h *Handler) updateResource(w http.ResponseWriter, r *http.Request) error {
	var in yamlRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.UpdateResource(r.Context(), chi.URLParam(r, "clusterID"), chi.URLParam(r, "kind"),
		r.URL.Query().Get("namespace"), chi.URLParam(r, "name"), in.YAML, actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

// workloadRequest 是图形化编辑的请求体：WorkloadForm 的字段直接平铺在顶层，
// namespace 走查询参数（与 YAML 编辑保持一致）。
type workloadRequest struct {
	WorkloadForm
}

func (h *Handler) updateWorkload(w http.ResponseWriter, r *http.Request) error {
	var in workloadRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.UpdateWorkload(r.Context(), chi.URLParam(r, "clusterID"), chi.URLParam(r, "kind"),
		r.URL.Query().Get("namespace"), chi.URLParam(r, "name"), in.WorkloadForm, actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) updateResourceForm(w http.ResponseWriter, r *http.Request) error {
	var patch map[string]any
	if err := httpapi.DecodeJSON(r, &patch); err != nil {
		return err
	}
	// 这几类是请求体本身的问题，按 400 返回：包成上游错误会让前端以为是集群故障。
	if len(patch) == 0 {
		return apperr.Validation("没有需要更新的字段", nil)
	}
	if _, ok := patch["apiVersion"]; ok {
		return apperr.Validation("图形化编辑不支持修改 apiVersion，请改用 YAML 编辑", nil)
	}
	if _, ok := patch["kind"]; ok {
		return apperr.Validation("图形化编辑不支持修改 kind，请改用 YAML 编辑", nil)
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.UpdateResourceForm(r.Context(), chi.URLParam(r, "clusterID"), chi.URLParam(r, "kind"),
		r.URL.Query().Get("namespace"), chi.URLParam(r, "name"), patch, actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) deleteResource(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.DeleteResource(r.Context(), chi.URLParam(r, "clusterID"), chi.URLParam(r, "kind"),
		r.URL.Query().Get("namespace"), chi.URLParam(r, "name"), actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) scaleResource(w http.ResponseWriter, r *http.Request) error {
	var in scaleRequest
	if err := httpapi.DecodeJSON(r, &in); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.ScaleResource(r.Context(), chi.URLParam(r, "clusterID"), chi.URLParam(r, "kind"),
		in.Namespace, chi.URLParam(r, "name"), in.Replicas, actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) restartResource(w http.ResponseWriter, r *http.Request) error {
	var in restartRequest
	_ = httpapi.DecodeJSON(r, &in)
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.RestartResource(r.Context(), chi.URLParam(r, "clusterID"), chi.URLParam(r, "kind"),
		in.Namespace, chi.URLParam(r, "name"), actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) resourceEvents(w http.ResponseWriter, r *http.Request) error {
	events, err := h.svc.ResourceEvents(r.Context(), chi.URLParam(r, "clusterID"), chi.URLParam(r, "kind"),
		r.URL.Query().Get("namespace"), chi.URLParam(r, "name"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"events": events})
	return nil
}

// HandleExecWS 不在 JWT 中间件之后注册：WS 握手无法携带 Authorization，
// 鉴权由普通 HTTP 接口签发的一次性票据完成，与 SSH 终端保持同一套模型。
func (h *Handler) HandleExecWS(w http.ResponseWriter, r *http.Request) {
	entry, ticketOK := h.svc.ConsumeExecTicket(r.URL.Query().Get("ticket"))

	// 只认一次性票据，不依赖 cookie，跳过 Origin 校验不会扩大攻击面。
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		h.svc.log.Warn("Pod 终端 WebSocket 升级失败", "error", err)
		return
	}
	defer conn.CloseNow()

	if !ticketOK {
		raw, _ := json.Marshal(map[string]string{
			"type":    "error",
			"message": "连接票据无效或已过期（60 秒内有效），请重新点击「进入 Pod」",
		})
		_ = conn.Write(r.Context(), websocket.MessageText, raw)
		_ = conn.Close(websocket.StatusPolicyViolation, "invalid ticket")
		return
	}
	h.svc.RunExecSession(r.Context(), conn, entry)
}

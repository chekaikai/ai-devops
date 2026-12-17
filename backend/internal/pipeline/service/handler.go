package service

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

// Handler 是流水线的 HTTP 入口。
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Routes 挂载在 /api/pipelines。
func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	write := httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)
	admin := httpapi.RequireRole(identity.RoleAdmin)

	// /plugins、/yaml/*、/import 是静态路径，必须注册在 /{pipelineID} 之前。
	r.Get("/plugins", httpapi.Wrap(h.plugins))
	r.Get("/", httpapi.Wrap(h.list))
	r.With(write).Post("/", httpapi.Wrap(h.create))
	r.Post("/yaml/parse", httpapi.Wrap(h.parseYAML))
	r.Post("/yaml/render", httpapi.Wrap(h.renderYAML))
	r.With(write).Post("/import", httpapi.Wrap(h.importFromGit))
	r.Get("/approvals", httpapi.Wrap(h.approvals))

	r.Route("/{pipelineID}", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.detail))
		sub.With(write).Put("/", httpapi.Wrap(h.update))
		sub.With(admin).Delete("/", httpapi.Wrap(h.remove))
		sub.With(write).Post("/sync", httpapi.Wrap(h.sync))
		sub.With(admin).Get("/gitlab", httpapi.Wrap(h.gitlabSettings))
		sub.With(admin).Put("/gitlab", httpapi.Wrap(h.gitlabSettings))
		sub.Get("/versions", httpapi.Wrap(h.versions))
		sub.Get("/versions/{version}", httpapi.Wrap(h.version))
		sub.Get("/versions/{version}/yaml", httpapi.Wrap(h.versionYAML))
		sub.Get("/variables", httpapi.Wrap(h.variables))
		sub.With(write).Put("/variables", httpapi.Wrap(h.saveVariables))
		sub.Get("/executions", httpapi.Wrap(h.executions))
		sub.With(write).Post("/executions", httpapi.Wrap(h.run))
	})
	return r
}

// ExecutionRoutes 挂载在 /api/pipeline-executions。
// 单独挂载而不是嵌在流水线下：审批人通常从「待办」进入某一次执行，
// 而不关心它属于哪条流水线；URL 里带 pipelineID 反而要多查一次。
func (h *Handler) ExecutionRoutes() chi.Router {
	r := chi.NewRouter()
	write := httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)
	decide := httpapi.RequireRole(identity.RoleAdmin, identity.RoleApprover)

	r.Get("/", httpapi.Wrap(h.executions))
	r.Route("/{executionID}", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.execution))
		sub.With(write).Post("/cancel", httpapi.Wrap(h.cancel))
		sub.With(write).Post("/rollback", httpapi.Wrap(h.rollback))
		sub.With(write).Post("/retry", httpapi.Wrap(h.retry))
		sub.With(decide).Post("/approve", httpapi.Wrap(h.approve))
		sub.With(decide).Post("/reject", httpapi.Wrap(h.reject))
		sub.Get("/events", httpapi.Wrap(h.events))
		sub.Get("/stream", httpapi.Wrap(h.stream))
		sub.Get("/logs", httpapi.Wrap(h.logs))
		sub.Post("/diagnose", httpapi.Wrap(h.diagnose))
	})
	return r
}

// ── 请求体 ──────────────────────────────────────────────────

type pipelineRequest struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Enabled     *bool            `json:"enabled"`
	Note        string           `json:"note"`
	Definition  model.Definition `json:"definition"`
	// YAML 非空时优先按 YAML 解析，Definition 被忽略（双 Tab 编辑器以 YAML 为准提交）。
	YAML   string       `json:"yaml"`
	Source *SourceInput `json:"source"`
}

type yamlRequest struct {
	YAML string `json:"yaml"`
}

type renderRequest struct {
	Definition model.Definition `json:"definition"`
}

type importRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Enabled     *bool  `json:"enabled"`
	ServiceID   string `json:"serviceId"`
	Branch      string `json:"branch"`
	Path        string `json:"path"`
	Note        string `json:"note"`
}

type runRequest struct {
	Version   int               `json:"version"`
	Variables map[string]string `json:"variables"`
	Trigger   string            `json:"trigger"`
}

type variableRequest struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
}

type variablesRequest struct {
	Items []variableRequest `json:"items"`
}

type approvalRequest struct {
	StepKey string `json:"stepKey"`
	Comment string `json:"comment"`
}

// ── 流水线 ──────────────────────────────────────────────────

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	items, err := h.svc.List(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

// approvals 汇总全部流水线的审批记录，供「审批中心」统一处理。
func (h *Handler) approvals(w http.ResponseWriter, r *http.Request) error {
	result, err := h.svc.ListApprovals(r.Context(), r.URL.Query().Get("status"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, result)
	return nil
}

func (h *Handler) plugins(w http.ResponseWriter, r *http.Request) error {
	items := h.svc.PluginList()
	if items == nil {
		items = []plugins.Metadata{}
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var req pipelineRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	detail, err := h.svc.Create(r.Context(), PipelineInput{
		Name: req.Name, Description: req.Description, Enabled: req.Enabled,
		Definition: req.Definition, YAML: req.YAML, Source: req.Source, Note: req.Note,
	}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"pipeline": detail})
	return nil
}

func (h *Handler) detail(w http.ResponseWriter, r *http.Request) error {
	detail, err := h.svc.Get(r.Context(), chi.URLParam(r, "pipelineID"))
	if err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if !actor.Role.CanWrite() {
		detail.WebhookToken = ""
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"pipeline": detail})
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	var req pipelineRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	detail, err := h.svc.Update(r.Context(), chi.URLParam(r, "pipelineID"), PipelineInput{
		Name: req.Name, Description: req.Description, Enabled: req.Enabled,
		Definition: req.Definition, YAML: req.YAML, Source: req.Source, Note: req.Note,
	}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"pipeline": detail})
	return nil
}

func (h *Handler) parseYAML(w http.ResponseWriter, r *http.Request) error {
	var req yamlRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	result, err := h.svc.ParseYAML(req.YAML)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{
		"name":        result.Name,
		"description": result.Description,
		"definition":  result.Definition,
	})
	return nil
}

func (h *Handler) renderYAML(w http.ResponseWriter, r *http.Request) error {
	var req renderRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	text, err := h.svc.RenderYAML(req.Definition)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"yaml": text})
	return nil
}

func (h *Handler) importFromGit(w http.ResponseWriter, r *http.Request) error {
	var req importRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	detail, err := h.svc.ImportFromGit(r.Context(), ImportInput{
		Name: req.Name, Description: req.Description, Enabled: req.Enabled,
		ServiceID: req.ServiceID, Branch: req.Branch, Path: req.Path, Note: req.Note,
	}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"pipeline": detail})
	return nil
}

func (h *Handler) sync(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	detail, err := h.svc.SyncFromGit(r.Context(), chi.URLParam(r, "pipelineID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"pipeline": detail})
	return nil
}

func (h *Handler) versionYAML(w http.ResponseWriter, r *http.Request) error {
	raw := chi.URLParam(r, "version")
	version, err := strconv.Atoi(raw)
	if err != nil || version <= 0 {
		return apperr.Validation("版本号必须是正整数", nil)
	}
	text, err := h.svc.VersionYAML(r.Context(), chi.URLParam(r, "pipelineID"), version)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"yaml": text})
	return nil
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Delete(r.Context(), chi.URLParam(r, "pipelineID"), actor); err != nil {
		return err
	}
	httpapi.WriteNoContent(w)
	return nil
}

func (h *Handler) versions(w http.ResponseWriter, r *http.Request) error {
	// 复用详情里的版本列表；版本多时也不会超过几十条。
	detail, err := h.svc.Get(r.Context(), chi.URLParam(r, "pipelineID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": detail.Versions})
	return nil
}

func (h *Handler) version(w http.ResponseWriter, r *http.Request) error {
	raw := chi.URLParam(r, "version")
	version, err := strconv.Atoi(raw)
	if err != nil || version <= 0 {
		return apperr.Validation("版本号必须是正整数", nil)
	}
	def, _, err := h.svc.VersionDefinition(r.Context(), chi.URLParam(r, "pipelineID"), version)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"definition": def})
	return nil
}

func (h *Handler) variables(w http.ResponseWriter, r *http.Request) error {
	detail, err := h.svc.Get(r.Context(), chi.URLParam(r, "pipelineID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": detail.Variables})
	return nil
}

func (h *Handler) saveVariables(w http.ResponseWriter, r *http.Request) error {
	var req variablesRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	vars := make([]model.Variable, 0, len(req.Items))
	for _, item := range req.Items {
		vars = append(vars, model.Variable{Key: item.Key, Value: item.Value, Secret: item.Secret})
	}
	actor, _ := httpapi.UserFrom(r.Context())
	items, err := h.svc.SetVariables(r.Context(), chi.URLParam(r, "pipelineID"), vars, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) executions(w http.ResponseWriter, r *http.Request) error {
	pipelineID := chi.URLParam(r, "pipelineID")
	if pipelineID == "" {
		pipelineID = strings.TrimSpace(r.URL.Query().Get("pipelineId"))
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := h.svc.Executions(r.Context(), pipelineID, limit)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) run(w http.ResponseWriter, r *http.Request) error {
	var req runRequest
	// 允许空请求体：按最新版本、默认变量直接跑一次是常见操作。
	if r.ContentLength > 0 {
		if err := httpapi.DecodeJSON(r, &req); err != nil {
			return err
		}
	}
	actor, _ := httpapi.UserFrom(r.Context())
	ex, err := h.svc.Run(r.Context(), chi.URLParam(r, "pipelineID"), RunInput{
		Version: req.Version, Variables: req.Variables, Trigger: req.Trigger,
	}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusAccepted, map[string]any{"execution": ex})
	return nil
}

// ── 执行 ────────────────────────────────────────────────────

func (h *Handler) execution(w http.ResponseWriter, r *http.Request) error {
	detail, err := h.svc.Execution(r.Context(), chi.URLParam(r, "executionID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"execution": detail})
	return nil
}

func (h *Handler) cancel(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Cancel(r.Context(), chi.URLParam(r, "executionID"), actor); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) rollback(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		StepKey string `json:"stepKey"`
	}
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	ex, err := h.svc.Rollback(r.Context(), chi.URLParam(r, "executionID"), req.StepKey, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusAccepted, map[string]any{"execution": ex})
	return nil
}

func (h *Handler) retry(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	ex, err := h.svc.Retry(r.Context(), chi.URLParam(r, "executionID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusAccepted, map[string]any{"execution": ex})
	return nil
}

func (h *Handler) approve(w http.ResponseWriter, r *http.Request) error {
	var req approvalRequest
	if r.ContentLength > 0 {
		if err := httpapi.DecodeJSON(r, &req); err != nil {
			return err
		}
	}
	if strings.TrimSpace(req.StepKey) == "" {
		return apperr.Validation("缺少步骤 key", nil)
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Approve(r.Context(), chi.URLParam(r, "executionID"), req.StepKey, actor, req.Comment); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) reject(w http.ResponseWriter, r *http.Request) error {
	var req approvalRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	if strings.TrimSpace(req.StepKey) == "" {
		return apperr.Validation("缺少步骤 key", nil)
	}
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Reject(r.Context(), chi.URLParam(r, "executionID"), req.StepKey, actor, req.Comment); err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (h *Handler) events(w http.ResponseWriter, r *http.Request) error {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := h.svc.Events(r.Context(), chi.URLParam(r, "executionID"), after, limit)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) stream(w http.ResponseWriter, r *http.Request) error {
	var lastID int64
	if raw := r.Header.Get("Last-Event-ID"); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil {
			lastID = parsed
		}
	} else if raw := r.URL.Query().Get("last_event_id"); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil {
			lastID = parsed
		}
	}
	if err := h.svc.Stream(r.Context(), chi.URLParam(r, "executionID"), lastID, w); err != nil {
		return err
	}
	return nil
}

func (h *Handler) logs(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := chi.URLParam(r, "executionID")
	step := r.URL.Query().Get("step")
	if _, err := h.svc.repo.LoadExecution(ctx, id); err != nil {
		return err
	}
	publisher := h.svc.repo.Publisher()
	through, err := publisher.LastID(ctx, id)
	if err != nil {
		return err
	}
	page, err := publisher.LogPage(ctx, id, step, 0, through)
	if err != nil {
		return err
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=pipeline.log")
	w.WriteHeader(http.StatusOK)
	for len(page) > 0 {
		for _, event := range page {
			if _, err := fmt.Fprintf(w, "[%s] %s: %s\n", event.CreatedAt, event.StepKey, event.Message); err != nil {
				return nil
			}

		}
		if len(page) < 500 {
			return nil
		}
		page, err = publisher.LogPage(ctx, id, step, page[len(page)-1].ID, through)
		if err != nil {
			return nil
		}
	}
	return nil
}

func (h *Handler) diagnose(w http.ResponseWriter, r *http.Request) error {
	res, err := h.svc.Diagnose(r.Context(), chi.URLParam(r, "executionID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, res)
	return nil
}

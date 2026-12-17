package releases

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/deploy"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
	"github.com/pcxx/ops-platform/internal/modules/approvals"
)

var envPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func validEnv(env string) bool {
	return envPattern.MatchString(strings.ToLower(strings.TrimSpace(env)))
}

// maxPipelineLen 限制存档的 Jenkinsfile 长度，防止把超大文本塞进发布单。
const maxPipelineLen = 64 * 1024

// Handler 是发布与审批的 HTTP 入口。
type Handler struct {
	svc       *Service
	approvals *approvals.Service
	events    *EventStore
}

func NewHandler(svc *Service, approvalSvc *approvals.Service, events *EventStore) *Handler {
	return &Handler{svc: svc, approvals: approvalSvc, events: events}
}

// Routes 挂载在 /api/releases。
func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	write := httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)

	r.Get("/history", httpapi.Wrap(h.history))
	r.Get("/stats", httpapi.Wrap(h.stats))
	r.Get("/latest", httpapi.Wrap(h.latest))
	// 发布表单里的 Jenkinsfile 预览：按当前参数实时渲染，不落库。
	r.Get("/pipeline-script", httpapi.Wrap(h.pipelineScript))
	r.Get("/", httpapi.Wrap(h.list))
	r.With(write).Post("/", httpapi.Wrap(h.create))
	// 一键重新发布：静态路径必须先注册，避免被 /{releaseID} 抢先匹配。
	r.With(write).Post("/redeploy", httpapi.Wrap(h.redeployByService))

	r.Route("/{releaseID}", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.detail))
		sub.With(write).Post("/retry", httpapi.Wrap(h.retry))
		sub.With(write).Post("/cancel", httpapi.Wrap(h.cancel))
		sub.With(write).Delete("/", httpapi.Wrap(h.remove))
		sub.With(write).Post("/redeploy", httpapi.Wrap(h.redeploy))
		sub.With(write).Post("/rollback", httpapi.Wrap(h.rollback))
		sub.Get("/stream", httpapi.Wrap(h.stream))
	})
	return r
}

// ApprovalRoutes 挂载在 /api/approvals。
//
// 为什么不放进 approvals 包：审批决策要驱动发布状态机，
// 若 approvals 包反向 import releases 就会形成循环依赖。
// 让 releases（依赖 approvals 仓储）统一提供入口，依赖方向始终单向。
func (h *Handler) ApprovalRoutes() chi.Router {
	r := chi.NewRouter()
	decide := httpapi.RequireRole(identity.RoleAdmin, identity.RoleApprover)

	r.Get("/", httpapi.Wrap(h.listApprovals))
	r.With(decide).Post("/{approvalID}/approve", httpapi.Wrap(h.approve))
	r.With(decide).Post("/{approvalID}/reject", httpapi.Wrap(h.reject))
	return r
}

// ── 请求体 ──────────────────────────────────────────────────

type createRequest struct {
	ServiceID string         `json:"serviceId"`
	Env       string         `json:"env"`
	Version   string         `json:"version"`
	Branch    string         `json:"branch"`
	Target    *deploy.Target `json:"target"`
	// Image 直接指定本次要部署的镜像（含 tag）。
	// K8s 发布会把「归档版本号」和「镜像 tag」分开：版本号用于审计，
	// 镜像 tag 取工作负载当前值（可能是 latest），由这个字段带过来。
	Image     string `json:"image"`
	DryRun    *bool  `json:"dryRun"`
	SkipBuild *bool  `json:"skipBuild"`
	// Pipeline 是用户在表单里编辑过的 Jenkinsfile；空串 = 平台默认生成。
	Pipeline string `json:"pipeline"`
	// Language 是本次发布选定的语言（java / node / python / go / other）：
	// 决定用哪套通用流水线模板，空串按服务目录的 runtime 解释。
	Language string `json:"language"`
	// ApprovalChain 是多级会签链的级名（如 ["运营审批","安全审批"]）；空为单级。
	ApprovalChain []string `json:"approvalChain"`
	// GrayWeights 是灰度放量序列（百分比，如 [10,50,100]）；空为不灰度。
	GrayWeights []int `json:"grayWeights"`
}

// redeployRequest 是一键重新发布的入参。所有字段都可省略：
// 默认沿用模板发布单的配置，只有显式传值才覆盖。
type redeployRequest struct {
	ServiceID  string `json:"serviceId"`
	Env        string `json:"env"`
	Version    string `json:"version"`
	RegistryID string `json:"registryId"`
	// Image 是「立即发布」里选中的完整镜像（仓库/镜像:tag）。
	// 不传则沿用模板发布单记录过的镜像。
	Image string `json:"image"`
	// Target 只覆盖模板目标的部分字段：K8s 每次发布要重新选
	// 命名空间与服务名称，其余坐标沿用模板。
	Target    *deploy.Target `json:"target"`
	DryRun    *bool          `json:"dryRun"`
	SkipBuild *bool          `json:"skipBuild"`
	// Pipeline 覆盖本次 Jenkinsfile；nil 沿用模板，空串回平台默认。
	Pipeline *string `json:"pipeline"`
}

type decisionRequest struct {
	Comment string `json:"comment"`
}

// ── 处理器 ──────────────────────────────────────────────────

func (h *Handler) stats(w http.ResponseWriter, r *http.Request) error {
	stats, err := h.svc.Stats(r.Context())
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"stats": stats})
	return nil
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	filter := Filter{
		Status:    strings.TrimSpace(q.Get("status")),
		Env:       strings.TrimSpace(q.Get("env")),
		ServiceID: strings.TrimSpace(q.Get("serviceId")),
		Keyword:   strings.TrimSpace(q.Get("keyword")),
	}
	if raw := q.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 200 {
			return apperr.Validation("limit 必须是 1-200 的整数", nil)
		}
		filter.Limit = limit
	}
	if len(filter.Keyword) > 64 {
		return apperr.Validation("keyword 不能超过 64 个字符", nil)
	}

	items, err := h.svc.List(r.Context(), filter)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var req createRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}

	var problems []string
	if strings.TrimSpace(req.ServiceID) == "" {
		problems = append(problems, "请选择服务")
	}
	if !validEnv(req.Env) {
		problems = append(problems, "环境只能是 prod / staging / test")
	}
	// 版本号可以留空：源码构建发布由平台按提交时间自动生成镜像 tag，
	// 用户不需要再手选版本；显式填写时仍然校验格式。
	if v := strings.TrimSpace(req.Version); v != "" && !versionPattern.MatchString(v) {
		problems = append(problems, "版本号需形如 v1.4.2 或 1.4.2（留空则自动生成）")
	}
	if req.Branch == "" {
		req.Branch = "master"
	}
	if len(req.Branch) > 64 {
		problems = append(problems, "分支名不能超过 64 个字符")
	}
	image := strings.TrimSpace(req.Image)
	if image != "" {
		if err := deploy.ValidateImageReference(image); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if len(req.Pipeline) > maxPipelineLen {
		problems = append(problems, "Jenkinsfile 过长（不能超过 64KB）")
	}
	// 语言：只接受通用流水线模板覆盖的那几种（允许 spring / vue 这类别名）。
	// 空串表示这次没选，执行时按服务目录的 runtime 解释——因此这里不能被
	// NormalizeLanguage 的空值默认值（java）顶掉。
	language := strings.TrimSpace(req.Language)
	if language != "" {
		language = NormalizeLanguage(language)
	}
	if !ValidLanguage(req.Language) {
		problems = append(problems, "语言只能是 java / node / python / go / other")
	}
	if len(problems) > 0 {
		return apperr.Validation("参数校验失败", problems)
	}

	// 不显式传 dryRun 时一律按预演处理：真实发布必须是明确的、可追溯的操作。
	target := deploy.Target{Type: deploy.TypeVM}
	if req.Target != nil {
		target = *req.Target
		if target.Type == "" {
			target.Type = deploy.TypeVM
		}
	}
	dryRun := true
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	skipBuild := req.SkipBuild != nil && *req.SkipBuild

	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Create(r.Context(), CreateInput{
		ServiceID:     strings.TrimSpace(req.ServiceID),
		Env:           req.Env,
		Version:       strings.TrimSpace(req.Version),
		Branch:        strings.TrimSpace(req.Branch),
		Target:        target,
		DryRun:        dryRun,
		SkipBuild:     skipBuild,
		RegistryID:    strings.TrimSpace(target.RegistryID),
		Image:         image,
		Pipeline:      req.Pipeline,
		Language:      language,
		ApprovalChain: req.ApprovalChain,
		GrayWeights:   req.GrayWeights,
	}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"release": view})
	return nil
}

func (h *Handler) detail(w http.ResponseWriter, r *http.Request) error {
	view, err := h.svc.Detail(r.Context(), chi.URLParam(r, "releaseID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"release": view})
	return nil
}

// pipelineScript 返回本次发布的 Jenkinsfile。
//
// 参数全部走 query：这是一个纯展示接口，前端随表单变化反复调用，
// 不应该产生任何副作用，也不该要求写权限。
func (h *Handler) pipelineScript(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	serviceID := strings.TrimSpace(q.Get("serviceId"))
	// 新服务还没落库：用前端推导的 key 也能预览脚本，提交时才建目录实体。
	serviceKey := strings.TrimSpace(q.Get("serviceKey"))
	serviceName := strings.TrimSpace(q.Get("serviceName"))
	env := strings.TrimSpace(q.Get("env"))
	if serviceID == "" && serviceKey == "" {
		return apperr.Validation("serviceId 不能为空", nil)
	}
	if !validEnv(env) {
		return apperr.Validation("环境只能是 prod / staging / test", nil)
	}
	version := strings.TrimSpace(q.Get("version"))
	if version != "" && !versionPattern.MatchString(version) {
		return apperr.Validation("版本号需形如 v1.4.2 或 1.4.2", nil)
	}

	script, engine, err := h.svc.PipelineScript(r.Context(), ScriptInput{
		ServiceID:   serviceID,
		ServiceKey:  serviceKey,
		ServiceName: serviceName,
		// engine=jenkins 只影响预览出口：即使这个服务由平台内构建执行，
		// 也让界面能看到同一套配置的 Jenkinsfile（不改真实执行路径）。
		Engine: strings.TrimSpace(q.Get("engine")),
		// 语言决定用哪套通用 Jenkinsfile（java/node/python/go/other）。
		// 前端在下拉里改语言时还没保存，也要能立刻看到对应模板，所以允许调用方覆盖。
		Runtime:    strings.TrimSpace(q.Get("language")),
		Env:        env,
		TargetType: strings.TrimSpace(q.Get("targetType")),
		Version:    version,
		Branch:     strings.TrimSpace(q.Get("branch")),
		Image:      strings.TrimSpace(q.Get("image")),
		// 自动版本模式下前端拿不到最终 tag，只传仓库地址（不含 tag）。
		ImageRepo:  strings.TrimSpace(q.Get("imageRepo")),
		Namespace:  strings.TrimSpace(q.Get("namespace")),
		Deployment: strings.TrimSpace(q.Get("deployment")),
		Container:  strings.TrimSpace(q.Get("container")),
		HealthURL:  strings.TrimSpace(q.Get("healthUrl")),
		// 制品类型与地址：jar / war 部署时由前端带过来，image 时留空。
		ArtifactType: strings.TrimSpace(q.Get("artifactType")),
		Artifact:     strings.TrimSpace(q.Get("artifact")),
		SkipBuild:    q.Get("skipBuild") == "true",
		// 构建工具链的服务级覆盖：构建配置弹窗里改完还没保存，也要能立刻看到效果，
		// 所以允许调用方覆盖；不传则用服务目录里存的值。
		BuildImage:     strings.TrimSpace(q.Get("buildImage")),
		BuildCommands:  q.Get("buildCommands"),
		BuildBaseImage: strings.TrimSpace(q.Get("buildBaseImage")),
		// 默认按预演渲染：和平台「不选就是预演」的默认值保持一致。
		DryRun: q.Get("dryRun") != "false",
	})
	if err != nil {
		return err
	}
	// engine 让界面能直说「这段脚本是谁在跑」：jenkins 或 platform。
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"script": script, "engine": engine})
	return nil
}

// latest 返回「服务 + 环境」下最近一条可复用的发布配置，供一键发布确认框展示。
func (h *Handler) latest(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	serviceID := strings.TrimSpace(q.Get("serviceId"))
	env := strings.TrimSpace(q.Get("env"))
	if serviceID == "" || !validEnv(env) {
		return apperr.Validation("serviceId 与合法 env（prod / staging / test）为必填", nil)
	}
	view, err := h.svc.Latest(r.Context(), serviceID, env)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"release": view})
	return nil
}

func decodeRedeploy(r *http.Request) (RedeployInput, redeployRequest, error) {
	var req redeployRequest
	// 允许空请求体：全部参数沿用模板时能真正做到「点一下就发布」。
	if r.ContentLength > 0 {
		if err := httpapi.DecodeJSON(r, &req); err != nil {
			return RedeployInput{}, req, err
		}
	}
	if req.Version != "" && !versionPattern.MatchString(strings.TrimSpace(req.Version)) {
		return RedeployInput{}, req, apperr.Validation("版本号需形如 v1.4.2 或 1.4.2", nil)
	}
	image := strings.TrimSpace(req.Image)
	if image != "" {
		if err := deploy.ValidateImageReference(image); err != nil {
			return RedeployInput{}, req, apperr.Validation(err.Error(), nil)
		}
	}
	if req.Pipeline != nil && len(*req.Pipeline) > maxPipelineLen {
		return RedeployInput{}, req, apperr.Validation("Jenkinsfile 过长（不能超过 64KB）", nil)
	}
	return RedeployInput{
		Version:    strings.TrimSpace(req.Version),
		RegistryID: strings.TrimSpace(req.RegistryID),
		Image:      image,
		Target:     req.Target,
		DryRun:     req.DryRun,
		SkipBuild:  req.SkipBuild,
		Pipeline:   req.Pipeline,
	}, req, nil
}

// redeploy 以指定发布单为模板，一键复用配置并立即执行（跳过表单与审批）。
func (h *Handler) redeploy(w http.ResponseWriter, r *http.Request) error {
	in, _, err := decodeRedeploy(r)
	if err != nil {
		return err
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Redeploy(r.Context(), chi.URLParam(r, "releaseID"), in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"release": view})
	return nil
}

// redeployByService 从服务目录直接发起，按服务 + 环境自动挑模板。
func (h *Handler) redeployByService(w http.ResponseWriter, r *http.Request) error {
	in, req, err := decodeRedeploy(r)
	if err != nil {
		return err
	}
	serviceID := strings.TrimSpace(req.ServiceID)
	env := strings.TrimSpace(req.Env)
	if serviceID == "" || !validEnv(env) {
		return apperr.Validation("serviceId 与合法 env（prod / staging / test）为必填", nil)
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.RedeployByService(r.Context(), serviceID, env, in, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"release": view})
	return nil
}

func (h *Handler) retry(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Retry(r.Context(), chi.URLParam(r, "releaseID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"release": view})
	return nil
}

// rollbackRequest 是指定版本回滚的入参。
type rollbackRequest struct {
	// ToVersion 是回滚目标版本；留空则回滚到来源单的版本。
	ToVersion string `json:"toVersion"`
	// GrayWeights 可选灰度序列；空为一次性全量回滚。
	GrayWeights []int `json:"grayWeights"`
}

// rollback 从历史发布单回滚到指定版本。回滚是应急操作，自动放行并立即执行。
func (h *Handler) rollback(w http.ResponseWriter, r *http.Request) error {
	var req rollbackRequest
	if r.ContentLength > 0 {
		if err := httpapi.DecodeJSON(r, &req); err != nil {
			return err
		}
	}
	if req.ToVersion != "" && !versionPattern.MatchString(strings.TrimSpace(req.ToVersion)) {
		return apperr.Validation("回滚目标版本号需形如 v1.4.2 或 1.4.2", nil)
	}

	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Rollback(r.Context(), chi.URLParam(r, "releaseID"), RollbackInput{
		ToVersion:   strings.TrimSpace(req.ToVersion),
		GrayWeights: req.GrayWeights,
	}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"release": view})
	return nil
}

func (h *Handler) cancel(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Cancel(r.Context(), chi.URLParam(r, "releaseID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"release": view})
	return nil
}

// remove 删除一条已经结束的发布单（历史记录清理）。
func (h *Handler) remove(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	if err := h.svc.Delete(r.Context(), chi.URLParam(r, "releaseID"), actor); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// stream 是 SSE 进度流。
//
// 优先读 Last-Event-ID 头（浏览器 EventSource 断线重连会自动带上），
// 同时支持 ?last_event_id= 查询参数，方便用 fetch 实现的客户端自行控制。
func (h *Handler) stream(w http.ResponseWriter, r *http.Request) error {
	releaseID := chi.URLParam(r, "releaseID")

	// 先确认发布单存在：避免对不存在的 id 保持长连接，白白占用一个 goroutine。
	if _, err := h.svc.Detail(r.Context(), releaseID); err != nil {
		return err
	}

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

	if err := h.events.Stream(r.Context(), w, releaseID, lastID); err != nil {
		return apperr.Internal("建立进度流失败", err)
	}
	return nil
}

// ── 审批 ────────────────────────────────────────────────────

func (h *Handler) listApprovals(w http.ResponseWriter, r *http.Request) error {
	result, err := h.approvals.List(r.Context(), strings.TrimSpace(r.URL.Query().Get("status")))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, result)
	return nil
}

func (h *Handler) approve(w http.ResponseWriter, r *http.Request) error {
	var req decisionRequest
	// 允许空请求体：通过审批时备注是可选的。
	if r.ContentLength > 0 {
		if err := httpapi.DecodeJSON(r, &req); err != nil {
			return err
		}
	}
	if len(req.Comment) > 500 {
		return apperr.Validation("备注不能超过 500 个字符", nil)
	}

	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Approve(r.Context(), chi.URLParam(r, "approvalID"), actor, req.Comment)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"release": view})
	return nil
}

func (h *Handler) reject(w http.ResponseWriter, r *http.Request) error {
	var req decisionRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	if len(strings.TrimSpace(req.Comment)) < 2 {
		return apperr.Validation("驳回必须填写原因", nil)
	}
	if len(req.Comment) > 500 {
		return apperr.Validation("驳回原因不能超过 500 个字符", nil)
	}

	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Reject(r.Context(), chi.URLParam(r, "approvalID"), actor, req.Comment)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"release": view})
	return nil
}

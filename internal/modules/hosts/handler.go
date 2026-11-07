package hosts

import (
	"context"
	"net"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

// 主机名：字母数字开头结尾，中间允许点与中划线（RFC 1123 的宽松子集）。
var hostnamePattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9.\-]{0,61}[a-zA-Z0-9])?$`)

// Ansible 主机组：字母数字下划线中划线，不接受点和空格。
var groupPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,39}$`)

var validEnvs = map[string]bool{"prod": true, "staging": true, "test": true}

// TicketIssuer 由终端模块注入。
//
// 用函数类型而不是接口，是为了让 hosts 不必 import terminal——
// 否则两个包会互相依赖（terminal 要调 hosts 拿凭据，hosts 要调 terminal 发票据）。
// 返回 any 是这里的代价：hosts 不关心票据的具体结构，只负责转发。
type TicketIssuer func(ctx context.Context, hostID string, actor identity.User) (any, error)

// Handler 是 hosts 模块的 HTTP 入口。
type Handler struct {
	svc         *Service
	issueTicket TicketIssuer
}

func NewHandler(svc *Service, issueTicket TicketIssuer) *Handler {
	return &Handler{svc: svc, issueTicket: issueTicket}
}

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()

	write := httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)

	r.Get("/", httpapi.Wrap(h.list))
	r.Get("/groups", httpapi.Wrap(h.groups))
	r.With(write).Post("/", httpapi.Wrap(h.create))

	r.Route("/{hostID}", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.detail))
		sub.With(write).Patch("/", httpapi.Wrap(h.update))
		sub.With(write).Delete("/", httpapi.Wrap(h.remove))
		sub.Get("/probe", httpapi.Wrap(h.probe))
		sub.With(write).Post("/terminal-ticket", httpapi.Wrap(h.terminalTicket))
	})

	return r
}

// ── 请求体 ──────────────────────────────────────────────────

type createRequest struct {
	Name         string `json:"name"`
	IP           string `json:"ip"`
	Env          string `json:"env"`
	Group        string `json:"group"`
	OS           string `json:"os"`
	CPUCores     int    `json:"cpuCores"`
	MemMB        int    `json:"memMb"`
	AgentVersion string `json:"agentVersion"`
	Status       string `json:"status"`
	SSHUser      string `json:"sshUser"`
	SSHPassword  string `json:"sshPassword"`
	SSHPort      int    `json:"sshPort"`
}

type updateRequest struct {
	Name         *string `json:"name"`
	IP           *string `json:"ip"`
	Env          *string `json:"env"`
	Group        *string `json:"group"`
	OS           *string `json:"os"`
	CPUCores     *int    `json:"cpuCores"`
	MemMB        *int    `json:"memMb"`
	AgentVersion *string `json:"agentVersion"`
	Status       *string `json:"status"`
	SSHUser      *string `json:"sshUser"`
	SSHPassword  *string `json:"sshPassword"`
	SSHPort      *int    `json:"sshPort"`
}

// ── 处理器 ──────────────────────────────────────────────────

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	filter := Filter{
		Env:     strings.TrimSpace(r.URL.Query().Get("env")),
		Status:  strings.TrimSpace(r.URL.Query().Get("status")),
		Keyword: strings.TrimSpace(r.URL.Query().Get("keyword")),
	}
	if filter.Env != "" && !validEnvs[filter.Env] {
		return apperr.Validation("env 只能是 prod / staging / test", nil)
	}
	if filter.Status != "" && filter.Status != "online" && filter.Status != "offline" && filter.Status != "degraded" {
		return apperr.Validation("status 只能是 online / offline / degraded", nil)
	}
	if len(filter.Keyword) > 64 {
		return apperr.Validation("keyword 不能超过 64 个字符", nil)
	}

	overview, err := h.svc.Overview(r.Context(), filter)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, overview)
	return nil
}

func (h *Handler) groups(w http.ResponseWriter, r *http.Request) error {
	groups, err := h.svc.Groups(r.Context())
	if err != nil {
		return err
	}
	// 返回空数组而不是 null：前端 .map() 遇到 null 会崩。
	if groups == nil {
		groups = []string{}
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"groups": groups})
	return nil
}

func (h *Handler) detail(w http.ResponseWriter, r *http.Request) error {
	view, err := h.svc.Detail(r.Context(), chi.URLParam(r, "hostID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, view)
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var req createRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}

	if problems := validateCreate(req); len(problems) > 0 {
		return apperr.Validation("参数校验失败", problems)
	}

	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Create(r.Context(), CreateInput{
		Name:         req.Name,
		IP:           req.IP,
		Env:          req.Env,
		Group:        req.Group,
		OS:           req.OS,
		CPUCores:     req.CPUCores,
		MemMB:        req.MemMB,
		AgentVersion: req.AgentVersion,
		Status:       req.Status,
		SSHUser:      req.SSHUser,
		SSHPassword:  req.SSHPassword,
		SSHPort:      req.SSHPort,
	}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, view)
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	var req updateRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}

	if problems := validateUpdate(req); len(problems) > 0 {
		return apperr.Validation("参数校验失败", problems)
	}

	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.Update(r.Context(), chi.URLParam(r, "hostID"), UpdateInput{
		Name:         req.Name,
		IP:           req.IP,
		Env:          req.Env,
		Group:        req.Group,
		OS:           req.OS,
		CPUCores:     req.CPUCores,
		MemMB:        req.MemMB,
		AgentVersion: req.AgentVersion,
		Status:       req.Status,
		SSHUser:      req.SSHUser,
		SSHPassword:  req.SSHPassword,
		SSHPort:      req.SSHPort,
	}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, view)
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

func (h *Handler) probe(w http.ResponseWriter, r *http.Request) error {
	result, err := h.svc.Probe(r.Context(), chi.URLParam(r, "hostID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, result)
	return nil
}

// terminalTicket 发放一次性终端连接票据。
// 真正建立 WebSocket 的处理在 terminal 包里，这里只负责鉴权与转发。
func (h *Handler) terminalTicket(w http.ResponseWriter, r *http.Request) error {
	if h.issueTicket == nil {
		return apperr.Internal("终端服务未启用", nil)
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.issueTicket(r.Context(), chi.URLParam(r, "hostID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, view)
	return nil
}

// ── 校验 ────────────────────────────────────────────────────

func validateCreate(req createRequest) []string {
	var problems []string
	problems = append(problems, validateName(req.Name)...)
	problems = append(problems, validateIP(req.IP)...)
	problems = append(problems, validateEnvGroup(req.Env, req.Group)...)
	problems = append(problems, validateResources(req.CPUCores, req.MemMB)...)
	problems = append(problems, validateSSH(req.SSHUser, req.SSHPassword, req.SSHPort)...)

	if req.OS != "" && len(req.OS) > 64 {
		problems = append(problems, "操作系统描述不能超过 64 个字符")
	}
	if req.AgentVersion != "" && len(req.AgentVersion) > 64 {
		problems = append(problems, "采集组件版本不能超过 64 个字符")
	}
	if req.Status != "" && req.Status != "online" && req.Status != "offline" {
		problems = append(problems, "状态只能是 online 或 offline")
	}
	return problems
}

func validateUpdate(req updateRequest) []string {
	var problems []string
	if req.Name != nil {
		problems = append(problems, validateName(*req.Name)...)
	}
	if req.IP != nil {
		problems = append(problems, validateIP(*req.IP)...)
	}
	if req.Env != nil && !validEnvs[*req.Env] {
		problems = append(problems, "环境只能是 prod / staging / test")
	}
	if req.Group != nil {
		group := strings.TrimSpace(*req.Group)
		if group == "" {
			problems = append(problems, "主机组不能为空")
		} else if !groupPattern.MatchString(group) {
			problems = append(problems, "主机组只能包含字母、数字、下划线和中划线")
		}
	}
	if req.CPUCores != nil && (*req.CPUCores < 1 || *req.CPUCores > 256) {
		problems = append(problems, "CPU 核心数必须在 1-256 之间")
	}
	if req.MemMB != nil && (*req.MemMB < 512 || *req.MemMB > 1_048_576) {
		problems = append(problems, "内存必须在 512MB-1TB 之间")
	}
	if req.SSHUser != nil && len(strings.TrimSpace(*req.SSHUser)) > 64 {
		problems = append(problems, "SSH 用户名不能超过 64 个字符")
	}
	if req.SSHPassword != nil && len(*req.SSHPassword) > 128 {
		problems = append(problems, "SSH 密码不能超过 128 个字符")
	}
	if req.SSHPort != nil && (*req.SSHPort < 0 || *req.SSHPort > 65535) {
		problems = append(problems, "SSH 端口必须在 1-65535 之间（0 表示使用全局配置）")
	}
	if req.Status != nil && *req.Status != "online" && *req.Status != "offline" {
		problems = append(problems, "状态只能是 online 或 offline")
	}
	return problems
}

func validateName(name string) []string {
	trimmed := strings.TrimSpace(name)
	if len(trimmed) < 2 {
		return []string{"主机名至少 2 个字符"}
	}
	if len(trimmed) > 63 {
		return []string{"主机名不能超过 63 个字符"}
	}
	if !hostnamePattern.MatchString(trimmed) {
		return []string{"主机名只能包含字母、数字、点和中划线，且不能以符号开头或结尾"}
	}
	return nil
}

func validateIP(ip string) []string {
	trimmed := strings.TrimSpace(ip)
	if trimmed == "" {
		return []string{"IP 地址不能为空"}
	}
	parsed := net.ParseIP(trimmed)
	if parsed == nil || parsed.To4() == nil {
		return []string{"请输入合法的 IPv4 地址，例如 10.20.1.11"}
	}
	return nil
}

func validateEnvGroup(env, group string) []string {
	var problems []string
	if !validEnvs[env] {
		problems = append(problems, "环境只能是 prod / staging / test")
	}
	trimmed := strings.TrimSpace(group)
	if trimmed == "" {
		problems = append(problems, "主机组不能为空")
	} else if !groupPattern.MatchString(trimmed) {
		problems = append(problems, "主机组只能包含字母、数字、下划线和中划线")
	}
	return problems
}

func validateResources(cpu, mem int) []string {
	var problems []string
	if cpu < 1 || cpu > 256 {
		problems = append(problems, "CPU 核心数必须在 1-256 之间")
	}
	if mem < 512 || mem > 1_048_576 {
		problems = append(problems, "内存必须在 512MB-1TB 之间")
	}
	return problems
}

func validateSSH(user, password string, port int) []string {
	var problems []string
	if len(strings.TrimSpace(user)) > 64 {
		problems = append(problems, "SSH 用户名不能超过 64 个字符")
	}
	if len(password) > 128 {
		problems = append(problems, "SSH 密码不能超过 128 个字符")
	}
	if port < 0 || port > 65535 {
		problems = append(problems, "SSH 端口必须在 1-65535 之间（0 表示使用全局配置）")
	}
	return problems
}

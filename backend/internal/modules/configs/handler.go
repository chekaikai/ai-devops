package configs

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

var envPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func validEnv(env string) bool {
	return envPattern.MatchString(strings.ToLower(strings.TrimSpace(env)))
}

var validFormats = map[string]bool{"yaml": true, "env": true, "ini": true, "json": true}

// Handler 是配置管理的 HTTP 入口。
type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Routes() chi.Router {
	r := chi.NewRouter()
	write := httpapi.RequireRole(identity.RoleAdmin, identity.RoleOperator)

	r.Get("/", httpapi.Wrap(h.list))
	r.With(write).Post("/", httpapi.Wrap(h.create))

	// 静态段先于参数段注册，避免 /deployments/xxx 被 /{configID} 抢走。
	r.Route("/deployments/{deploymentID}", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.deploymentDetail))
		sub.Get("/stream", httpapi.Wrap(h.deploymentStream))
	})

	r.Route("/{configID}", func(sub chi.Router) {
		sub.Get("/", httpapi.Wrap(h.detail))
		sub.With(write).Put("/", httpapi.Wrap(h.update))
		sub.With(write).Post("/deploy", httpapi.Wrap(h.deploy))
	})
	return r
}

// ── 请求体 ──────────────────────────────────────────────────

type createRequest struct {
	ServiceID string `json:"serviceId"`
	Env       string `json:"env"`
	Name      string `json:"name"`
	Format    string `json:"format"`
	Content   string `json:"content"`
}

type updateRequest struct {
	Content string `json:"content"`
}

// ── 处理器 ──────────────────────────────────────────────────

func (h *Handler) list(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	filter := Filter{
		ServiceID: strings.TrimSpace(q.Get("serviceId")),
		Env:       strings.TrimSpace(q.Get("env")),
		Keyword:   strings.TrimSpace(q.Get("keyword")),
	}
	if filter.Env != "" && !validEnv(filter.Env) {
		return apperr.Validation("env 只能是 prod / staging / test", nil)
	}
	if len(filter.Keyword) > 64 {
		return apperr.Validation("keyword 不能超过 64 个字符", nil)
	}

	items, err := h.svc.List(r.Context(), filter)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{
		"items":       items,
		"adapterMode": h.svc.AdapterMode(),
	})
	return nil
}

func (h *Handler) detail(w http.ResponseWriter, r *http.Request) error {
	detail, err := h.svc.Detail(r.Context(), chi.URLParam(r, "configID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"config": detail})
	return nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	var req createRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}

	if req.Format == "" {
		req.Format = "yaml"
	}
	var problems []string
	if strings.TrimSpace(req.ServiceID) == "" {
		problems = append(problems, "请选择服务")
	}
	if !validEnv(req.Env) {
		problems = append(problems, "环境只能是 prod / staging / test")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 64 {
		problems = append(problems, "配置名不能为空且不超过 64 个字符")
	}
	if !validFormats[req.Format] {
		problems = append(problems, "格式只能是 yaml / env / ini / json")
	}
	if len(req.Content) > 200_000 {
		problems = append(problems, "配置内容不能超过 200KB")
	}
	if len(problems) > 0 {
		return apperr.Validation("参数校验失败", problems)
	}

	actor, _ := httpapi.UserFrom(r.Context())
	detail, err := h.svc.Create(r.Context(), CreateInput{
		ServiceID: strings.TrimSpace(req.ServiceID),
		Env:       req.Env,
		Name:      name,
		Format:    req.Format,
		Content:   req.Content,
	}, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusCreated, map[string]any{"config": detail})
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) error {
	var req updateRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	if len(req.Content) > 200_000 {
		return apperr.Validation("配置内容不能超过 200KB", nil)
	}

	actor, _ := httpapi.UserFrom(r.Context())
	detail, err := h.svc.Update(r.Context(), chi.URLParam(r, "configID"), req.Content, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"config": detail})
	return nil
}

func (h *Handler) deploy(w http.ResponseWriter, r *http.Request) error {
	actor, _ := httpapi.UserFrom(r.Context())
	deploymentID, err := h.svc.Deploy(r.Context(), chi.URLParam(r, "configID"), actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusAccepted, map[string]any{"deploymentId": deploymentID})
	return nil
}

func (h *Handler) deploymentDetail(w http.ResponseWriter, r *http.Request) error {
	brief, err := h.svc.DeploymentDetail(r.Context(), chi.URLParam(r, "deploymentID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"deployment": brief})
	return nil
}

// deploymentStream 用轮询数据库的方式推流，而不是进程内事件广播。
//
// 取舍：多一次查询（每 400ms），换来的好处是「进程重启后前端仍能看到最终结果」，
// 并且不需要为配置下发再建一张事件表。
func (h *Handler) deploymentStream(w http.ResponseWriter, r *http.Request) error {
	deploymentID := chi.URLParam(r, "deploymentID")
	exists, err := h.svc.DeploymentExists(r.Context(), deploymentID)
	if err != nil {
		return err
	}
	if !exists {
		return apperr.NotFound("下发记录")
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		return apperr.Internal("当前 ResponseWriter 不支持流式输出", nil)
	}

	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream; charset=utf-8")
	hdr.Set("Cache-Control", "no-cache, no-transform")
	hdr.Set("Connection", "keep-alive")
	hdr.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n\n")
	flusher.Flush()

	sent := 0     // 已发送的字符数（对应 MySQL CHAR_LENGTH 的计数口径）
	pending := "" // 尚未遇到换行的半行，留到下一轮拼接
	poll := time.NewTicker(400 * time.Millisecond)
	defer poll.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return nil

		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()

		case <-poll.C:
			status, chunk, found, err := h.svc.DeploymentOutputFrom(r.Context(), deploymentID, sent)
			if err != nil || !found {
				return nil
			}
			if chunk != "" {
				sent += utf8.RuneCountInString(chunk)
				pending += chunk
				lines := strings.Split(pending, "\n")
				// 最后一段可能被截断，等下一轮补齐再发。
				pending = lines[len(lines)-1]
				for _, line := range lines[:len(lines)-1] {
					fmt.Fprintf(w, "data: {\"type\":\"config.line\",\"deploymentId\":%q,\"line\":%q}\n\n", deploymentID, line)
				}
				flusher.Flush()
			}

			if status == "success" || status == "failed" {
				if pending != "" {
					fmt.Fprintf(w, "data: {\"type\":\"config.line\",\"deploymentId\":%q,\"line\":%q}\n\n", deploymentID, pending)
				}
				fmt.Fprintf(w, "data: {\"type\":\"config.finished\",\"deploymentId\":%q,\"status\":%q}\n\n",
					deploymentID, status)
				flusher.Flush()
				return nil
			}
		}
	}
}

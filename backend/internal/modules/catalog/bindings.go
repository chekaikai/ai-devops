package catalog

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

// Bindings 是服务与外部研发系统的绑定关系。
//
// 之所以存在 services 表上而不是「发布单上」：绑定是服务的属性，
// 每次发布都让用户重选一遍 Jenkins 地址既啰嗦又容易选错环境。
type Bindings struct {
	JenkinsIntegrationID string `json:"jenkinsIntegrationId"`
	GitLabIntegrationID  string `json:"gitlabIntegrationId"`
	GitLabProject        string `json:"gitlabProject"`
	DefaultBranch        string `json:"defaultBranch"`
}

// BindingsView 额外带上集成名称，前端不用再发一次请求拼显示文案。
type BindingsView struct {
	Bindings
	JenkinsName string `json:"jenkinsName"`
	GitLabName  string `json:"gitlabName"`
}

// ReadBindings 只查四列，供发布流程内部使用。
func (r *Repository) ReadBindings(ctx context.Context, serviceID string) (Bindings, error) {
	const q = `SELECT jenkins_integration_id, gitlab_integration_id, gitlab_project, default_branch
		FROM services WHERE id = ?`
	var b Bindings
	err := r.db.QueryRowContext(ctx, q, serviceID).
		Scan(&b.JenkinsIntegrationID, &b.GitLabIntegrationID, &b.GitLabProject, &b.DefaultBranch)
	if errors.Is(err, sql.ErrNoRows) {
		return Bindings{}, apperr.NotFound("服务")
	}
	if err != nil {
		return Bindings{}, err
	}
	return b, nil
}

func (r *Repository) WriteBindings(ctx context.Context, serviceID string, b Bindings) error {
	const q = `UPDATE services SET jenkins_integration_id = ?, gitlab_integration_id = ?,
		gitlab_project = ?, default_branch = ? WHERE id = ?`
	// 值没变时 MySQL 返回 0 行受影响，不能据此判「服务不存在」；
	// 存在性由 UpdateBindings 里的 MustFind 保证。
	_, err := r.db.ExecContext(ctx, q,
		b.JenkinsIntegrationID, b.GitLabIntegrationID, b.GitLabProject, b.DefaultBranch, serviceID)
	return err
}

// BindingNames 一次性查出被绑定集成的名字，避免 N+1。
func (r *Repository) BindingNames(ctx context.Context, jenkinsID, gitlabID string) (string, string) {
	lookup := func(id string) string {
		if id == "" {
			return ""
		}
		var name string
		if err := r.db.QueryRowContext(ctx, `SELECT name FROM integrations WHERE id = ?`, id).Scan(&name); err != nil {
			return ""
		}
		return name
	}
	return lookup(jenkinsID), lookup(gitlabID)
}

func (s *Service) Bindings(ctx context.Context, serviceID string) (BindingsView, error) {
	if _, err := s.MustFind(ctx, serviceID); err != nil {
		return BindingsView{}, err
	}
	// MustFind 与 ReadBindings 都查 services，这里直接在 service 层复用 repo 的另一个方法。
	b, err := s.repo.ReadBindings(ctx, serviceID)
	if err != nil {
		return BindingsView{}, err
	}
	jn, gn := s.repo.BindingNames(ctx, b.JenkinsIntegrationID, b.GitLabIntegrationID)
	return BindingsView{Bindings: b, JenkinsName: jn, GitLabName: gn}, nil
}

func (s *Service) UpdateBindings(ctx context.Context, serviceID string, b Bindings, actor identity.User) (BindingsView, error) {
	if _, err := s.MustFind(ctx, serviceID); err != nil {
		return BindingsView{}, err
	}
	b.JenkinsIntegrationID = strings.TrimSpace(b.JenkinsIntegrationID)
	b.GitLabIntegrationID = strings.TrimSpace(b.GitLabIntegrationID)
	b.GitLabProject = strings.TrimSpace(b.GitLabProject)
	b.DefaultBranch = strings.TrimSpace(b.DefaultBranch)
	if b.DefaultBranch == "" {
		b.DefaultBranch = "master"
	}
	if err := s.repo.WriteBindings(ctx, serviceID, b); err != nil {
		return BindingsView{}, err
	}
	return s.Bindings(ctx, serviceID)
}

// ── HTTP ────────────────────────────────────────────────────

func (h *Handler) bindings(w http.ResponseWriter, r *http.Request) error {
	view, err := h.svc.Bindings(r.Context(), chi.URLParam(r, "serviceID"))
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"bindings": view})
	return nil
}

// bindingsRequest 允许前端顺带把 serviceId 放进 body（历史版本一直这么发）。
// 服务 ID 以路径参数为准，这里只为兼容，避免因一个多余字段导致 400。
type bindingsRequest struct {
	ServiceID            string `json:"serviceId"`
	JenkinsIntegrationID string `json:"jenkinsIntegrationId"`
	GitLabIntegrationID  string `json:"gitlabIntegrationId"`
	GitLabProject        string `json:"gitlabProject"`
	DefaultBranch        string `json:"defaultBranch"`
}

func (h *Handler) updateBindings(w http.ResponseWriter, r *http.Request) error {
	var req bindingsRequest
	if err := httpapi.DecodeJSON(r, &req); err != nil {
		return err
	}
	b := Bindings{
		JenkinsIntegrationID: req.JenkinsIntegrationID,
		GitLabIntegrationID:  req.GitLabIntegrationID,
		GitLabProject:        req.GitLabProject,
		DefaultBranch:        req.DefaultBranch,
	}
	actor, _ := httpapi.UserFrom(r.Context())
	view, err := h.svc.UpdateBindings(r.Context(), chi.URLParam(r, "serviceID"), b, actor)
	if err != nil {
		return err
	}
	httpapi.WriteJSON(w, http.StatusOK, map[string]any{"bindings": view})
	return nil
}

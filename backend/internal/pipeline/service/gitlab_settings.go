package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
)

func (r *Repository) EnsureWebhookSchema(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS pipeline_gitlab_hooks (
 pipeline_id VARCHAR(64) PRIMARY KEY, project_id VARCHAR(32) NOT NULL,
 git_ref VARCHAR(255) NOT NULL, token_hash BINARY(32) NOT NULL,
 enabled TINYINT(1) NOT NULL DEFAULT 0
 ) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4`)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, "INSERT IGNORE INTO schema_migrations (version,name,applied_at) VALUES (24,'pipeline_gitlab_hooks',UTC_TIMESTAMP())")
	return err
}

type hookConfig struct {
	Project string `json:"project"`
	Ref     string `json:"ref"`
	Enabled bool   `json:"enabled"`

	Token string `json:"token,omitempty"`
	hash  []byte
}

func (r *Repository) hook(ctx context.Context, id string) (hookConfig, error) {
	var cfg hookConfig
	err := r.db.QueryRowContext(ctx, "SELECT project_id,git_ref,enabled,token_hash FROM pipeline_gitlab_hooks WHERE pipeline_id=?", id).Scan(&cfg.Project, &cfg.Ref, &cfg.Enabled, &cfg.hash)
	if errors.Is(err, sql.ErrNoRows) {
		return cfg, nil
	}
	return cfg, err
}

func (h *Handler) gitlabSettings(w http.ResponseWriter, r *http.Request) error {
	id := chi.URLParam(r, "pipelineID")
	if _, err := h.svc.repo.GetPipeline(r.Context(), id); err != nil {
		return err
	}
	cfg, err := h.svc.repo.hook(r.Context(), id)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPut {
		var in struct {
			Project string `json:"project"`
			Ref     string `json:"ref"`
			Enabled bool   `json:"enabled"`
			Rotate  bool   `json:"rotate"`
		}
		if err = httpapi.DecodeJSON(r, &in); err != nil {
			return err
		}
		n, e := strconv.ParseInt(strings.TrimSpace(in.Project), 10, 64)
		if e != nil || n < 1 || len(in.Ref) > 255 {
			return apperr.Validation("请输入数字项目 ID 和有效的分支或标签", nil)
		}
		project := strconv.FormatInt(n, 10)
		if len(cfg.hash) == 0 || in.Rotate || project != cfg.Project {
			cfg.Token, err = newWebhookToken()
			if err != nil {
				return err
			}
			digest := sha256.Sum256([]byte(cfg.Token))
			cfg.hash = digest[:]
		}
		cfg.Project, cfg.Ref, cfg.Enabled = project, strings.TrimSpace(in.Ref), in.Enabled
		_, err = h.svc.repo.db.ExecContext(r.Context(), `INSERT INTO pipeline_gitlab_hooks (pipeline_id,project_id,git_ref,enabled,token_hash) VALUES (?,?,?,?,?) AS incoming
 ON DUPLICATE KEY UPDATE project_id=incoming.project_id,git_ref=incoming.git_ref,enabled=incoming.enabled,token_hash=incoming.token_hash`, id, project, cfg.Ref, cfg.Enabled, cfg.hash)
		if err != nil {
			return err
		}
		actor, _ := httpapi.UserFrom(r.Context())
		h.svc.record(r.Context(), actor, "pipeline.gitlab", id, fmt.Sprintf("GitLab project=%s enabled=%t rotated=%t", project, cfg.Enabled, cfg.Token != ""))
	}
	httpapi.WriteJSON(w, http.StatusOK, cfg)
	return nil
}

func (h *Handler) PipelineGitLabWebhook(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "pipelineID")
	cfg, err := h.svc.repo.hook(r.Context(), id)
	if err != nil {
		http.Error(w, "Webhook unavailable", http.StatusServiceUnavailable)
		return
	}
	if !cfg.Enabled || len(cfg.hash) != sha256.Size {
		http.NotFound(w, r)
		return
	}
	h.gitlabReceiver(cfg.hash, cfg.Project, id, cfg.Ref, true)(w, r)
}

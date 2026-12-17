package service

import (
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
	"github.com/pcxx/ops-platform/internal/identity"
)

type gitlabDelivery struct {
	id, project, kind, ref, commit string
}

// GitLabWebhook binds a dedicated secret to a single project and pipeline.
func (h *Handler) GitLabWebhook(secret, project, pipeline, branch string) http.HandlerFunc {
	if secret == "" {
		return http.NotFound
	}
	digest := sha256.Sum256([]byte(secret))
	return h.gitlabReceiver(digest[:], project, pipeline, branch, false)
}
func (h *Handler) gitlabReceiver(hash []byte, project, pipeline, branch string, scoped bool) http.HandlerFunc {
	return httpapi.Wrap(func(w http.ResponseWriter, r *http.Request) error {
		if project == "" || pipeline == "" {
			http.NotFound(w, r)
			return nil
		}

		supplied := sha256.Sum256([]byte(r.Header.Get("X-Gitlab-Token")))
		if subtle.ConstantTimeCompare(hash, supplied[:]) != 1 {
			return apperr.Unauthorized("GitLab Webhook 鉴权失败")
		}
		var body struct {
			Kind       string             `json:"object_kind"`
			Ref        string             `json:"ref"`
			After      string             `json:"after"`
			Project    struct{ ID int64 } `json:"project"`
			Attributes struct {
				TargetBranch string              `json:"target_branch"`
				LastCommit   struct{ ID string } `json:"last_commit"`
			} `json:"object_attributes"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
			return apperr.Validation("无效的 GitLab Webhook 请求体", nil)
		}
		if strconv.FormatInt(body.Project.ID, 10) != project {
			return apperr.Forbidden("GitLab 项目与配置不匹配")
		}
		ref, commit := body.Ref, body.After
		switch body.Kind {
		case "push":
			ref = strings.TrimPrefix(ref, "refs/heads/")
		case "tag_push":
			ref = strings.TrimPrefix(ref, "refs/tags/")
		case "merge_request":
			ref, commit = body.Attributes.TargetBranch, body.Attributes.LastCommit.ID
		default:
			httpapi.WriteNoContent(w)
			return nil
		}
		if ref == "" || commit == "" || strings.Trim(commit, "0") == "" || (branch != "" && branch != ref) {
			httpapi.WriteNoContent(w)
			return nil
		}
		deliveryID := r.Header.Get("Idempotency-Key")
		if deliveryID == "" {
			deliveryID = r.Header.Get("X-Gitlab-Event-UUID")
		}
		if len(deliveryID) == 0 || len(deliveryID) > 128 {
			return apperr.Validation("缺少有效的 GitLab 投递 ID", nil)
		}
		if scoped {
			deliveryID = fmt.Sprintf("%x", sha256.Sum256([]byte(pipeline+"\x00"+deliveryID)))
		}
		delivery := gitlabDelivery{deliveryID, project, body.Kind, ref, commit}
		ctx := r.Context()
		existing := func() (string, error) {
			var id string
			err := h.svc.repo.db.QueryRowContext(ctx, "SELECT execution_id FROM pipeline_gitlab_deliveries WHERE project_id=? AND delivery_id=?", project, deliveryID).Scan(&id)
			return id, err
		}
		if id, err := existing(); err == nil {
			httpapi.WriteJSON(w, http.StatusOK, map[string]string{"executionId": id})
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		execution, err := h.svc.Run(ctx, pipeline, RunInput{
			Trigger: "gitlab", delivery: &delivery, Variables: map[string]string{"GITLAB_PROJECT_ID": project, "GITLAB_EVENT": body.Kind, "GITLAB_REF": ref, "GITLAB_COMMIT": commit},
		}, identity.User{Name: "GitLab"})
		if err != nil {
			var duplicate *mysql.MySQLError
			if errors.As(err, &duplicate) && duplicate.Number == 1062 {
				if id, lookupErr := existing(); lookupErr == nil {
					httpapi.WriteJSON(w, http.StatusOK, map[string]string{"executionId": id})
					return nil
				}
			}
			return err
		}
		httpapi.WriteJSON(w, http.StatusAccepted, map[string]string{"executionId": execution.ID})
		return nil
	})
}

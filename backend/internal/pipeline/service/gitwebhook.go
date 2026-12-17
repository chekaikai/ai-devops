package service

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/httpapi"
)

// GitPushWebhook 是代码仓库推送触发流水线的公开入口：
// POST /api/v1/webhooks/git/{pipelineID}
//
// 鉴权支持（不再接受 URL ?token=，避免密钥落入网关/代理日志）：
//   - X-Hub-Signature-256（GitHub HMAC-SHA256 签名，格式 sha256=<hex>）
//   - X-Webhook-Token / X-Gitlab-Token / X-Gitee-Token（共享密钥）
//
// 同时兼容 GitHub / Gitee / GitLab 的 push 事件体（ref + after），
// 也接受最简单的 {"branch":"main","commit":"<sha>"}，方便手工 curl 验证。
func (h *Handler) GitPushWebhook() http.HandlerFunc {
	return httpapi.Wrap(func(w http.ResponseWriter, r *http.Request) error {
		pipelineID := chi.URLParam(r, "pipelineID")
		token := strings.TrimSpace(r.Header.Get("X-Webhook-Token"))
		if token == "" {
			token = strings.TrimSpace(r.Header.Get("X-Gitlab-Token"))
		}
		if token == "" {
			token = strings.TrimSpace(r.Header.Get("X-Gitee-Token"))
		}
		hubSig := strings.TrimSpace(r.Header.Get("X-Hub-Signature-256"))

		rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			return apperr.Validation("无效的 Webhook 请求体", nil)
		}
		var body struct {
			Kind   string `json:"object_kind"`
			Ref    string `json:"ref"`
			After  string `json:"after"`
			Branch string `json:"branch"`
			Commit string `json:"commit"`
			SHA    string `json:"sha"`
		}
		if err := json.Unmarshal(rawBody, &body); err != nil {
			return apperr.Validation("无效的 Webhook 请求体", nil)
		}

		// GitHub 非 push 事件（如 ping）直接忽略。
		if ghEvent := strings.TrimSpace(r.Header.Get("X-GitHub-Event")); ghEvent != "" && ghEvent != "push" {
			httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ignored": true, "reason": "非 push 事件"})
			return nil
		}
		// GitLab 的非 push 事件直接忽略。
		if body.Kind != "" && body.Kind != "push" {
			httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ignored": true, "reason": "非 push 事件"})
			return nil
		}
		branch := strings.TrimSpace(body.Branch)
		ref := strings.TrimSpace(body.Ref)
		switch {
		case strings.HasPrefix(ref, "refs/heads/"):
			branch = strings.TrimPrefix(ref, "refs/heads/")
		case strings.HasPrefix(ref, "refs/tags/"):
			httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ignored": true, "reason": "tag 推送不触发"})
			return nil
		case ref != "":
			branch = strings.TrimPrefix(ref, "refs/")
		}
		commit := strings.TrimSpace(body.After)
		if commit == "" {
			commit = strings.TrimSpace(body.Commit)
		}
		if commit == "" {
			commit = strings.TrimSpace(body.SHA)
		}
		outcome, err := h.svc.HandleGitPushAuth(r.Context(), pipelineID, GitWebhookAuth{
			Token:           token,
			HubSignature256: hubSig,
			RawBody:         rawBody,
		}, branch, commit)
		if err != nil {
			return err
		}
		switch {
		case outcome.Ignored:
			httpapi.WriteJSON(w, http.StatusOK, map[string]any{"ignored": true})
		case outcome.Duplicate:
			httpapi.WriteJSON(w, http.StatusOK, map[string]any{"executionId": outcome.ExecutionID, "duplicate": true})
		default:
			httpapi.WriteJSON(w, http.StatusAccepted, map[string]any{
				"executionId": outcome.ExecutionID,
				"version":     outcome.Version,
				"synced":      outcome.Synced,
			})
		}
		return nil
	})
}

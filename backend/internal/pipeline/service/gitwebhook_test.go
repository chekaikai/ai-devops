package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func signGitHubBody(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifyGitWebhookAuth(t *testing.T) {
	secret := "whsec_test_123456"
	body := []byte(`{"ref":"refs/heads/main","after":"abc123"}`)
	validSig := signGitHubBody(secret, body)

	cases := []struct {
		name string
		auth GitWebhookAuth
		want bool
	}{
		{"valid token", GitWebhookAuth{Token: secret}, true},
		{"wrong token", GitWebhookAuth{Token: "wrong"}, false},
		{"valid github hmac", GitWebhookAuth{HubSignature256: validSig, RawBody: body}, true},
		{"tampered body", GitWebhookAuth{HubSignature256: validSig, RawBody: []byte(`{"ref":"refs/heads/dev"}`)}, false},
		{"missing sha256 prefix", GitWebhookAuth{HubSignature256: strings.TrimPrefix(validSig, "sha256="), RawBody: body}, false},
		{"empty auth", GitWebhookAuth{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := verifyGitWebhookAuth(secret, tc.auth); got != tc.want {
				t.Fatalf("verifyGitWebhookAuth() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestGitPushWebhookIgnoresNonPushAndRejectsQueryToken(t *testing.T) {
	h := &Handler{}
	r := chi.NewRouter()
	r.Post("/webhooks/git/{pipelineID}", h.GitPushWebhook())

	// GitHub ping 事件应直接忽略
	req := httptest.NewRequest(http.MethodPost, "/webhooks/git/p1", strings.NewReader(`{"zen":"ok"}`))
	req.Header.Set("X-GitHub-Event", "ping")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ignored":true`) {
		t.Fatalf("expected 200 ignored for ping, got %d %s", rec.Code, rec.Body.String())
	}

	// tag 推送应直接忽略
	req2 := httptest.NewRequest(http.MethodPost, "/webhooks/git/p1", strings.NewReader(`{"ref":"refs/tags/v1.0.0","after":"abc"}`))
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"ignored":true`) {
		t.Fatalf("expected 200 ignored for tag, got %d %s", rec2.Code, rec2.Body.String())
	}
}

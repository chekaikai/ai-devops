package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pcxx/ops-platform/internal/identity"
)

// ── respond.go ───────────────────────────────────────────────

func TestWriteJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteJSON(rec, http.StatusCreated, map[string]any{"id": 7})

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q", ct)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if body["id"] != float64(7) {
		t.Fatalf("body = %v", body)
	}
}

func TestWriteJSONNilPayload(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteJSON(rec, http.StatusNoContent, nil)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestWriteNoContent(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteNoContent(rec)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestWriteError(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	WriteError(rec, r, NotFound("主机"))

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if env.Error.Code != "NOT_FOUND" || env.Error.Message != "主机不存在" {
		t.Fatalf("env = %+v", env)
	}
}

func TestWriteErrorRequestID(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	r = r.WithContext(context.WithValue(r.Context(), ctxKeyRequestID, "req-123"))
	WriteError(rec, r, Unauthorized("未登录"))

	var env struct {
		Error struct {
			RequestID string `json:"requestId"`
		} `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Error.RequestID != "req-123" {
		t.Fatalf("requestId = %q", env.Error.RequestID)
	}
}

// ── middleware.go ────────────────────────────────────────────

func TestRequestContext(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/x", nil)

	RequestContext(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := r.Header.Get("X-Request-Id"); id != "" {
			// 调用方自带 ID 应被沿用。
			if RequestIDFrom(r.Context()) != id {
				t.Errorf("ctx ID = %q, header = %q", RequestIDFrom(r.Context()), id)
			}
		} else if RequestIDFrom(r.Context()) == "" {
			t.Errorf("应自动生成请求 ID")
		}
	})).ServeHTTP(rec, r)

	if rec.Header().Get("X-Request-Id") == "" {
		t.Fatalf("响应应回写 X-Request-Id")
	}
}

func TestRecoverer(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/boom", nil)

	Recoverer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("故意 panic")
	})).ServeHTTP(rec, r)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic 后应返回 500, got %d", rec.Code)
	}
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}
	if env.Error.Code != "INTERNAL_ERROR" {
		t.Fatalf("code = %q", env.Error.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	check := func(production bool, wantHSTS bool) {
		t.Helper()
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		SecurityHeaders(production)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(rec, r)

		for k, want := range map[string]string{
			"X-Content-Type-Options":  "nosniff",
			"X-Frame-Options":         "DENY",
			"Referrer-Policy":         "strict-origin-when-cross-origin",
			"Permissions-Policy":      "camera=(), microphone=(), geolocation=()",
			"Content-Security-Policy": "frame-ancestors 'none'",
		} {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("production=%v %s = %q, want %q", production, k, got, want)
			}
		}
		got := rec.Header().Get("Strict-Transport-Security")
		if wantHSTS && got == "" {
			t.Errorf("production=%v 应下发 HSTS", production)
		}
		if !wantHSTS && got != "" {
			t.Errorf("production=%v 不应下发 HSTS", production)
		}
	}
	check(false, false)
	check(true, true)
}

func TestCORSPassthrough(t *testing.T) {
	// 无 Origin 头直接放行。
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	called := false
	CORS([]string{"https://allowed.example"})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, r)
	if !called || rec.Code != http.StatusOK {
		t.Fatalf("无 Origin 应直接放行")
	}
}

func TestCORSAllowedAndRejected(t *testing.T) {
	allowed := []string{"https://allowed.example"}

	// 白名单内的 Origin 放行并回写头。
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	r.Header.Set("Origin", "https://allowed.example")
	CORS(allowed)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("白名单 Origin 应放行, got %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://allowed.example" {
		t.Fatalf("应回写 Access-Control-Allow-Origin")
	}

	// 白名单外的 Origin 返回 403。
	rec = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "/api/x", nil)
	r.Header.Set("Origin", "https://evil.example")
	CORS(allowed)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("非法 Origin 应 403, got %d", rec.Code)
	}

	// OPTIONS 预检返回 204 与 CORS 头。
	rec = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodOptions, "/api/x", nil)
	r.Header.Set("Origin", "https://allowed.example")
	CORS(allowed)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, r)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS 预检应 204, got %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Methods") == "" {
		t.Fatalf("预检应回写 Allow-Methods")
	}
}

func TestRequireRole(t *testing.T) {
	handler := RequireRole(identity.RoleAdmin)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 未登录 → 401。
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/x", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401, got %d", rec.Code)
	}

	// 角色不足 → 403。
	rec = httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	r = r.WithContext(WithUser(r.Context(), identity.User{Role: identity.RoleViewer}))
	handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("角色不足应 403, got %d", rec.Code)
	}

	// 角色匹配 → 放行。
	rec = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "/api/x", nil)
	r = r.WithContext(WithUser(r.Context(), identity.User{Role: identity.RoleAdmin}))
	handler.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("角色匹配应放行, got %d", rec.Code)
	}
}

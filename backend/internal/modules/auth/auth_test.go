package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/identity"
)

func TestLoginGuardLockoutAndReset(t *testing.T) {
	g := newLoginGuard()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	key := "user:alice@example.com"

	for i := 0; i < loginFailureLimit-1; i++ {
		g.fail(key, loginFailureLimit, loginFailureWindow, loginLockDuration, now)
		if wait := g.blocked([]string{key}, now); wait != 0 {
			t.Fatalf("after %d failures should not be locked, wait=%v", i+1, wait)
		}
	}

	// 第 5 次失败触发锁定
	g.fail(key, loginFailureLimit, loginFailureWindow, loginLockDuration, now)
	wait := g.blocked([]string{key}, now.Add(time.Minute))
	if wait != loginLockDuration-time.Minute {
		t.Fatalf("wait = %v, want %v", wait, loginLockDuration-time.Minute)
	}

	// 锁定期间继续失败不应延长解锁时间
	g.fail(key, loginFailureLimit, loginFailureWindow, loginLockDuration, now.Add(5*time.Minute))
	if wait2 := g.blocked([]string{key}, now.Add(5*time.Minute)); wait2 != loginLockDuration-5*time.Minute {
		t.Fatalf("lockout should not extend during lock: got %v", wait2)
	}

	// 锁定期结束后自动解锁
	if wait3 := g.blocked([]string{key}, now.Add(loginLockDuration)); wait3 != 0 {
		t.Fatalf("expected unlocked after duration, got %v", wait3)
	}

	// 登录成功 reset 清零计数
	g.fail(key, loginFailureLimit, loginFailureWindow, loginLockDuration, now)
	g.reset(key)
	if _, ok := g.entries[key]; ok {
		t.Fatal("reset should delete entry")
	}
}

func TestAssertNotSelfApproval(t *testing.T) {
	if err := AssertNotSelfApproval("u1", "u1", identity.RoleOperator); err == nil {
		t.Fatal("operator must not self-approve")
	}
	if err := AssertNotSelfApproval("u1", "u1", identity.RoleApprover); err == nil {
		t.Fatal("approver must not self-approve")
	}
	if err := AssertNotSelfApproval("u1", "u2", identity.RoleApprover); err != nil {
		t.Fatalf("different approver should pass: %v", err)
	}
	// 管理员豁免
	if err := AssertNotSelfApproval("u1", "u1", identity.RoleAdmin); err != nil {
		t.Fatalf("admin exemption should pass: %v", err)
	}
	if !IsSelfApproval("u1", "u1") || IsSelfApproval("u1", "u2") || IsSelfApproval("", "") {
		t.Fatal("IsSelfApproval mismatch")
	}
}

func TestBearerTokenExtraction(t *testing.T) {
	cases := []struct {
		header string
		want   string
	}{
		{"Bearer abc.def.ghi", "abc.def.ghi"},
		{"bearer   tok123  ", "tok123"},
		{"Basic dXNlcjpwYXNz", ""},
		{"Bearer", ""},
		{"", ""},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.header != "" {
			req.Header.Set("Authorization", tc.header)
		}
		if got := bearerToken(req); got != tc.want {
			t.Errorf("header=%q: got %q, want %q", tc.header, got, tc.want)
		}
	}
}

func TestAuthenticateRejectsInvalidAndExpiredJWT(t *testing.T) {
	svc := &Service{
		cfg: config.Auth{
			AccessSecret: "0123456789abcdef0123456789abcdef",
			AccessTTL:    15 * time.Minute,
		},
	}

	// 1. 错误密钥签名的 token
	badSig, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, accessClaims{
		Role: string(identity.RoleAdmin),
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "u1",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}).SignedString([]byte("wrong-secret-wrong-secret-123456"))
	if _, err := svc.Authenticate(context.Background(), badSig); err == nil {
		t.Fatal("expected error for wrong signing key")
	}

	// 2. alg=none 必须拒绝
	noneTok, _ := jwt.NewWithClaims(jwt.SigningMethodNone, accessClaims{
		Role: string(identity.RoleAdmin),
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "u1",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if _, err := svc.Authenticate(context.Background(), noneTok); err == nil {
		t.Fatal("expected error for alg=none token")
	}

	// 3. 过期 token 返回 TOKEN_EXPIRED
	expired, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, accessClaims{
		Role: string(identity.RoleAdmin),
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "u1",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
		},
	}).SignedString([]byte(svc.cfg.AccessSecret))
	_, err := svc.Authenticate(context.Background(), expired)
	var appErr *apperr.Error
	if !errors.As(err, &appErr) || appErr.Code != apperr.CodeTokenExpired {
		t.Fatalf("expected CodeTokenExpired, got %v", err)
	}
}

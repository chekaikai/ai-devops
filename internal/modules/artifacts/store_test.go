package artifacts

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSignURLAndVerify(t *testing.T) {
	s := NewStore("/tmp/artifacts-test", []byte("0123456789abcdef0123456789abcdef"))

	rel := s.RelPath("auth-service", "1.4.2", "jar")
	if rel != "auth-service/1.4.2.jar" {
		t.Fatalf("RelPath = %q", rel)
	}

	url := s.SignURL(rel)
	if !strings.HasPrefix(url, "/api/artifacts/auth-service/1.4.2.jar?exp=") {
		t.Fatalf("SignURL = %q", url)
	}

	// 解析出 exp 与 sig，验证 Verify 通过。
	query := strings.SplitN(url, "?", 2)
	if len(query) != 2 {
		t.Fatalf("URL 缺少查询串: %q", url)
	}
	params := strings.Split(query[1], "&")
	var expStr, sig string
	for _, p := range params {
		if strings.HasPrefix(p, "exp=") {
			expStr = strings.TrimPrefix(p, "exp=")
		}
		if strings.HasPrefix(p, "sig=") {
			sig = strings.TrimPrefix(p, "sig=")
		}
	}
	var exp int64
	if expStr != "" {
		exp, _ = strconv.ParseInt(expStr, 10, 64)
	}
	if !s.Verify(rel, exp, sig) {
		t.Fatalf("合法签名应通过校验")
	}

	// 篡改路径应失败。
	if s.Verify("other-service/1.4.2.jar", exp, sig) {
		t.Fatalf("篡改路径不应通过校验")
	}
	// 篡改签名应失败。
	if s.Verify(rel, exp, "deadbeef") {
		t.Fatalf("篡改签名不应通过校验")
	}
}

func TestVerifyExpired(t *testing.T) {
	s := NewStore("/tmp/artifacts-test", []byte("0123456789abcdef0123456789abcdef"))
	rel := "svc/1.0.0.jar"
	exp := time.Now().Add(-time.Hour).Unix()
	sig := s.sign(rel, exp)
	if s.Verify(rel, exp, sig) {
		t.Fatalf("过期签名不应通过校验")
	}
}

func TestSanitizeRel(t *testing.T) {
	cases := map[string]string{
		"../etc/passwd":  "etc/passwd",
		"a/../../b":      "a/b",
		"/abs/path":      "abs/path",
		"..":             "",
		"svc/1.0.0.jar":  "svc/1.0.0.jar",
		"svc\\1.0.0.jar": "svc/1.0.0.jar",
		"svc//1.0.0.jar": "svc/1.0.0.jar",
	}
	for in, want := range cases {
		if got := sanitizeRel(in); got != want {
			t.Errorf("sanitizeRel(%q) = %q, want %q", in, got, want)
		}
	}
}

package artifacts

import (
	"errors"
	"os"
	"path/filepath"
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

func TestList(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir, []byte("0123456789abcdef0123456789abcdef"))

	// 目录尚不存在时应返回空列表而不是报错。
	items, err := s.List()
	if err != nil {
		t.Fatalf("目录不存在时 List 不应报错: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("空目录应返回空列表, got %d", len(items))
	}

	// 写入两个制品（第二个更新），并放一个无扩展名文件验证字段解析。
	mustWrite(t, filepath.Join(dir, "auth-service", "1.4.2.jar"), "old")
	mustWrite(t, filepath.Join(dir, "auth-service", "1.5.0.jar"), "new")

	items, err = s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("应列出 2 个制品, got %d", len(items))
	}
	// 按修改时间倒序：1.5.0 在后写入应排最前。
	if items[0].Name != "1.5.0.jar" {
		t.Fatalf("最新制品应排最前, got %q", items[0].Name)
	}
	if items[0].Service != "auth-service" || items[0].Version != "1.5.0" {
		t.Fatalf("字段解析错误: %+v", items[0])
	}
	if items[0].Size != 3 {
		t.Fatalf("Size = %d", items[0].Size)
	}
	if items[0].ModifiedAt == "" {
		t.Fatalf("ModifiedAt 不应为空")
	}
}

func TestOpenPathTraversal(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir, []byte("0123456789abcdef0123456789abcdef"))
	mustWrite(t, filepath.Join(dir, "svc", "1.0.0.jar"), "ok")

	// 正常路径可以打开。
	f, info, err := s.Open("svc/1.0.0.jar")
	if err != nil {
		t.Fatalf("打开正常制品: %v", err)
	}
	_ = f.Close()
	if info.Size() != 2 {
		t.Fatalf("Size = %d", info.Size())
	}

	// ../ 穿越应被拒绝。
	if _, _, err := s.Open("../README.md"); err == nil {
		t.Fatalf("../ 穿越应被拒绝")
	}
	// 双重 ../ 也应被拒绝。
	if _, _, err := s.Open("a/../../.env"); err == nil {
		t.Fatalf("a/../../.env 应被拒绝")
	}
	// 目录不允许打开。
	if _, _, err := s.Open("svc"); err == nil {
		t.Fatalf("目录不应被当作制品打开")
	}
	// 不存在的制品返回 os.ErrNotExist。
	if _, _, err := s.Open("svc/nope.jar"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("不存在应返回 ErrNotExist, got %v", err)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

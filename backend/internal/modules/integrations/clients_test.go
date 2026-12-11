package integrations

import (
	"strings"
	"testing"
)

func TestNormalizeGitLabBase(t *testing.T) {
	cases := map[string]string{
		"https://gitlab.example.com":             "https://gitlab.example.com",
		"https://gitlab.example.com/":            "https://gitlab.example.com",
		"https://gitlab.example.com/api/v4":      "https://gitlab.example.com",
		"https://gitlab.example.com/api/v4/":     "https://gitlab.example.com",
		"https://example.com/gitlab/api/v4":      "https://example.com/gitlab",
		" https://gitlab.example.com/api/v4/// ": "https://gitlab.example.com",
		"https://gitlab.example.com/group/app":   "https://gitlab.example.com/group/app",
	}
	for input, want := range cases {
		if got := normalizeGitLabBase(input); got != want {
			t.Fatalf("normalizeGitLabBase(%q) = %q，期望 %q", input, got, want)
		}
	}
}

func TestGitLabNotFoundHint(t *testing.T) {
	gitee := gitlabNotFoundHint("https://gitee.com")
	if !strings.Contains(gitee, "Gitee") || !strings.Contains(gitee, "/api/v5") {
		t.Fatalf("Gitee 地址应给出专门提示，实际: %s", gitee)
	}
	generic := gitlabNotFoundHint("https://gitlab.example.com")
	if !strings.Contains(generic, "/api/v4") || !strings.Contains(generic, "根地址") {
		t.Fatalf("通用 404 提示应包含排查方向，实际: %s", generic)
	}
	github := gitlabNotFoundHint("https://github.com")
	if !strings.Contains(github, "GitHub") {
		t.Fatalf("GitHub 地址应给出专门提示，实际: %s", github)
	}
}

func TestNormalizeGiteeBase(t *testing.T) {
	cases := map[string]string{
		"https://gitee.com":           "https://gitee.com",
		"https://gitee.com/":          "https://gitee.com",
		"https://gitee.com/api/v5":    "https://gitee.com",
		" https://gitee.com/api/v5/ ": "https://gitee.com",
		"https://gitee.example.com":   "https://gitee.example.com",
		"":                            "https://gitee.com",
	}
	for input, want := range cases {
		if got := normalizeGiteeBase(input); got != want {
			t.Fatalf("normalizeGiteeBase(%q) = %q，期望 %q", input, got, want)
		}
	}
}

func TestGiteeRepoPath(t *testing.T) {
	got, err := giteeRepoPath("group/app")
	if err != nil || got != "/api/v5/repos/group/app" {
		t.Fatalf("repoPath = %q, err=%v", got, err)
	}
	if _, err := giteeRepoPath("no-slash"); err == nil {
		t.Fatal("单段项目名应报错")
	}
}

func TestGiteeNotFoundHint(t *testing.T) {
	hint := giteeNotFoundHint("https://gitee.com")
	if !strings.Contains(hint, "api/v5") {
		t.Fatalf("提示应包含 /api/v5 排查方向: %s", hint)
	}
	other := giteeNotFoundHint("https://gitlab.example.com")
	if !strings.Contains(other, "不是 Gitee") {
		t.Fatalf("非 Gitee 域名应提示地址不对: %s", other)
	}
}

func TestNormalizeProjectRef(t *testing.T) {
	cases := map[string]string{
		"che-kaikai_admin/devops-backend":                     "che-kaikai_admin/devops-backend",
		"che-kaikai_admin/devops-backend.git":                 "che-kaikai_admin/devops-backend",
		"https://gitee.com/che-kaikai_admin/hello-docker.git": "che-kaikai_admin/hello-docker",
		"https://gitlab.example.com/group/app.git/":           "group/app",
		"git@gitee.com:che-kaikai_admin/hello-docker.git":     "che-kaikai_admin/hello-docker",
		"  group/app/  ": "group/app",
		"":               "",
	}
	for input, want := range cases {
		if got := normalizeProjectRef(input); got != want {
			t.Fatalf("normalizeProjectRef(%q) = %q，期望 %q", input, got, want)
		}
	}
}

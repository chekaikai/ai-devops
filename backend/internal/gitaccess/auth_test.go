package gitaccess

import (
	"strings"
	"testing"
)

func TestCredentials(t *testing.T) {
	if err := ValidateURL("ssh://git@localhost/app"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"https://ci:example-token@localhost/app", "ssh://ci:example-token@localhost/app", "https://localhost/app?token=example-token"} {
		if err := ValidateURL(raw); err == nil {
			t.Fatalf("accepted credential-bearing URL")
		}
	}
	if msg := Redact("ci:example-token / example-token", "ci:example-token"); strings.Contains(msg, "example-token") {
		t.Fatal("password visible")
	}
}

// 构建日志里出现凭据的形态不止一种：完整 userinfo、裸密码、
// 以及 git 把 userinfo 百分号转义后回显的形式。任何一种漏掉都等于泄露。
func TestRedactCoversEncodedAndBareSecrets(t *testing.T) {
	cred := "ci:p@ss/w0rd"
	encoded := "p%40ss%2Fw0rd"
	lines := []string{
		"fatal: unable to access 'https://ci:p@ss/w0rd@git.example.com/repo'",
		"remote: invalid credentials for p@ss/w0rd",
		"fatal: could not read from https://ci:" + encoded + "@git.example.com/repo",
	}
	for _, line := range lines {
		out := Redact(line, cred)
		if strings.Contains(out, "p@ss/w0rd") || strings.Contains(out, encoded) {
			t.Fatalf("secret leaked: %q -> %q", line, out)
		}
	}
	// 纯 token 形态（无冒号）也要整体脱敏。
	if out := Redact("token ghp_example_token value", "ghp_example_token"); strings.Contains(out, "ghp_example_token") {
		t.Fatalf("token leaked: %q", out)
	}
}

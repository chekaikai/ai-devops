package gitaccess

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Credential files live outside the checkout and are only exposed to the git process.
const Askpass = "#!/bin/sh\ncase \"$1\" in *Username*) cat \"$GIT_AUTH_DIR/user\";; *Password*) cat \"$GIT_AUTH_DIR/password\";; *) exit 1;; esac\n"

func Files(cred string) map[string]string {
	user, pass, ok := strings.Cut(cred, ":")
	if !ok {
		user, pass = "oauth2", cred
	}
	return map[string]string{"askpass": Askpass, "user": user, "password": pass}
}

func ValidateURL(raw string) error {
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("请使用不含凭据或查询参数的 Git 地址")
		}
		if u.User != nil {
			_, hasPassword := u.User.Password()
			if u.Scheme != "ssh" || hasPassword {
				return fmt.Errorf("请单独配置 Git 凭据")
			}
		}
	}
	return nil
}

func Environment(raw, cred string) ([]string, func(), error) {
	if err := ValidateURL(raw); err != nil {
		return nil, nil, err
	}
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if cred == "" {
		return env, func() {}, nil
	}
	dir, err := os.MkdirTemp("", "git-auth-*")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	for name, value := range Files(cred) {
		mode := os.FileMode(0600)
		if name == "askpass" {
			mode = 0700
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), mode); err != nil {
			cleanup()
			return nil, nil, err
		}
	}
	return append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=", "GIT_AUTH_DIR="+dir, "GIT_ASKPASS="+filepath.Join(dir, "askpass")), cleanup, nil
}

// Redact 覆盖构建日志里可能出现的凭据形态：
//   - 完整的 user:token（git 报错时最常见）；
//   - 只有 password / token 片段（部分命令回显只带这些）；
//   - URL 里被百分号转义过的形式（token 含 @ : / 时必然出现）。
//
// 只做「字面替换」不做正则：凭据内容是已知的，精确替换不会误伤正常日志。
func Redact(line, credential string) string {
	if credential == "" {
		return line
	}
	line = strings.ReplaceAll(line, credential, "***")
	if _, password, ok := strings.Cut(credential, ":"); ok && password != "" {
		for _, form := range []string{password, url.QueryEscape(password), url.PathEscape(password)} {
			if form != "" {
				line = strings.ReplaceAll(line, form, "***")
			}
		}
		return line
	}
	// 纯 token 形态：整体脱敏之外再补一次 URL 编码形式。
	if escaped := url.QueryEscape(credential); escaped != credential {
		line = strings.ReplaceAll(line, escaped, "***")
	}
	return line
}

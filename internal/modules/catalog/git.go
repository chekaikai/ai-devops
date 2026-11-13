package catalog

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/apperr"
)

// branchListTimeout 限制远端探测时间：仓库不可达时下拉框不能一直转圈。
const branchListTimeout = 20 * time.Second

// ListBranches 读取代码仓库的远端分支，供发布表单直接下拉选择。
//
// serviceID 命中服务目录时自动沿用该服务的代码地址与（加密保存的）git 凭据，
// 这样私有仓库也能列出分支；发布表单里新输入的服务还没有凭据，按公开仓库处理。
// repoURL 显式传入时优先使用它（用户刚改了地址，还没落库）。
func (s *Service) ListBranches(ctx context.Context, serviceID, repoURL string) ([]string, error) {
	repoURL = strings.TrimSpace(repoURL)
	credential := ""
	if id := strings.TrimSpace(serviceID); id != "" {
		row, err := s.repo.FindByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if row != nil {
			if repoURL == "" {
				repoURL = row.RepoURL
			}
			if row.GitCredential != "" && s.cipher != nil {
				credential, _ = s.cipher.Decrypt(row.GitCredential)
			}
		}
	}
	if repoURL == "" {
		return nil, apperr.Validation("请先填写代码地址", nil)
	}
	if err := validateRepoURL(repoURL); err != nil {
		return nil, err
	}

	// 凭据经 URL 内嵌，与构建时 git clone 的处理保持一致。
	fetchURL := repoURL
	if credential != "" {
		fetchURL = embedGitCredential(fetchURL, credential)
	}

	runCtx, cancel := context.WithTimeout(ctx, branchListTimeout)
	defer cancel()
	// --heads 只列分支不列 tag；参数直接传给 exec，不经过 shell，地址里的字符不会被解释。
	cmd := exec.CommandContext(runCtx, "git", "ls-remote", "--heads", fetchURL)
	// 禁止 git 交互式索要账号密码，否则接口会一直挂到超时。
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, apperr.Upstream("读取代码仓库分支超时，请确认仓库地址可访问", err)
		}
		// git 不同版本/协议下要凭据时的措辞差异很大，统一翻译成用户能操作的提示，
		// 否则前端只会看到「could not read Username」这种无从下手的原始报错。
		if isGitAuthFailure(string(out)) {
			return nil, apperr.Upstream("仓库需要鉴权或不存在：请确认地址正确、仓库已设为公开，或为该服务配置 Git 账号密码", err)
		}
		detail := redactGitOutput(string(out), credential)
		if detail == "" {
			detail = err.Error()
		}
		return nil, apperr.Upstream("读取代码仓库分支失败："+detail, err)
	}

	branches := make([]string, 0, 16)
	seen := make(map[string]bool)
	for _, line := range strings.Split(string(out), "\n") {
		// 每行形如：<sha>\trefs/heads/<branch>
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		name, ok := strings.CutPrefix(fields[1], "refs/heads/")
		if !ok || name == "" || seen[name] {
			continue
		}
		seen[name] = true
		branches = append(branches, name)
	}
	sort.Strings(branches)
	return branches, nil
}

// embedGitCredential 把凭据插入 http(s) 地址的 userinfo 段。
// 与 adapters/build 里的做法一致：https://host/repo → https://cred@host/repo。
func embedGitCredential(rawURL, cred string) string {
	for _, scheme := range []string{"https://", "http://"} {
		if strings.HasPrefix(rawURL, scheme) {
			return scheme + cred + "@" + strings.TrimPrefix(rawURL, scheme)
		}
	}
	return rawURL
}

// gitAuthHints 是要凭据时的典型输出：Gitee 私有仓库返回 401 Unauthorized，
// GitHub/GitLab 私有仓库在未授权时通常直接返回 404，SSH 地址则是 Permission denied。
var gitAuthHints = []string{
	"could not read username",
	"could not read password",
	"authentication failed",
	"terminal prompts disabled",
	"permission denied (publickey",
	"unauthorized",
	"403 forbidden",
	"404 not found",
	"repository not found",
}

func isGitAuthFailure(out string) bool {
	lower := strings.ToLower(out)
	for _, hint := range gitAuthHints {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

// redactGitOutput 从 git 的报错里去掉凭据，只留最后一行给用户看。
func redactGitOutput(out, credential string) string {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return ""
	}
	if credential != "" {
		trimmed = strings.ReplaceAll(trimmed, credential, "***")
	}
	lines := strings.Split(trimmed, "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if len(last) > 300 {
		last = last[:300]
	}
	return last
}

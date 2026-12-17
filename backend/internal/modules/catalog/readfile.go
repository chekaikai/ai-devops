package catalog

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/gitaccess"
)

// readFileTimeout 限制单次读取仓库文件的时长：远端不可达时导入/同步不能无限挂住。
const readFileTimeout = 40 * time.Second

// ReadFile 读取服务仓库指定分支上的文本文件，并返回该次读取对应的提交 SHA。
// branch 为空时使用服务默认分支；filePath 为空时读取 .ops-pipeline.yaml。
//
// 实现用「浅 fetch + git show」而不是 clone 整个仓库：读取一份 YAML 不需要工作区，
// 也避免大仓库克隆占用磁盘与时间。
func (s *Service) ReadFile(ctx context.Context, serviceID, branch, filePath string) ([]byte, string, error) {
	row, err := s.repo.FindByID(ctx, strings.TrimSpace(serviceID))
	if err != nil {
		return nil, "", err
	}
	if row == nil {
		return nil, "", apperr.NotFound("服务")
	}
	repoURL := strings.TrimSpace(row.RepoURL)
	if repoURL == "" {
		return nil, "", apperr.Validation("该服务未配置代码仓库地址，无法读取流水线文件", nil)
	}
	if strings.TrimSpace(branch) == "" {
		branch = strings.TrimSpace(row.DefaultBranch)
		if branch == "" {
			branch = "master"
		}
	}
	if strings.TrimSpace(filePath) == "" {
		filePath = ".ops-pipeline.yaml"
	}
	credential := ""
	if row.GitCredential != "" && s.cipher != nil {
		if plain, err := s.cipher.Decrypt(row.GitCredential); err == nil {
			credential = plain
		}
	}
	return readGitFile(ctx, repoURL, credential, branch, filePath)
}

// DefaultBranch 返回服务配置的默认分支（未配置时按 master 处理）。
func (s *Service) DefaultBranch(ctx context.Context, serviceID string) (string, error) {
	row, err := s.repo.FindByID(ctx, strings.TrimSpace(serviceID))
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", apperr.NotFound("服务")
	}
	if branch := strings.TrimSpace(row.DefaultBranch); branch != "" {
		return branch, nil
	}
	return "master", nil
}

func readGitFile(ctx context.Context, repoURL, credential, branch, filePath string) ([]byte, string, error) {
	if err := validateRepoURL(repoURL); err != nil {
		return nil, "", err
	}
	return readGitFileUnchecked(ctx, repoURL, credential, branch, filePath)
}

// readGitFileUnchecked 是 readGitFile 去掉地址校验的实现，单测可用本地仓库路径直接验证。
func readGitFileUnchecked(ctx context.Context, repoURL, credential, branch, filePath string) ([]byte, string, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" || strings.HasPrefix(branch, "-") || strings.ContainsAny(branch, " \t\r\n") {
		return nil, "", apperr.Validation("分支名不合法", nil)
	}
	clean, err := cleanRepoPath(filePath)
	if err != nil {
		return nil, "", err
	}
	env, cleanup, err := gitaccess.Environment(repoURL, credential)
	if err != nil {
		return nil, "", err
	}
	defer cleanup()

	dir, err := os.MkdirTemp("", "ops-pipeline-src-*")
	if err != nil {
		return nil, "", apperr.Internal("创建临时目录失败", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	runCtx, cancel := context.WithTimeout(ctx, readFileTimeout)
	defer cancel()
	run := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(runCtx, "git", args...)
		cmd.Dir = dir
		cmd.Env = env
		out, cmdErr := cmd.CombinedOutput()
		if cmdErr == nil {
			return out, nil
		}
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, apperr.Upstream("读取代码仓库超时，请确认仓库地址可访问", cmdErr)
		}
		output := string(out)
		if isGitAuthFailure(output) {
			return nil, apperr.Upstream("仓库需要鉴权或不存在：请确认地址正确、仓库已设为公开，或为该服务配置 Git 账号密码", cmdErr)
		}
		detail := redactGitOutput(output, credential)
		if detail == "" {
			detail = cmdErr.Error()
		}
		return nil, apperr.Upstream("读取代码仓库失败："+detail, cmdErr)
	}

	if _, err := run("init", "-q"); err != nil {
		return nil, "", err
	}
	if _, err := run("remote", "add", "origin", repoURL); err != nil {
		return nil, "", err
	}
	if _, err := run("fetch", "--depth", "1", "origin", branch); err != nil {
		return nil, "", err
	}
	shaOut, err := run("rev-parse", "FETCH_HEAD")
	if err != nil {
		return nil, "", err
	}
	commit := strings.TrimSpace(string(shaOut))
	content, err := run("show", commit+":"+clean)
	if err != nil {
		// 文件不存在与仓库错误的文案不同，单独翻译成可操作的提示。
		if strings.Contains(err.Error(), "does not exist") || strings.Contains(err.Error(), "exists on disk, but not in") {
			return nil, "", apperr.NotFound("仓库 " + branch + " 分支上的 " + clean)
		}
		return nil, "", err
	}
	return content, commit, nil
}

// cleanRepoPath 规范化仓库内相对路径并拒绝越界路径。
func cleanRepoPath(raw string) (string, error) {
	value := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	value = strings.TrimPrefix(value, "./")
	if value == "" {
		return "", apperr.Validation("流水线文件路径不能为空", nil)
	}
	if strings.HasPrefix(value, "/") {
		return "", apperr.Validation("流水线文件路径必须是仓库内的相对路径", nil)
	}
	cleaned := path.Clean(value)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", apperr.Validation("流水线文件路径不能越出仓库目录", nil)
	}
	return cleaned, nil
}

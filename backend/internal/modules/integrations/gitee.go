package integrations

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/httpx"
)

// Gitee 是 Gitee（码云）OpenAPI v5 客户端。
//
// 与 GitLab 的区别：
//   - 鉴权走 access_token 查询参数，而不是 PRIVATE-TOKEN 请求头；
//   - 路径前缀是 /api/v5，不是 /api/v4；
//   - 仓库用 owner/repo 两段路径，没有「数字项目 ID」的概念。
//
// 对外仍然返回 GitLabProject / GitLabBranch / GitLabCommit，
// 这样服务层与前端下拉框不需要区分两种代码托管。
type Gitee struct {
	client *httpx.Client
	token  string
	base   string
}

// normalizeGiteeBase 去掉误填的 /api/v5 后缀，保留自定义域名（Gitee 企业版/私有化）。
func normalizeGiteeBase(raw string) string {
	base := strings.TrimSpace(raw)
	if base == "" {
		base = "https://gitee.com"
	}
	for {
		base = strings.TrimRight(base, "/")
		if strings.HasSuffix(strings.ToLower(base), "/api/v5") {
			base = base[:len(base)-len("/api/v5")]
			continue
		}
		break
	}
	return strings.TrimRight(base, "/")
}

func NewGitee(baseURL, token string, verifySSL bool) (*Gitee, error) {
	base := normalizeGiteeBase(baseURL)
	client, err := httpx.New(base, httpx.Options{
		Timeout:     20 * time.Second,
		InsecureTLS: !verifySSL,
	})
	if err != nil {
		return nil, err
	}
	return &Gitee{client: client, token: token, base: base}, nil
}

func (g *Gitee) withToken(path string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "access_token=" + url.QueryEscape(g.token)
}

func giteeNotFoundHint(base string) string {
	host := ""
	if parsed, err := url.Parse(base); err == nil {
		host = strings.ToLower(parsed.Hostname())
	}
	if host != "" && !strings.Contains(host, "gitee") {
		return fmt.Sprintf("Gitee API /api/v5 不存在（HTTP 404，目标 %s）：该地址看起来不是 Gitee 实例，请填写 Gitee 站点根地址（如 https://gitee.com）", host)
	}
	return "Gitee API /api/v5 不存在（HTTP 404）：请填写 Gitee 站点根地址，例如 https://gitee.com，不要填写具体仓库页面"
}

// Ping 验证 Token 并返回当前账号。
func (g *Gitee) Ping(ctx context.Context) (GitLabUser, error) {
	resp, err := g.client.Get(ctx, g.withToken("/api/v5/user"))
	if err != nil {
		return GitLabUser{}, err
	}
	if resp.Status == 401 || resp.Status == 403 {
		return GitLabUser{}, fmt.Errorf("认证失败（HTTP %d）：Access Token 无效、已过期或缺少 projects 权限", resp.Status)
	}
	if resp.Status == 404 {
		return GitLabUser{}, fmt.Errorf("%s", giteeNotFoundHint(g.base))
	}
	if err := resp.EnsureOK("访问 Gitee"); err != nil {
		return GitLabUser{}, err
	}
	var payload struct {
		Login string `json:"login"`
		Name  string `json:"name"`
	}
	if err := resp.JSON(&payload); err != nil {
		return GitLabUser{}, err
	}
	return GitLabUser{Username: payload.Login, Name: payload.Name}, nil
}

// Projects 返回当前账号可见的仓库。Gitee 的搜索参数在不同版本间不一致，
// 这里统一拉一页后按 full_name 在前端侧过滤，行为可预期。
func (g *Gitee) Projects(ctx context.Context, search string, limit int) ([]GitLabProject, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	path := g.withToken(fmt.Sprintf("/api/v5/user/repos?per_page=%d&page=1&sort=updated", limit))
	resp, err := g.client.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	if resp.Status == 401 || resp.Status == 403 {
		return nil, fmt.Errorf("认证失败（HTTP %d）：Access Token 缺少 projects 权限", resp.Status)
	}
	if resp.Status == 404 {
		return nil, fmt.Errorf("%s", giteeNotFoundHint(g.base))
	}
	if err := resp.EnsureOK("读取 Gitee 仓库列表"); err != nil {
		return nil, err
	}

	var payload []struct {
		ID            int    `json:"id"`
		FullName      string `json:"full_name"`
		HumanName     string `json:"human_name"`
		Name          string `json:"name"`
		DefaultBranch string `json:"default_branch"`
		HTMLURL       string `json:"html_url"`
		UpdatedAt     string `json:"updated_at"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}

	keyword := strings.ToLower(strings.TrimSpace(search))
	out := make([]GitLabProject, 0, len(payload))
	for _, item := range payload {
		name := item.HumanName
		if name == "" {
			name = item.Name
		}
		if keyword != "" &&
			!strings.Contains(strings.ToLower(item.FullName), keyword) &&
			!strings.Contains(strings.ToLower(name), keyword) {
			continue
		}
		out = append(out, GitLabProject{
			ID:                item.ID,
			PathWithNamespace: item.FullName,
			Name:              name,
			DefaultBranch:     item.DefaultBranch,
			WebURL:            item.HTMLURL,
			LastActivityAt:    item.UpdatedAt,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// giteeRepoPath 把 "owner/repo" 拆成两段分别转义，拼成 /repos/{owner}/{repo}。
func giteeRepoPath(project string) (string, error) {
	trimmed := normalizeProjectRef(project)
	parts := strings.Split(trimmed, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("Gitee 项目需要写成 owner/repo 形式，当前为 %q", project)
	}
	segments := make([]string, 0, len(parts))
	for _, part := range parts {
		segments = append(segments, url.PathEscape(part))
	}
	return "/api/v5/repos/" + strings.Join(segments, "/"), nil
}

func (g *Gitee) Branches(ctx context.Context, project string, limit int) ([]GitLabBranch, error) {
	repoPath, err := giteeRepoPath(project)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	path := g.withToken(fmt.Sprintf("%s/branches?per_page=%d", repoPath, limit))
	resp, err := g.client.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	if resp.Status == 404 {
		return nil, fmt.Errorf("Gitee 仓库 %q 不存在或 Token 无权访问", project)
	}
	if err := resp.EnsureOK("读取分支列表"); err != nil {
		return nil, err
	}

	var payload []struct {
		Name   string `json:"name"`
		Commit struct {
			SHA  string `json:"sha"`
			Date string `json:"date"`
		} `json:"commit"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}

	out := make([]GitLabBranch, 0, len(payload))
	for _, item := range payload {
		branch := GitLabBranch{Name: item.Name}
		branch.Commit.ID = item.Commit.SHA
		branch.Commit.ShortID = shortSHA(item.Commit.SHA)
		branch.Commit.CreatedAt = item.Commit.Date
		out = append(out, branch)
	}
	return out, nil
}

func (g *Gitee) Commits(ctx context.Context, project, branch string, limit int) ([]GitLabCommit, error) {
	repoPath, err := giteeRepoPath(project)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	path := g.withToken(fmt.Sprintf("%s/commits?per_page=%d", repoPath, limit))
	if strings.TrimSpace(branch) != "" {
		path += "&sha=" + url.QueryEscape(strings.TrimSpace(branch))
	}
	resp, err := g.client.Get(ctx, path)
	if err != nil {
		return nil, err
	}
	if resp.Status == 404 {
		return nil, fmt.Errorf("Gitee 仓库 %q 不存在、分支不存在或 Token 无权访问", project)
	}
	if err := resp.EnsureOK("读取提交记录"); err != nil {
		return nil, err
	}

	var payload []struct {
		SHA     string `json:"sha"`
		HTMLURL string `json:"html_url"`
		Commit  struct {
			Message string `json:"message"`
			Author  struct {
				Name string `json:"name"`
				Date string `json:"date"`
			} `json:"author"`
		} `json:"commit"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}

	out := make([]GitLabCommit, 0, len(payload))
	for _, item := range payload {
		title := item.Commit.Message
		if idx := strings.IndexAny(title, "\r\n"); idx >= 0 {
			title = title[:idx]
		}
		out = append(out, GitLabCommit{
			ID:            item.SHA,
			ShortID:       shortSHA(item.SHA),
			Title:         title,
			AuthorName:    item.Commit.Author.Name,
			CreatedAt:     item.Commit.Author.Date,
			WebURL:        item.HTMLURL,
			CommittedDate: item.Commit.Author.Date,
		})
	}
	return out, nil
}

func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// 编译期断言：Gitee 与 GitLab 在服务层可以互换使用。
var _ repoHost = (*Gitee)(nil)
var _ repoHost = (*GitLab)(nil)

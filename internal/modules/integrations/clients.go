package integrations

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/httpx"
	"github.com/pcxx/ops-platform/internal/ports"
)

// ── Jenkins ────────────────────────────────────────────────

// JenkinsInfo 是连通性测试返回的信息。
type JenkinsInfo struct {
	Version string `json:"version"`
	Mode    string `json:"mode"`
	Node    string `json:"nodeDescription"`
}

// JenkinsJob 是下拉框里的一项。
type JenkinsJob struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Color string `json:"color"`
}

type Jenkins struct {
	client *httpx.Client
}

// NewJenkins 构造客户端。verifySSL=false 是内网自签证书的常见场景，
// 由用户在界面上显式勾选，不能默认放开。
func NewJenkins(baseURL, user, token string, verifySSL bool) (*Jenkins, error) {
	client, err := httpx.New(baseURL, httpx.Options{
		Timeout:     20 * time.Second,
		InsecureTLS: !verifySSL,
		BasicUser:   strings.TrimSpace(user),
		BasicPass:   token,
	})
	if err != nil {
		return nil, err
	}
	return &Jenkins{client: client}, nil
}

// jobPath 把 "folder/app-build" 转成 "/job/folder/job/app-build"。
// Jenkins 的文件夹任务就是这样拼 URL 的，直接拼任务名会 404。
func jobPath(job string) string {
	segments := strings.Split(strings.Trim(job, "/"), "/")
	parts := make([]string, 0, len(segments)*2)
	for _, seg := range segments {
		if seg == "" {
			continue
		}
		parts = append(parts, "job", url.PathEscape(seg))
	}
	return "/" + strings.Join(parts, "/")
}

// Ping 验证地址与凭据。选择 /api/json 而不是 / 首页：
// 首页在未登录时也会返回 200 的登录页，根本判断不出凭据对不对。
func (j *Jenkins) Ping(ctx context.Context) (JenkinsInfo, error) {
	resp, err := j.client.Get(ctx, "/api/json?tree=mode,nodeDescription")
	if err != nil {
		return JenkinsInfo{}, err
	}
	if resp.Status == 401 || resp.Status == 403 {
		return JenkinsInfo{}, fmt.Errorf("认证失败（HTTP %d）：账号或 API Token 不正确，或该账号无 Overall/Read 权限", resp.Status)
	}
	if err := resp.EnsureOK("访问 Jenkins"); err != nil {
		return JenkinsInfo{}, err
	}

	var info JenkinsInfo
	_ = resp.JSON(&info)
	// 版本在响应头里，body 里没有。
	info.Version = resp.Header.Get("X-Jenkins")
	return info, nil
}

// Jobs 返回可触发的任务列表（含文件夹下的一层子任务）。
func (j *Jenkins) Jobs(ctx context.Context) ([]JenkinsJob, error) {
	const tree = "jobs[name,url,color,_class]"
	resp, err := j.client.Get(ctx, "/api/json?tree="+url.QueryEscape(tree))
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("读取 Jenkins 任务列表"); err != nil {
		return nil, err
	}

	var payload struct {
		Jobs []struct {
			Name  string `json:"name"`
			URL   string `json:"url"`
			Color string `json:"color"`
			Class string `json:"_class"`
		} `json:"jobs"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}

	out := make([]JenkinsJob, 0, len(payload.Jobs))
	for _, item := range payload.Jobs {
		out = append(out, JenkinsJob{Name: item.Name, URL: item.URL, Color: item.Color})
	}
	return out, nil
}

// crumb 取 CSRF 令牌。部分 Jenkins 开启「防止跨站请求伪造」后
// 不带 crumb 的 POST 会被 403，而用 API Token 认证时也要带。取不到就跳过。
func (j *Jenkins) crumb(ctx context.Context) (string, string) {
	resp, err := j.client.Get(ctx, "/crumbIssuer/api/json")
	if err != nil || !resp.OK() {
		return "", ""
	}
	var payload struct {
		Crumb             string `json:"crumb"`
		CrumbRequestField string `json:"crumbRequestField"`
	}
	if err := resp.JSON(&payload); err != nil {
		return "", ""
	}
	return payload.CrumbRequestField, payload.Crumb
}

// TriggerBuild 触发一次构建并返回队列 ID。有参数时走 buildWithParameters。
func (j *Jenkins) TriggerBuild(ctx context.Context, job string, params map[string]string) (string, error) {
	path := jobPath(job)
	if len(params) > 0 {
		path += "/buildWithParameters"
		query := url.Values{}
		for k, v := range params {
			query.Set(k, v)
		}
		path += "?" + query.Encode()
	} else {
		path += "/build"
	}

	req, err := j.client.Do(ctx, "POST", path, nil)
	if err != nil {
		return "", err
	}
	if req.Status == 404 {
		return "", fmt.Errorf("Jenkins 任务 %q 不存在，请检查任务名与文件夹路径", job)
	}
	// 201 是正常入队状态；部分版本返回 200。
	if !req.OK() {
		return "", fmt.Errorf("触发构建失败（HTTP %d）：%s", req.Status, req.Snippet())
	}
	location := req.Header.Get("Location")
	queueID := strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(location, "/queue/item/")), "/")
	if queueID == "" {
		return "", fmt.Errorf("Jenkins 未返回队列 ID（Location 头为空），无法跟踪构建进度")
	}
	return queueID, nil
}

// WaitForBuild 把队列项解析成实际构建号。
//
// 为什么要等：入队不等于开始执行，队列里可能排着别的任务。
// 直接返回 0 会让流水线日志出现「构建 #0」，用户完全无法判断发生了什么。
func (j *Jenkins) WaitForBuild(ctx context.Context, queueID string, timeout time.Duration) (int, error) {
	deadline := time.Now().Add(timeout)
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		resp, err := j.client.Get(ctx, "/queue/item/"+url.PathEscape(queueID)+"/api/json?tree=executable[number],why,cancelled")
		if err != nil {
			return 0, err
		}
		if resp.OK() {
			var payload struct {
				Executable *struct {
					Number int `json:"number"`
				} `json:"executable"`
				Why       string `json:"why"`
				Cancelled bool   `json:"cancelled"`
			}
			if err := resp.JSON(&payload); err == nil {
				if payload.Executable != nil && payload.Executable.Number > 0 {
					return payload.Executable.Number, nil
				}
				if payload.Cancelled {
					return 0, fmt.Errorf("构建在队列中被取消")
				}
			}
		}
		if time.Now().After(deadline) {
			reason := "队列等待超时"
			return 0, fmt.Errorf("%s（%s）：可能没有空闲执行器，或任务被上游锁占用", reason, timeout)
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(700 * time.Millisecond):
		}
	}
}

// BuildStatus 返回构建是否在跑、结果，以及增量日志。
func (j *Jenkins) BuildStatus(ctx context.Context, job string, buildNo int) (ports.BuildStatus, error) {
	base := jobPath(job) + "/" + strconv.Itoa(buildNo)

	resp, err := j.client.Get(ctx, base+"/api/json?tree=building,result,number")
	if err != nil {
		return ports.BuildStatus{}, err
	}
	if resp.Status == 404 {
		return ports.BuildStatus{}, fmt.Errorf("构建 #%d 不存在（任务可能被清理）", buildNo)
	}
	if err := resp.EnsureOK("读取构建状态"); err != nil {
		return ports.BuildStatus{}, err
	}

	var payload struct {
		Building bool   `json:"building"`
		Result   string `json:"result"`
		Number   int    `json:"number"`
	}
	if err := resp.JSON(&payload); err != nil {
		return ports.BuildStatus{}, err
	}

	status := ports.BuildStatus{Building: payload.Building, Result: payload.Result}

	// 控制台日志用纯文本接口。构建中读取是增量安全的：
	// Runner 自己按行数去重，这里返回全量即可。
	if logs, err := j.ConsoleText(ctx, job, buildNo); err == nil {
		status.Log = logs
	}
	return status, nil
}

// ConsoleText 读取构建控制台输出。
// 单独走 text 接口而不是从 api/json 里取，是因为有些插件会把日志塞进 JSON 导致体积爆炸。
func (j *Jenkins) ConsoleText(ctx context.Context, job string, buildNo int) (string, error) {
	path := jobPath(job) + "/" + strconv.Itoa(buildNo) + "/consoleText"
	resp, err := j.client.Get(ctx, path)
	if err != nil {
		return "", err
	}
	if !resp.OK() {
		return "", fmt.Errorf("读取控制台日志失败（HTTP %d）", resp.Status)
	}
	return string(resp.Body), nil
}

// Adapter 让 Jenkins 客户端满足 ports.Jenkins，发布流水线只依赖接口。
type Adapter struct {
	client *Jenkins
}

func NewJenkinsAdapter(client *Jenkins) *Adapter { return &Adapter{client: client} }

func (a *Adapter) TriggerBuild(ctx context.Context, job string, params map[string]string) (ports.BuildRef, error) {
	queueID, err := a.client.TriggerBuild(ctx, job, params)
	if err != nil {
		return ports.BuildRef{}, err
	}
	buildNo, err := a.client.WaitForBuild(ctx, queueID, 20*time.Second)
	if err != nil {
		return ports.BuildRef{QueueID: queueID}, err
	}
	return ports.BuildRef{QueueID: queueID, BuildNo: buildNo}, nil
}

func (a *Adapter) GetBuildStatus(ctx context.Context, job string, buildNo int) (ports.BuildStatus, error) {
	return a.client.BuildStatus(ctx, job, buildNo)
}

// ── GitLab ────────────────────────────────────────────────

// GitLabUser 是连通性测试返回的当前账号。
type GitLabUser struct {
	Username string `json:"username"`
	Name     string `json:"name"`
}

// GitLabProject 是仓库下拉框里的一项。
type GitLabProject struct {
	ID                int    `json:"id"`
	PathWithNamespace string `json:"pathWithNamespace"`
	Name              string `json:"name"`
	DefaultBranch     string `json:"defaultBranch"`
	WebURL            string `json:"webUrl"`
	LastActivityAt    string `json:"lastActivityAt"`
}

// GitLabBranch 是分支。
type GitLabBranch struct {
	Name      string `json:"name"`
	Default   bool   `json:"default"`
	Protected bool   `json:"protected"`
	Commit    struct {
		ID        string `json:"id"`
		ShortID   string `json:"shortId"`
		Title     string `json:"title"`
		CreatedAt string `json:"createdAt"`
	} `json:"commit"`
}

// GitLabCommit 是提交记录。
type GitLabCommit struct {
	ID            string `json:"id"`
	ShortID       string `json:"shortId"`
	Title         string `json:"title"`
	AuthorName    string `json:"authorName"`
	CreatedAt     string `json:"createdAt"`
	WebURL        string `json:"webUrl"`
	CommittedDate string `json:"committedDate"`
}

type GitLab struct {
	client *httpx.Client
}

func NewGitLab(baseURL, token string, verifySSL bool) (*GitLab, error) {
	client, err := httpx.New(baseURL, httpx.Options{
		Timeout:     20 * time.Second,
		InsecureTLS: !verifySSL,
		Headers:     map[string]string{"PRIVATE-TOKEN": token},
	})
	if err != nil {
		return nil, err
	}
	return &GitLab{client: client}, nil
}

// Ping 用 /api/v4/user 验证 token，能顺便把账号名显示出来，
// 用户一眼就能确认「这个 token 是谁的」。
func (g *GitLab) Ping(ctx context.Context) (GitLabUser, error) {
	resp, err := g.client.Get(ctx, "/api/v4/user")
	if err != nil {
		return GitLabUser{}, err
	}
	if resp.Status == 401 {
		return GitLabUser{}, fmt.Errorf("认证失败（HTTP 401）：Personal Access Token 无效或已过期，需要 api 或 read_api 权限")
	}
	if err := resp.EnsureOK("访问 GitLab"); err != nil {
		return GitLabUser{}, err
	}
	var user GitLabUser
	if err := resp.JSON(&user); err != nil {
		return GitLabUser{}, err
	}
	return user, nil
}

// Projects 返回当前账号可见的项目。search 为空时按最近活跃排序。
func (g *GitLab) Projects(ctx context.Context, search string, limit int) ([]GitLabProject, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	query := url.Values{}
	query.Set("per_page", strconv.Itoa(limit))
	query.Set("order_by", "last_activity_at")
	query.Set("simple", "true")
	if strings.TrimSpace(search) != "" {
		query.Set("search", strings.TrimSpace(search))
	}

	resp, err := g.client.Get(ctx, "/api/v4/projects?"+query.Encode())
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("读取 GitLab 项目列表"); err != nil {
		return nil, err
	}

	var payload []struct {
		ID                int    `json:"id"`
		PathWithNamespace string `json:"path_with_namespace"`
		Name              string `json:"name"`
		DefaultBranch     string `json:"default_branch"`
		WebURL            string `json:"web_url"`
		LastActivityAt    string `json:"last_activity_at"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}

	out := make([]GitLabProject, 0, len(payload))
	for _, p := range payload {
		out = append(out, GitLabProject{
			ID:                p.ID,
			PathWithNamespace: p.PathWithNamespace,
			Name:              p.Name,
			DefaultBranch:     p.DefaultBranch,
			WebURL:            p.WebURL,
			LastActivityAt:    p.LastActivityAt,
		})
	}
	return out, nil
}

// projectRef 允许同时用数字 ID 和 path（group/app）访问。
// path 必须整体 url.PathEscape，否则斜杠会被当成路径分隔符，接口直接 404。
func projectRef(project string) string {
	trimmed := strings.TrimSpace(project)
	if trimmed == "" {
		return ""
	}
	return url.PathEscape(trimmed)
}

func (g *GitLab) Branches(ctx context.Context, project string, limit int) ([]GitLabBranch, error) {
	ref := projectRef(project)
	if ref == "" {
		return nil, fmt.Errorf("未指定 GitLab 项目")
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}

	resp, err := g.client.Get(ctx, fmt.Sprintf("/api/v4/projects/%s/repository/branches?per_page=%d", ref, limit))
	if err != nil {
		return nil, err
	}
	if resp.Status == 404 {
		return nil, fmt.Errorf("GitLab 项目 %q 不存在或 token 无权访问", project)
	}
	if err := resp.EnsureOK("读取分支列表"); err != nil {
		return nil, err
	}

	// 用独立的 raw DTO 解析：GitLab 返回 snake_case，而对外视图统一 camelCase。
	// 直接在同一个结构上打 snake_case tag 会让接口也输出 snake_case，前端类型就对不上了。
	var payload []struct {
		Name      string `json:"name"`
		Default   bool   `json:"default"`
		Protected bool   `json:"protected"`
		Commit    struct {
			ID        string `json:"id"`
			ShortID   string `json:"short_id"`
			Title     string `json:"title"`
			CreatedAt string `json:"created_at"`
		} `json:"commit"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	out := make([]GitLabBranch, 0, len(payload))
	for _, b := range payload {
		item := GitLabBranch{Name: b.Name, Default: b.Default, Protected: b.Protected}
		item.Commit.ID = b.Commit.ID
		item.Commit.ShortID = b.Commit.ShortID
		item.Commit.Title = b.Commit.Title
		item.Commit.CreatedAt = b.Commit.CreatedAt
		out = append(out, item)
	}
	return out, nil
}

func (g *GitLab) Commits(ctx context.Context, project, branch string, limit int) ([]GitLabCommit, error) {
	ref := projectRef(project)
	if ref == "" {
		return nil, fmt.Errorf("未指定 GitLab 项目")
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	query := url.Values{}
	query.Set("per_page", strconv.Itoa(limit))
	if strings.TrimSpace(branch) != "" {
		query.Set("ref_name", branch)
	}

	resp, err := g.client.Get(ctx, fmt.Sprintf("/api/v4/projects/%s/repository/commits?%s", ref, query.Encode()))
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("读取提交记录"); err != nil {
		return nil, err
	}

	var payload []struct {
		ID            string `json:"id"`
		ShortID       string `json:"short_id"`
		Title         string `json:"title"`
		AuthorName    string `json:"author_name"`
		CreatedAt     string `json:"created_at"`
		WebURL        string `json:"web_url"`
		CommittedDate string `json:"committed_date"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}

	out := make([]GitLabCommit, 0, len(payload))
	for _, c := range payload {
		out = append(out, GitLabCommit{
			ID: c.ID, ShortID: c.ShortID, Title: c.Title, AuthorName: c.AuthorName,
			CreatedAt: c.CreatedAt, WebURL: c.WebURL, CommittedDate: c.CommittedDate,
		})
	}
	return out, nil
}

package registries

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pcxx/ops-platform/internal/httpx"
)

// ImageItem 是仓库里的一个镜像（Repository）。
type ImageItem struct {
	Name          string `json:"name"`
	Project       string `json:"project"`
	ArtifactCount int    `json:"artifactCount"`
	UpdatedAt     string `json:"updatedAt"`
}

// TagItem 是镜像的一个 tag。Digest / PushedAt 只有 Harbor 项目 API 能给，
// 标准 Registry V2 的 tags/list 只返回名字，缺失字段留空由前端显示「—」。
type TagItem struct {
	Name     string `json:"name"`
	Digest   string `json:"digest"`
	Size     int64  `json:"size"`
	PushedAt string `json:"pushedAt"`
}

// challenge 是 /v2/ 返回 401 时的 WWW-Authenticate 内容。
type challenge struct {
	Scheme  string
	Realm   string
	Service string
}

var challengeKV = regexp.MustCompile(`([a-zA-Z]+)="([^"]*)"`)

func parseChallenge(header string) (challenge, error) {
	parts := strings.SplitN(strings.TrimSpace(header), " ", 2)
	out := challenge{Scheme: strings.ToLower(parts[0])}
	for _, kv := range challengeKV.FindAllStringSubmatch(header, -1) {
		switch strings.ToLower(kv[1]) {
		case "realm":
			out.Realm = kv[2]
		case "service":
			out.Service = kv[2]
		}
	}
	switch out.Scheme {
	case "basic":
		return out, nil
	case "bearer":
		if out.Realm == "" {
			return challenge{}, fmt.Errorf("bearer 鉴权响应缺少 realm，无法换取 token")
		}
		return out, nil
	default:
		return challenge{}, fmt.Errorf("不支持的仓库鉴权方式 %q", parts[0])
	}
}

// Client 绑定一个仓库配置，可并发使用。
//
// 不直接用 httpx 的静态 Bearer/Basic：Docker Registry V2 的 token 按 scope
// （registry:catalog:* 或 repository:foo:pull）动态签发，一个客户端在不同请求里
// 要带不同 token。这里把挑战应答与 token 缓存放在本包，HTTP 传输层仍复用 httpx。
type Client struct {
	row  Row
	http *httpx.Client
	user string
	pass string

	mu        sync.Mutex
	probed    bool
	anonymous bool
	ch        *challenge
	tokens    map[string]string
}

func NewClient(row Row, password string) (*Client, error) {
	httpClient, err := httpx.New(row.URL, httpx.Options{
		Timeout:      8 * time.Second,
		InsecureTLS:  row.InsecureTLS,
		MaxBodyBytes: 4 << 20,
	})
	if err != nil {
		return nil, err
	}
	return &Client{
		row: row, http: httpClient, user: row.Username, pass: password,
		tokens: map[string]string{},
	}, nil
}

// BasicHeader 给 Harbor 的 /api/v2.0 使用（该端点走 Basic 而不是 Bearer）。
func (c *Client) basicHeader() map[string]string {
	if c.user == "" && c.pass == "" {
		return nil
	}
	raw := base64.StdEncoding.EncodeToString([]byte(c.user + ":" + c.pass))
	return map[string]string{"Authorization": "Basic " + raw}
}

// authHeaders 返回本次请求要追加的鉴权头。
func (c *Client) authHeaders(ctx context.Context, scope string) (map[string]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.probed {
		resp, err := c.http.Get(ctx, "/v2/")
		if err != nil {
			return nil, err
		}
		switch {
		case resp.Status == http.StatusOK:
			c.probed, c.anonymous = true, true
		case resp.Status == 401:
			ch, err := parseChallenge(resp.Header.Get("WWW-Authenticate"))
			if err != nil {
				return nil, err
			}
			c.probed, c.ch = true, &ch
		default:
			return nil, fmt.Errorf("探测 /v2/ 失败（HTTP %d）：%s", resp.Status, resp.Snippet())
		}
	}
	if c.anonymous {
		return nil, nil
	}
	if c.ch.Scheme == "basic" {
		return c.basicHeader(), nil
	}
	if header, ok := c.tokens[scope]; ok {
		return map[string]string{"Authorization": header}, nil
	}
	header, err := c.fetchToken(ctx, *c.ch, scope)
	if err != nil {
		return nil, err
	}
	c.tokens[scope] = header
	return map[string]string{"Authorization": header}, nil
}

func (c *Client) fetchToken(ctx context.Context, ch challenge, scope string) (string, error) {
	parsed, err := url.Parse(ch.Realm)
	if err != nil || parsed.Host == "" {
		return "", fmt.Errorf("token 服务地址不合法: %s", ch.Realm)
	}
	q := url.Values{}
	if ch.Service != "" {
		q.Set("service", ch.Service)
	}
	if scope != "" {
		q.Set("scope", scope)
	}
	path := parsed.Path
	if path == "" {
		path = "/"
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}

	tokenClient, err := httpx.New(parsed.Scheme+"://"+parsed.Host, httpx.Options{
		Timeout:      8 * time.Second,
		InsecureTLS:  c.row.InsecureTLS,
		BasicUser:    c.user,
		BasicPass:    c.pass,
		MaxBodyBytes: 1 << 20,
	})
	if err != nil {
		return "", err
	}
	resp, err := tokenClient.Get(ctx, path)
	if err != nil {
		return "", err
	}
	if err := resp.EnsureOK("换取仓库 token"); err != nil {
		return "", err
	}
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := resp.JSON(&body); err != nil {
		return "", err
	}
	token := body.Token
	if token == "" {
		token = body.AccessToken
	}
	if token == "" {
		return "", fmt.Errorf("token 服务没有返回 token 字段，请检查仓库账号密码或权限")
	}
	return "Bearer " + token, nil
}

// do 发一次 Registry V2 请求；401 时清掉缓存的 token 再重试一次（token 过期是常态）。
func (c *Client) do(ctx context.Context, path, scope string, out any) error {
	for attempt := 0; attempt < 2; attempt++ {
		headers, err := c.authHeaders(ctx, scope)
		if err != nil {
			return err
		}
		resp, err := c.doRaw(ctx, path, headers)
		if err != nil {
			return err
		}
		if resp.Status == http.StatusUnauthorized && attempt == 0 {
			c.invalidate(scope)
			continue
		}
		if err := resp.EnsureOK("读取仓库 " + path); err != nil {
			return err
		}
		if out != nil {
			return resp.JSON(out)
		}
		return nil
	}
	return fmt.Errorf("仓库鉴权失败（HTTP 401），请检查账号密码与拉取权限")
}

func (c *Client) doRaw(ctx context.Context, path string, headers map[string]string) (*httpx.Response, error) {
	return c.http.DoWithHeaders(ctx, http.MethodGet, path, nil, "", headers)
}

// doHarbor 走 Harbor 的 /api/v2.0：该端点用 Basic 认证，与 Registry V2 的
// Bearer scope token 不是一套，混用会一直拿到 401。
func (c *Client) doHarbor(ctx context.Context, path string, out any) error {
	resp, err := c.doRaw(ctx, path, c.basicHeader())
	if err != nil {
		return err
	}
	if err := resp.EnsureOK("读取 Harbor " + path); err != nil {
		return err
	}
	return resp.JSON(out)
}

func (c *Client) invalidate(scope string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tokens, scope)
}

// Ping 校验连通性与凭据。返回 Registry V2 版本号（多数实现不返回，用 fixed 文案）。
func (c *Client) Ping(ctx context.Context) (string, error) {
	resp, err := c.http.Get(ctx, "/v2/")
	if err != nil {
		return "", err
	}
	switch resp.Status {
	case http.StatusOK:
		return "Docker Registry V2", nil
	case http.StatusUnauthorized:
		// 401 只说明「仓库可达、但需要认证」：没配凭据时 Harbor 不会为匿名请求签发 token，
		// 可公共项目照样能匿名拉取，所以不该把这种仓库显示成连接失败。
		// 配了凭据就必须真的换到 token，否则等于掩盖了错账号/错口令。
		if c.user == "" && c.pass == "" {
			return "Docker Registry V2（匿名）", nil
		}
		if _, err := c.authHeaders(ctx, ""); err != nil {
			return "", err
		}
		return "Docker Registry V2", nil
	default:
		return "", fmt.Errorf("探测 /v2/ 失败（HTTP %d）：%s", resp.Status, resp.Snippet())
	}
}

// Images 列出仓库里的镜像。Harbor 优先用项目 API 拿到项目与制品数，
// 接口不可用时回落到标准 V2 的 /_catalog，保证自建 Harbor 与纯 Registry 都能用。
func (c *Client) Images(ctx context.Context) ([]ImageItem, error) {
	if c.row.Kind == KindHarbor {
		items, err := c.harborImages(ctx)
		if err == nil {
			return items, nil
		}
		// 记录回落而不静默吞掉：日志由服务层统一输出，这里把原因拼进错误只在两条路都失败时抛出。
		v2items, v2err := c.v2Images(ctx)
		if v2err == nil {
			return v2items, nil
		}
		return nil, fmt.Errorf("读取 Harbor 项目 API 失败（%v）；Registry V2 回落也失败（%v）", err, v2err)
	}
	return c.v2Images(ctx)
}

func (c *Client) v2Images(ctx context.Context) ([]ImageItem, error) {
	var body struct {
		Repositories []string `json:"repositories"`
	}
	if err := c.do(ctx, "/v2/_catalog?n=500", "registry:catalog:*", &body); err != nil {
		return nil, err
	}
	out := make([]ImageItem, 0, len(body.Repositories))
	for _, name := range body.Repositories {
		out = append(out, ImageItem{Name: name, Project: projectOf(name)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (c *Client) harborImages(ctx context.Context) ([]ImageItem, error) {
	projects := []string{}
	if configured := c.row.Projects(); len(configured) > 0 {
		projects = append(projects, configured...)
	} else {
		var list []struct {
			Name string `json:"name"`
		}
		if err := c.doHarbor(ctx, "/api/v2.0/projects?page=1&page_size=100", &list); err != nil {
			return nil, err
		}
		for _, p := range list {
			if p.Name != "" {
				projects = append(projects, p.Name)
			}
		}
	}
	// 防止项目特别多时把一次列表变成上百个串行请求。
	if len(projects) > 20 {
		projects = projects[:20]
	}

	out := []ImageItem{}
	for _, project := range projects {
		var repos []struct {
			Name          string `json:"name"`
			ArtifactCount int    `json:"artifact_count"`
			UpdatedAt     string `json:"update_time"`
		}
		path := fmt.Sprintf("/api/v2.0/projects/%s/repositories?page=1&page_size=100", url.PathEscape(project))
		if err := c.doHarbor(ctx, path, &repos); err != nil {
			return nil, err
		}
		for _, repo := range repos {
			if repo.Name == "" {
				continue
			}
			out = append(out, ImageItem{
				Name: repo.Name, Project: project,
				ArtifactCount: repo.ArtifactCount, UpdatedAt: repo.UpdatedAt,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Tags 列出某个镜像的 tag，新版本排在前面（对 v1.9.0 / v1.10.0 做数字感知比较）。
func (c *Client) Tags(ctx context.Context, repo string) ([]TagItem, error) {
	if err := validateRepo(repo); err != nil {
		return nil, err
	}
	var body struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}
	path := fmt.Sprintf("/v2/%s/tags/list?n=500", repo)
	if err := c.do(ctx, path, "repository:"+repo+":pull", &body); err != nil {
		return nil, err
	}
	out := make([]TagItem, 0, len(body.Tags))
	for _, tag := range body.Tags {
		if tag != "" {
			out = append(out, TagItem{Name: tag})
		}
	}
	sort.Slice(out, func(i, j int) bool { return compareVersion(out[i].Name, out[j].Name) > 0 })
	return out, nil
}

// HasTag 判断镜像 tag 是否真实存在，供「跳过构建」的发布流水线使用。
var manifestDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func (c *Client) HasTag(ctx context.Context, repo, tag string) (bool, error) {
	if manifestDigest.MatchString(tag) {
		if err := validateRepo(repo); err != nil {
			return false, err
		}
		scope := "repository:" + repo + ":pull"
		for attempt := 0; attempt < 2; attempt++ {
			headers, err := c.authHeaders(ctx, scope)
			if err != nil {
				return false, err
			}
			if headers == nil {
				headers = map[string]string{}
			}
			headers["Accept"] = "application/vnd.oci.image.manifest.v1+json, application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json"
			resp, err := c.http.DoWithHeaders(ctx, http.MethodHead, "/v2/"+repo+"/manifests/"+tag, nil, "", headers)
			if err != nil {
				return false, err
			}
			if resp.Status == 401 && attempt == 0 {
				c.invalidate(scope)
				continue
			}
			if resp.Status == 404 {
				return false, nil
			}
			return resp.Status == 200, resp.EnsureOK("核对镜像摘要")
		}
	}
	tags, err := c.Tags(ctx, repo)
	if err != nil {
		return false, err
	}
	for _, item := range tags {
		if item.Name == tag {
			return true, nil
		}
	}
	return false, nil
}

func validateRepo(repo string) error {
	if strings.TrimSpace(repo) == "" {
		return fmt.Errorf("镜像名不能为空")
	}
	// 镜像名只允许小写字母、数字与 . _ - /，挡掉路径穿越与 query 注入。
	for _, r := range repo {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || strings.ContainsRune("._-/", r) {
			continue
		}
		return fmt.Errorf("镜像名 %q 含非法字符", repo)
	}
	if strings.Contains(repo, "..") || strings.HasPrefix(repo, "/") {
		return fmt.Errorf("镜像名 %q 不合法", repo)
	}
	return nil
}

func projectOf(name string) string {
	if i := strings.Index(name, "/"); i > 0 {
		return name[:i]
	}
	return ""
}

// compareVersion 是够用的自然序比较：把字符串按数字段拆开，数字段按数值比。
func compareVersion(a, b string) int {
	split := func(s string) []string {
		if s == "" {
			return []string{""}
		}
		fields := []string{}
		start := 0
		digit := isDigit(rune(s[0]))
		for i := 1; i < len(s); i++ {
			d := isDigit(rune(s[i]))
			if d != digit {
				fields = append(fields, s[start:i])
				start, digit = i, d
			}
		}
		return append(fields, s[start:])
	}
	as, bs := split(a), split(b)
	for i := 0; i < len(as) && i < len(bs); i++ {
		if as[i] == bs[i] {
			continue
		}
		if isDigit(rune(as[i][0])) && isDigit(rune(bs[i][0])) {
			var an, bn int
			_, _ = fmt.Sscanf(as[i], "%d", &an)
			_, _ = fmt.Sscanf(bs[i], "%d", &bn)
			if an < bn {
				return -1
			}
			return 1
		}
		if as[i] < bs[i] {
			return -1
		}
		return 1
	}
	if len(as) < len(bs) {
		return -1
	}
	if len(as) > len(bs) {
		return 1
	}
	return 0
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

// Host 从地址里取出 host[:port]，也是镜像地址的第一段。
func (r Row) Host() string {
	host := strings.TrimSpace(r.URL)
	if parsed, err := url.Parse(host); err == nil && parsed.Host != "" {
		return parsed.Host
	}
	if idx := strings.Index(host, "://"); idx >= 0 {
		host = host[idx+3:]
	}
	return strings.TrimRight(strings.SplitN(host, "/", 2)[0], "/")
}

// PullHost 返回生成镜像地址时用的域名。
// 平台连仓库走 url（可能是内网地址），而集群拉取、CI 推送可能要走另一个可达地址，
// 比如本机 Docker 只信任 127.0.0.1:80 —— 这种情况下两者的镜像引用不能混用。
func (r Row) PullHost() string {
	host := strings.TrimSpace(r.ImageHost)
	host = strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://")
	if host = strings.Trim(host, "/"); host != "" {
		return host
	}
	return r.Host()
}

// Projects 把「默认项目」拆成列表：允许 demo,test 这种写法，
// 一台 Harbor 上的多个项目共用一条仓库配置。第一个仍然作为默认前缀。
func (r Row) Projects() []string {
	out := []string{}
	for _, part := range strings.FieldsFunc(r.Project, func(r rune) bool {
		return r == ',' || r == ';' || r == '，' || r == '；' || r == ' ' || r == '\t' || r == '\n'
	}) {
		if name := strings.Trim(strings.TrimSpace(part), "/"); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// ImageRepo 拼出「仓库域名/项目/服务名」，发布表单用它生成完整镜像地址。
func (r Row) ImageRepo(serviceKey string) string {
	parts := []string{r.PullHost()}
	if projects := r.Projects(); len(projects) > 0 {
		parts = append(parts, projects[0])
	}
	parts = append(parts, strings.TrimSpace(serviceKey))
	return strings.Join(parts, "/")
}

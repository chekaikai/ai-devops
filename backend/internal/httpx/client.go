// Package httpx 是一个极小的 JSON HTTP 客户端，供各外部系统适配器共用。
//
// 为什么不用现成 SDK：
//   - Jenkins / GitLab / Prometheus / K8s 都是「HTTP + JSON」，差异只在鉴权与路径；
//   - 引入四个 SDK 会把依赖体积翻好几倍，且各自对 TLS、超时、错误处理有一套主张，
//     结果就是同一个平台里四种错误格式，前端只能逐个特判。
//
// 这里统一三件事：鉴权方式、超时、错误信息（永远带上游路径与状态码）。
package httpx

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// sensitiveQuery 匹配会出现在 URL 查询串里的凭据参数。
//
// Gitee 的 access_token 就是查询参数，而 http.Client 在请求失败时返回的
// *url.Error 会把完整 URL（含令牌）拼进错误文本，一路传到界面提示与访问日志。
// 出错恰恰是最常见的对外可见时刻，所以这里统一做脱敏。
var sensitiveQuery = regexp.MustCompile(`(?i)\b(access_token|private_token|token|api_key|apikey|secret|password|pwd)=([^&\s"'#]+)`)

// redactURL 把 URL 里的凭据参数值替换成 ***。
func redactURL(raw string) string {
	return sensitiveQuery.ReplaceAllString(raw, "${1}=***")
}

// redactedError 保留原始错误链（errors.Is / net.Error / 超时判定都还能用），
// 只改 Error() 文本，把凭据遮掉。
type redactedError struct{ err error }

func (e redactedError) Error() string { return redactURL(e.err.Error()) }
func (e redactedError) Unwrap() error { return e.err }

// proxyForExternal 只让「带点的域名」走环境变量里的出网代理。
//
// 部署在无外网网段时，HTTPS_PROXY 会指向一台可出网的跳板机。但内网短名
// （tims-iotstage-node-04、ctmc-nexus-01 这类）只在内网 DNS 里存在，交给
// 代理只会被拒：CONNECT 目标端口通常不在代理白名单里，直接回 403。
// 所以短名一律直连；带点的域名与 IP 仍交给 ProxyFromEnvironment，
// 由 NO_PROXY（支持 CIDR）决定哪些内网网段也要直连。
func proxyForExternal(req *http.Request) (*url.URL, error) {
	if host := req.URL.Hostname(); host != "" && !strings.Contains(host, ".") {
		return nil, nil
	}
	return http.ProxyFromEnvironment(req)
}

// Options 描述一次连接所需的静态配置。Secret 类字段只在内存中使用，绝不写日志。
type Options struct {
	Timeout     time.Duration
	InsecureTLS bool
	BasicUser   string
	BasicPass   string
	Bearer      string
	CACertPEM   string
	// ClientCertPEM / ClientKeyPEM 是 mTLS 客户端证书。用于 K8s 用
	// client-certificate-data / client-key-data 认证的内网集群。
	ClientCertPEM string
	ClientKeyPEM  string
	Headers       map[string]string
	// MaxBodyBytes 限制响应体大小，避免一个几 GB 的日志把内存打爆。
	MaxBodyBytes int64
	// DisableProxy 强制直连，忽略 HTTP_PROXY / HTTPS_PROXY。
	//
	// 被管理的 K8s 集群 API、内网 Prometheus 这类「本身就在内网」的目标
	// 必须直连：内网地址绝大多数只在内网 DNS 里能解析，交给出网代理
	// 只会得到 403（CONNECT 端口不在白名单）或解析失败。
	DisableProxy bool
}

// Client 绑定一个 baseURL 与一套鉴权配置，可并发使用。
type Client struct {
	base  string
	http  *http.Client
	auth  Options
	limit int64
}

// Response 是原始响应。保留 Bytes 而不是直接解析，是因为
// Jenkins 的 consoleText 是纯文本，K8s 的 PATCH 返回又是 JSON，必须分开处理。
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// New 规范化 baseURL 并构造客户端。
//
// 允许用户只填 10.20.1.9:9090（不带协议）：内网系统里这是最常见的手误，
// 直接报「URL 不合法」体验很差，补 http:// 更合理。
func New(rawBase string, opts Options) (*Client, error) {
	base := strings.TrimSpace(rawBase)
	if base == "" {
		return nil, fmt.Errorf("地址不能为空")
	}
	if !strings.Contains(base, "://") {
		base = "http://" + base
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("地址格式不合法: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("只支持 http / https，当前为 %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("地址缺少主机名")
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}

	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if opts.InsecureTLS {
		// 显式允许：内网自签证书很常见，但必须由用户勾选，不能默认放开。
		tlsConfig.InsecureSkipVerify = true
	}
	if strings.TrimSpace(opts.CACertPEM) != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(opts.CACertPEM)) {
			return nil, fmt.Errorf("CA 证书不是合法的 PEM")
		}
		tlsConfig.RootCAs = pool
	}
	if strings.TrimSpace(opts.ClientCertPEM) != "" || strings.TrimSpace(opts.ClientKeyPEM) != "" {
		if strings.TrimSpace(opts.ClientCertPEM) == "" || strings.TrimSpace(opts.ClientKeyPEM) == "" {
			return nil, fmt.Errorf("客户端证书与私钥必须同时提供")
		}
		cert, err := tls.X509KeyPair([]byte(opts.ClientCertPEM), []byte(opts.ClientKeyPEM))
		if err != nil {
			return nil, fmt.Errorf("客户端证书或私钥不是合法的 PEM: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}

	var proxyFn func(*http.Request) (*url.URL, error)
	if opts.DisableProxy {
		proxyFn = nil // 显式直连：托管的内网集群 API 不能绕出网代理
	} else {
		proxyFn = proxyForExternal
	}

	transport := &http.Transport{
		// 内网部署常见场景：集群节点无外网，只有一台构建机可出网，
		// 通过 HTTP_PROXY / HTTPS_PROXY 指向该机的正向代理。
		// 自定义 Transport 不会自动读环境变量，必须显式挂上。
		// 内网地址（IP 网段走 NO_PROXY、短名走 proxyForExternal）一律直连。
		Proxy:               proxyFn,
		TLSClientConfig:     tlsConfig,
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     60 * time.Second,
		DialContext: (&net.Dialer{
			Timeout:   8 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
	}

	limit := opts.MaxBodyBytes
	if limit <= 0 {
		limit = 8 << 20 // 8MB：足够装下 Jenkins 控制台日志，又不至于失控
	}

	return &Client{
		base:  strings.TrimRight(base, "/"),
		http:  &http.Client{Timeout: timeout, Transport: transport},
		auth:  opts,
		limit: limit,
	}, nil
}

// Base 返回规范化后的 base URL（已去掉结尾斜杠）。
func (c *Client) Base() string { return c.base }

// Get 是 Do 的语法糖。
func (c *Client) Get(ctx context.Context, path string) (*Response, error) {
	return c.Do(ctx, http.MethodGet, path, nil)
}

// PostJSON 发送 JSON 请求。
func (c *Client) PostJSON(ctx context.Context, path string, payload any) (*Response, error) {
	return c.Do(ctx, http.MethodPost, path, payload)
}

// Do 执行一次请求。path 可以带 query string。
func (c *Client) Do(ctx context.Context, method, path string, payload any) (*Response, error) {
	return c.DoWithContentType(ctx, method, path, payload, "application/json")
}

// DoWithContentType 允许指定请求体类型。
// K8s 的 PATCH 必须用 application/strategic-merge-patch+json，
// 用 application/json 会被引擎当成普通 JSON PUT 语义处理，扩缩容直接失败。
func (c *Client) DoWithContentType(ctx context.Context, method, path string, payload any, contentType string) (*Response, error) {
	return c.DoWithHeaders(ctx, method, path, payload, contentType, nil)
}

// DoWithHeaders 在静态鉴权之外追加单次请求的头部。
//
// Docker Registry V2 的 token 是「按 scope 动态换取」的，一次连接里每个仓库
// 都可能拿到不同的 Bearer；把它写进 Options.Headers 会有并发写 map 的竞态。
// 单次头部走参数而不是共享状态，客户端因此可以安全地被多个请求并发复用。
// headers 中的 Authorization 会覆盖 Options 里的静态 Bearer / Basic。
func (c *Client) DoWithHeaders(ctx context.Context, method, path string, payload any, contentType string, headers map[string]string) (*Response, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("序列化请求体失败: %w", err)
		}
		body = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		if contentType == "" {
			contentType = "application/json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range c.auth.Headers {
		req.Header.Set(k, v)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if _, overridden := headers["Authorization"]; !overridden {
		if c.auth.Bearer != "" {
			req.Header.Set("Authorization", "Bearer "+c.auth.Bearer)
		} else if c.auth.BasicUser != "" || c.auth.BasicPass != "" {
			req.SetBasicAuth(c.auth.BasicUser, c.auth.BasicPass)
		}
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 %s 失败: %w", redactURL(c.base+path), redactedError{err})
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, c.limit))
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %w", err)
	}
	if int64(len(data)) >= c.limit {
		return nil, fmt.Errorf("响应超过 %d 字节上限，已中止读取", c.limit)
	}

	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: data}, nil
}

// OK 判断状态码是否 2xx。
func (r *Response) OK() bool { return r.Status >= 200 && r.Status < 300 }

// JSON 把响应体解析到 out。
func (r *Response) JSON(out any) error {
	if err := json.Unmarshal(r.Body, out); err != nil {
		return fmt.Errorf("解析 JSON 失败: %w（响应片段：%s）", err, r.Snippet())
	}
	return nil
}

// Snippet 返回用于错误提示的响应片段。
// 只截前 240 字符：上游返回一整页 HTML 登录页时，把它塞进错误信息毫无用处。
func (r *Response) Snippet() string {
	text := strings.TrimSpace(string(r.Body))
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 240 {
		return text[:240] + "…"
	}
	return text
}

// EnsureOK 在非 2xx 时返回带状态码与响应片段的错误。
//
// 不把 body 全量塞进错误：Jenkins 401 会返回整页 HTML，
// 原样抛给前端会让界面出现一大段乱码。
func (r *Response) EnsureOK(action string) error {
	if r.OK() {
		return nil
	}
	msg := r.Snippet()
	if msg == "" {
		msg = http.StatusText(r.Status)
	}
	return fmt.Errorf("%s 失败（HTTP %d）：%s", action, r.Status, msg)
}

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
	"strings"
	"time"
)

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

	transport := &http.Transport{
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
		return nil, fmt.Errorf("请求 %s 失败: %w", c.base+path, err)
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

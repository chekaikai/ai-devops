package jenkins

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/config"
	"github.com/pcxx/ops-platform/internal/ports"
)

// Real 是真实 Jenkins 客户端。
//
// 只依赖 Jenkins 的 REST API，不引入第三方 SDK：
// 需要的四个接口都很稳定，自己写反而更清楚每一步在等什么。
type Real struct {
	baseURL string
	user    string
	token   string
	client  *http.Client
}

func NewReal(cfg config.JenkinsConfig) (*Real, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		return nil, fmt.Errorf("未配置 JENKINS_URL")
	}
	if strings.TrimSpace(cfg.User) == "" || strings.TrimSpace(cfg.APIToken) == "" {
		return nil, fmt.Errorf("未配置 JENKINS_USER / JENKINS_API_TOKEN")
	}
	return &Real{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		user:    cfg.User,
		token:   cfg.APIToken,
		client:  &http.Client{Timeout: 30 * time.Second},
	}, nil
}

// TriggerBuild 触发构建，并等待 Jenkins 分配构建号。
//
// 为什么在触发阶段就等构建号：Jenkins 的 buildWithParameters 只返回队列项，
// 队列项里没有构建号。后续所有查询都以构建号为键，提前解析出来能让调用方简单很多。
func (j *Real) TriggerBuild(ctx context.Context, job string, params map[string]string) (ports.BuildRef, error) {
	query := url.Values{}
	for k, v := range params {
		query.Set(k, v)
	}
	endpoint := fmt.Sprintf("%s/job/%s/buildWithParameters?%s", j.baseURL, url.PathEscape(job), query.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return ports.BuildRef{}, err
	}
	req.SetBasicAuth(j.user, j.token)

	// Jenkins 开启 CSRF 保护时，仅凭 Basic Auth 触发构建会被 400 拒绝，
	// 需要带上 /crumbIssuer/api/json 返回的 crumb。Jenkins 未启用时该接口
	// 返回 404，此时无需 crumb，直接触发即可。
	crumbField, crumbValue, err := j.crumb(ctx)
	if err != nil {
		return ports.BuildRef{}, err
	}
	if crumbField != "" {
		req.Header.Set(crumbField, crumbValue)
	}

	resp, err := j.client.Do(req)
	if err != nil {
		return ports.BuildRef{}, fmt.Errorf("触发构建失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)

	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return ports.BuildRef{}, fmt.Errorf("触发构建失败: HTTP %d", resp.StatusCode)
	}

	queueURL := resp.Header.Get("Location")
	if queueURL == "" {
		return ports.BuildRef{}, fmt.Errorf("构建服务未返回队列地址，无法跟踪构建状态")
	}
	if !strings.HasPrefix(queueURL, "http") {
		queueURL = j.baseURL + queueURL
	}

	buildNo, err := j.waitForBuildNo(ctx, queueURL)
	if err != nil {
		return ports.BuildRef{}, err
	}
	return ports.BuildRef{QueueID: queueURL, BuildNo: buildNo}, nil
}

// crumb 读取 Jenkins 的 CSRF crumb。返回 (header 名, header 值)；
// Jenkins 未启用 CSRF 保护时该接口返回 404，返回空串表示调用方无需带 crumb。
func (j *Real) crumb(ctx context.Context) (string, string, error) {
	endpoint := j.baseURL + "/crumbIssuer/api/json"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", "", err
	}
	req.SetBasicAuth(j.user, j.token)

	resp, err := j.client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("读取 CSRF crumb 失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return "", "", nil // 未启用 CSRF 保护
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("读取 CSRF crumb 失败: HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Crumb             string `json:"crumb"`
		CrumbRequestField string `json:"crumbRequestField"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", "", fmt.Errorf("解析 CSRF crumb 失败: %w", err)
	}
	return payload.CrumbRequestField, payload.Crumb, nil
}

// waitForBuildNo 轮询队列项，直到 executable.number 出现（默认最多等 60 秒）。
func (j *Real) waitForBuildNo(ctx context.Context, queueURL string) (int, error) {
	deadline := time.Now().Add(60 * time.Second)
	for {
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("等待构建号超时（60s）")
		}

		var payload struct {
			Executable *struct {
				Number int `json:"number"`
			} `json:"executable"`
			Cancelled bool `json:"cancelled"`
		}
		if err := j.getJSON(ctx, queueURL+"/api/json", &payload); err != nil {
			return 0, err
		}
		if payload.Cancelled {
			return 0, fmt.Errorf("构建在队列中被取消")
		}
		if payload.Executable != nil && payload.Executable.Number > 0 {
			return payload.Executable.Number, nil
		}

		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// GetBuildStatus 返回构建状态与控制台输出。
func (j *Real) GetBuildStatus(ctx context.Context, job string, buildNo int) (ports.BuildStatus, error) {
	var meta struct {
		Building bool   `json:"building"`
		Result   string `json:"result"`
	}
	endpoint := fmt.Sprintf("%s/job/%s/%s/api/json", j.baseURL, url.PathEscape(job), strconv.Itoa(buildNo))
	if err := j.getJSON(ctx, endpoint, &meta); err != nil {
		return ports.BuildStatus{}, err
	}

	log, err := j.consoleText(ctx, job, buildNo)
	if err != nil {
		return ports.BuildStatus{}, err
	}
	return ports.BuildStatus{Building: meta.Building, Result: meta.Result, Log: log}, nil
}

func (j *Real) consoleText(ctx context.Context, job string, buildNo int) (string, error) {
	endpoint := fmt.Sprintf("%s/job/%s/%s/consoleText", j.baseURL, url.PathEscape(job), strconv.Itoa(buildNo))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(j.user, j.token)

	resp, err := j.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("读取构建日志失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("读取构建日志失败: HTTP %d", resp.StatusCode)
	}
	// 只保留末尾 64KB：完整日志可能几十 MB，塞进数据库和 SSE 都会拖垮前端。
	const keep = 64 * 1024
	body, err := io.ReadAll(io.LimitReader(resp.Body, keep))
	if err != nil {
		return "", fmt.Errorf("读取构建日志失败: %w", err)
	}
	return string(body), nil
}

func (j *Real) getJSON(ctx context.Context, endpoint string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(j.user, j.token)

	resp, err := j.client.Do(req)
	if err != nil {
		return fmt.Errorf("请求构建服务失败: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("请求构建服务失败: HTTP %d (%s)", resp.StatusCode, endpoint)
	}
	if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
		return fmt.Errorf("解析构建服务响应失败: %w", err)
	}
	return nil
}

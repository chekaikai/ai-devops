package monitoring

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/httpx"
)

// Series 是一条时间序列。Labels 保留原始标签，前端可用它区分实例。
type Series struct {
	Labels map[string]string `json:"labels"`
	Value  float64           `json:"value"`
	Points []Point           `json:"points"`
}

type Point struct {
	TS    string  `json:"ts"`
	Value float64 `json:"value"`
}

// PromClient 只包装 Prometheus HTTP API 的两个查询端点与一个探活端点。
// 不引入官方 SDK：查询是只读 GET，几十行就够，SDK 反而带来一堆用不上的类型。
type PromClient struct {
	http *httpx.Client
}

func NewPromClient(baseURL, authType, user, secret string) (*PromClient, error) {
	opts := httpx.Options{Timeout: 15 * time.Second}
	switch authType {
	case "basic":
		opts.BasicUser, opts.BasicPass = user, secret
	case "bearer":
		opts.Bearer = secret
	case "none", "":
	default:
		return nil, fmt.Errorf("不支持的认证方式 %q", authType)
	}
	client, err := httpx.New(baseURL, opts)
	if err != nil {
		return nil, err
	}
	return &PromClient{http: client}, nil
}

// Ping 用 /-/healthy 判定存活。注意这个端点不校验鉴权，
// 所以紧接着再打一次 /api/v1/query?query=up 才算「凭据也能用」。
func (p *PromClient) Ping(ctx context.Context) (string, error) {
	resp, err := p.http.Get(ctx, "/-/healthy")
	if err != nil {
		return "", err
	}
	if err := resp.EnsureOK("连接 Prometheus"); err != nil {
		return "", err
	}
	probe, err := p.http.Get(ctx, "/api/v1/query?query="+url.QueryEscape("vector(1)"))
	if err != nil {
		return "", err
	}
	if probe.Status == 401 || probe.Status == 403 {
		return "", fmt.Errorf("认证失败（HTTP %d）：用户名或 Token 不正确", probe.Status)
	}
	if err := probe.EnsureOK("验证查询权限"); err != nil {
		return "", err
	}
	return "Prometheus 连接正常，查询权限验证通过", nil
}

// Query 执行 instant query，返回 vector / scalar / matrix 的首值。
func (p *PromClient) Query(ctx context.Context, expr string) ([]Series, error) {
	resp, err := p.http.Get(ctx, "/api/v1/query?query="+url.QueryEscape(strings.TrimSpace(expr)))
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("执行 PromQL 查询"); err != nil {
		return nil, err
	}
	var payload struct {
		Status    string `json:"status"`
		Error     string `json:"error"`
		ErrorType string `json:"errorType"`
		Data      struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	if payload.Status != "success" {
		return nil, fmt.Errorf("PromQL 查询失败（%s）：%s", payload.ErrorType, payload.Error)
	}

	out := make([]Series, 0, len(payload.Data.Result))
	for _, item := range payload.Data.Result {
		s := Series{Labels: item.Metric, Points: []Point{}}
		if s.Labels == nil {
			s.Labels = map[string]string{}
		}
		if len(item.Value) == 2 {
			s.Value = parsePromValue(item.Value[1])
			s.Points = append(s.Points, Point{TS: fmt.Sprint(item.Value[0]), Value: s.Value})
		}
		for _, v := range item.Values {
			if len(v) == 2 {
				s.Points = append(s.Points, Point{TS: fmt.Sprint(v[0]), Value: parsePromValue(v[1])})
			}
		}
		if len(s.Points) > 0 {
			s.Value = s.Points[len(s.Points)-1].Value
		}
		out = append(out, s)
	}
	return out, nil
}

// LabelValues 读取某个标签的全部取值，例如 host=mac-1/mac-2，
// 供自定义监控的主机下拉框使用。
func (p *PromClient) LabelValues(ctx context.Context, label string) ([]string, error) {
	resp, err := p.http.Get(ctx, "/api/v1/label/"+url.PathEscape(label)+"/values")
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("查询标签值"); err != nil {
		return nil, err
	}
	var payload struct {
		Status string   `json:"status"`
		Data   []string `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		return nil, fmt.Errorf("解析标签值失败: %w", err)
	}
	if payload.Data == nil {
		payload.Data = []string{}
	}
	return payload.Data, nil
}

// QueryRange 拉取一段时间窗口，step 默认 60s，最多 240 个点防止前端画图卡死。
func (p *PromClient) QueryRange(ctx context.Context, expr string, from, to time.Time, step time.Duration) ([]Series, error) {
	if step <= 0 {
		step = 60 * time.Second
	}
	if to.IsZero() {
		to = time.Now()
	}
	if from.IsZero() {
		from = to.Add(-time.Hour)
	}
	query := url.Values{}
	query.Set("query", strings.TrimSpace(expr))
	query.Set("start", strconv.FormatInt(from.Unix(), 10))
	query.Set("end", strconv.FormatInt(to.Unix(), 10))
	query.Set("step", strconv.FormatInt(int64(step.Seconds()), 10))

	resp, err := p.http.Get(ctx, "/api/v1/query_range?"+query.Encode())
	if err != nil {
		return nil, err
	}
	if err := resp.EnsureOK("执行区间查询"); err != nil {
		return nil, err
	}
	var payload struct {
		Status    string `json:"status"`
		Error     string `json:"error"`
		ErrorType string `json:"errorType"`
		Data      struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Values [][2]any          `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := resp.JSON(&payload); err != nil {
		return nil, err
	}
	if payload.Status != "success" {
		return nil, fmt.Errorf("PromQL 区间查询失败（%s）：%s", payload.ErrorType, payload.Error)
	}

	out := make([]Series, 0, len(payload.Data.Result))
	for _, item := range payload.Data.Result {
		s := Series{Labels: item.Metric, Points: []Point{}}
		if s.Labels == nil {
			s.Labels = map[string]string{}
		}
		for _, v := range item.Values {
			if len(v) != 2 {
				continue
			}
			ts, _ := strconv.ParseFloat(fmt.Sprint(v[0]), 64)
			s.Points = append(s.Points, Point{
				TS:    time.Unix(int64(ts), 0).UTC().Format("15:04"),
				Value: parsePromValue(v[1]),
			})
		}
		if len(s.Points) > 240 {
			s.Points = s.Points[len(s.Points)-240:]
		}
		if len(s.Points) > 0 {
			s.Value = s.Points[len(s.Points)-1].Value
		}
		out = append(out, s)
	}
	return out, nil
}

// parsePromValue 兼容 JSON 字符串数值与 NaN/Inf 文本。
func parsePromValue(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		f, err := strconv.ParseFloat(x, 64)
		if err == nil {
			return f
		}
	}
	return 0
}

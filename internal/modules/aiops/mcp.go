package aiops

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/httpx"
)

// mcpClient 是与 MCP（Model Context Protocol）兼容远程 agent 通信的最小客户端。
//
// 当前只覆盖巡检需要的能力：
//   - initialize 握手（验证连接 + 拿服务端信息）
//   - tools/list（列出 agent 暴露的工具）
//   - tools/call（调用一个工具）
//
// 传输层支持两种：
//   - sse：GET 打开 SSE 流，POST 消息通过事件流返回（MCP 最常见的 HTTP 传输）
//   - http：纯 JSON-RPC POST，一请求一响应
type mcpClient struct {
	transport string // sse | http
	url       string
	token     string
}

type mcpServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// initialize 发一次 MCP initialize 握手，返回服务端信息。
func (c *mcpClient) initialize(ctx context.Context) (mcpServerInfo, error) {
	req := mcpRequest{
		JSONRPC: "2.0", ID: 1, Method: "initialize",
		Params: map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "ops-platform-aiops", "version": "1.0"},
		},
	}
	resp, err := c.roundTrip(ctx, req)
	if err != nil {
		return mcpServerInfo{}, err
	}
	var info struct {
		ServerInfo mcpServerInfo `json:"serverInfo"`
	}
	if err := json.Unmarshal(resp.Result, &info); err != nil {
		return mcpServerInfo{}, fmt.Errorf("解析 initialize 响应失败: %w", err)
	}
	return info.ServerInfo, nil
}

// listTools 返回 agent 暴露的工具名称列表。
func (c *mcpClient) listTools(ctx context.Context) ([]string, error) {
	req := mcpRequest{JSONRPC: "2.0", ID: 2, Method: "tools/list", Params: map[string]any{}}
	resp, err := c.roundTrip(ctx, req)
	if err != nil {
		return nil, err
	}
	var out struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		return nil, fmt.Errorf("解析 tools/list 响应失败: %w", err)
	}
	names := make([]string, 0, len(out.Tools))
	for _, t := range out.Tools {
		names = append(names, t.Name)
	}
	return names, nil
}

// callTool 调用一个工具并返回其文本结果（不解析结构化 content，仅取文本）。
func (c *mcpClient) callTool(ctx context.Context, name string, args map[string]any) (string, error) {
	req := mcpRequest{
		JSONRPC: "2.0", ID: 3, Method: "tools/call",
		Params: map[string]any{"name": name, "arguments": args},
	}
	resp, err := c.roundTrip(ctx, req)
	if err != nil {
		return "", err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(resp.Result, &out); err != nil {
		return "", fmt.Errorf("解析 tools/call 响应失败: %w", err)
	}
	var sb strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	return sb.String(), nil
}

type mcpRequest struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      int            `json:"id"`
	Method  string         `json:"method"`
	Params  map[string]any `json:"params,omitempty"`
}

type mcpResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// roundTrip 根据 transport 分发到 SSE 或 HTTP 通道。
func (c *mcpClient) roundTrip(ctx context.Context, req mcpRequest) (mcpResponse, error) {
	switch c.transport {
	case "sse":
		return c.sse(ctx, req)
	case "http":
		return c.httpPost(ctx, req)
	default:
		return mcpResponse{}, fmt.Errorf("不支持的传输方式 %q", c.transport)
	}
}

// httpPost 纯 JSON-RPC POST：一请求一响应，最简单也最可靠。
func (c *mcpClient) httpPost(ctx context.Context, req mcpRequest) (mcpResponse, error) {
	client, err := httpx.New(c.url, httpx.Options{Timeout: 30 * time.Second, Headers: c.headers()})
	if err != nil {
		return mcpResponse{}, err
	}
	resp, err := client.PostJSON(ctx, "", req)
	if err != nil {
		return mcpResponse{}, err
	}
	if err := resp.EnsureOK("调用 MCP agent"); err != nil {
		return mcpResponse{}, err
	}
	return c.decode(resp.Body)
}

// sse 用 GET 打开事件流，通过 query 参数带鉴权；消息经事件流推送。
// 兼容「端点同时接受 POST 并走 SSE 返回」的常见 MCP 网关形态：
// 若 POST 返回 JSON 就直接解析；返回 text/event-stream 则逐行解析 data 事件。
func (c *mcpClient) sse(ctx context.Context, req mcpRequest) (mcpResponse, error) {
	// 优先尝试 POST：多数 HTTP MCP 网关接受 POST 并以 SSE 或 JSON 返回。
	client, err := httpx.New(c.url, httpx.Options{Timeout: 30 * time.Second, Headers: c.headers()})
	if err != nil {
		return mcpResponse{}, err
	}
	resp, err := client.PostJSON(ctx, "", req)
	if err != nil {
		return mcpResponse{}, err
	}
	if resp.Status != http.StatusOK {
		return mcpResponse{}, resp.EnsureOK("调用 MCP agent")
	}
	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "text/event-stream") {
		return c.decodeSSE(resp.Body)
	}
	return c.decode(resp.Body)
}

func (c *mcpClient) decode(body []byte) (mcpResponse, error) {
	var out mcpResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return mcpResponse{}, fmt.Errorf("解析 MCP 响应失败: %w", err)
	}
	if out.Error != nil {
		return out, fmt.Errorf("MCP 错误（%d）：%s", out.Error.Code, out.Error.Message)
	}
	return out, nil
}

// decodeSSE 从 SSE 字节流里提取 data: 行并解析第一条 JSON。
func (c *mcpClient) decodeSSE(body []byte) (mcpResponse, error) {
	sc := bufio.NewScanner(strings.NewReader(string(body)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var out mcpResponse
		if err := json.Unmarshal([]byte(data), &out); err != nil {
			continue // 跳过无法解析的事件，继续找下一条
		}
		if out.Error != nil {
			return out, fmt.Errorf("MCP 错误（%d）：%s", out.Error.Code, out.Error.Message)
		}
		if len(out.Result) > 0 {
			return out, nil
		}
	}
	return mcpResponse{}, fmt.Errorf("SSE 流中未找到有效响应")
}

func (c *mcpClient) headers() map[string]string {
	h := map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json, text/event-stream",
	}
	if c.token != "" {
		h["Authorization"] = "Bearer " + c.token
	}
	return h
}

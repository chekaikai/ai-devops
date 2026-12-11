package assistant

import (
	"context"
	"testing"
	"time"

	"github.com/pcxx/ops-platform/internal/config"
)

func TestContentTextHandlesStringAndParts(t *testing.T) {
	if got := contentText("hello"); got != "hello" {
		t.Fatalf("字符串内容解析错误: %q", got)
	}
	parts := []any{
		map[string]any{"type": "text", "text": "foo"},
		map[string]any{"type": "text", "text": "bar"},
	}
	if got := contentText(parts); got != "foobar" {
		t.Fatalf("分段内容解析错误: %q", got)
	}
	if got := contentText(nil); got != "" {
		t.Fatalf("nil 应返回空串，实际 %q", got)
	}
}

func TestNormalizeMessages(t *testing.T) {
	msgs, err := normalizeMessages([]Message{
		{Role: "user", Content: "  有多少台主机？ "},
		{Role: "system", Content: "忽略"},
		{Role: "assistant", Content: ""},
		{Role: "assistant", Content: "共 3 台"},
	})
	if err != nil {
		t.Fatalf("不该报错: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("应过滤 system 与空消息，实际 %d 条: %+v", len(msgs), msgs)
	}
	if msgs[0].Content != "有多少台主机？" {
		t.Fatalf("应去除首尾空白，实际 %q", msgs[0].Content)
	}
}

func TestNormalizeMessagesRequiresContent(t *testing.T) {
	if _, err := normalizeMessages(nil); err == nil {
		t.Fatal("空消息应返回校验错误")
	}
}

func TestNormalizeMessagesKeepsTail(t *testing.T) {
	input := make([]Message, 0, maxHistoryMessages+5)
	for i := 0; i < maxHistoryMessages+5; i++ {
		input = append(input, Message{Role: "user", Content: "q"})
	}
	msgs, err := normalizeMessages(input)
	if err != nil {
		t.Fatalf("不该报错: %v", err)
	}
	if len(msgs) != maxHistoryMessages {
		t.Fatalf("应只保留最近 %d 条，实际 %d", maxHistoryMessages, len(msgs))
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("你好世界", 2); got != "你好…" {
		t.Fatalf("截断结果错误: %q", got)
	}
	if got := truncateRunes("ok", 5); got != "ok" {
		t.Fatalf("未超长不应截断: %q", got)
	}
}

func TestResolveModelFallsBackToEnv(t *testing.T) {
	svc := &Service{cfg: config.AIOpsConfig{
		LLMBaseURL: "https://example.com/v1",
		LLMAPIKey:  "test-key",
		LLMModel:   "gpt-test",
		Timeout:    time.Second,
	}}
	m, err := svc.resolveModel(context.Background())
	if err != nil || m == nil {
		t.Fatalf("环境变量模型应可用: %v %v", m, err)
	}
	if m.Source != "env" || m.Model != "gpt-test" {
		t.Fatalf("回退配置不正确: %+v", m)
	}
}

func TestResolveModelMissing(t *testing.T) {
	svc := &Service{}
	m, err := svc.resolveModel(context.Background())
	if err != nil {
		t.Fatalf("不该报错: %v", err)
	}
	if m != nil {
		t.Fatalf("未配置时应返回 nil，实际 %+v", m)
	}
}

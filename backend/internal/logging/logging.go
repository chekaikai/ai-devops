// Package logging 提供全局结构化日志。
//
// 用标准库 log/slog，不引第三方日志库：运维平台只需要「结构化 + 分级 + 可加字段」，
// 这些 slog 已经够了。
package logging

import (
	"log/slog"
	"os"
)

// New 按运行环境选择输出格式：生产用 JSON（便于采集），其余用可读的文本。
func New(level slog.Level, env string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level}

	var handler slog.Handler
	if env == "production" {
		handler = slog.NewJSONHandler(os.Stdout, opts)
	} else {
		handler = slog.NewTextHandler(os.Stdout, opts)
	}

	logger := slog.New(handler)
	slog.SetDefault(logger)
	return logger
}

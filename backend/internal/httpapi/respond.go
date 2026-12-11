package httpapi

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

// 响应包络保持与 Node 版一致，前端 lib/api.ts 的 parseError 无需改动。
type errorBody struct {
	Code      Code   `json:"code"`
	Message   string `json:"message"`
	Details   any    `json:"details,omitempty"`
	RequestID string `json:"requestId,omitempty"`
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

// WriteJSON 写出成功响应。
func WriteJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if payload == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		slog.Error("写出响应失败", "error", err)
	}
}

// WriteNoContent 用于删除类接口。
func WriteNoContent(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

// WriteError 把错误统一渲染成 {"error": {...}}。
// 5xx 只在服务端日志里保留底层原因，响应体一律用通用文案。
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	appErr := AsError(err)

	if appErr.Status >= 500 {
		slog.Error("请求处理失败",
			"method", r.Method,
			"path", r.URL.Path,
			"requestId", RequestIDFrom(r.Context()),
			"code", appErr.Code,
			"message", appErr.Message,
			"cause", appErr.Cause,
		)
	}

	WriteJSON(w, appErr.Status, errorEnvelope{Error: errorBody{
		Code:      appErr.Code,
		Message:   appErr.Message,
		Details:   appErr.Details,
		RequestID: RequestIDFrom(r.Context()),
	}})
}

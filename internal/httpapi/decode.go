package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// DecodeJSON 解析请求体并做基础防护：限制体积、拒绝未知字段拼写错误。
//
// DisallowUnknownFields 是有意为之：前端把 version 写成 verison 时，
// 静默忽略会变成「提交成功但字段没生效」这种最难查的 bug，直接报错更好。
func DecodeJSON(r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20) // 1MB，配置文本也够用
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return Validation("请求体不能为空", nil)
		}
		var syntaxErr *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		var maxBytesErr *http.MaxBytesError
		switch {
		case errors.As(err, &maxBytesErr):
			// 超过上限不是「参数格式不对」，返回 413 让前端/网关能区分处理。
			return PayloadTooLarge(fmt.Sprintf("请求体超过 %d 字节上限", maxBytesErr.Limit))
		case errors.As(err, &syntaxErr):
			return Validation(fmt.Sprintf("请求体不是合法 JSON（位置 %d）", syntaxErr.Offset), nil)
		case errors.As(err, &typeErr):
			return Validation(fmt.Sprintf("字段 %s 类型不正确，应为 %s", typeErr.Field, typeErr.Type), nil)
		default:
			if strings.Contains(err.Error(), "unknown field") {
				return Validation("请求体包含未知字段："+err.Error(), nil)
			}
			return Validation("请求体解析失败："+err.Error(), nil)
		}
	}

	// 只允许一个 JSON 对象，多个对象拼接视为异常请求。
	if dec.More() {
		return Validation("请求体只能包含一个 JSON 对象", nil)
	}
	return nil
}

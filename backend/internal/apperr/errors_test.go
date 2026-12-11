package apperr

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestConstructors(t *testing.T) {
	cases := []struct {
		name   string
		err    *Error
		status int
		code   Code
	}{
		{"NotFound", NotFound("主机"), http.StatusNotFound, CodeNotFound},
		{"Conflict", Conflict("冲突"), http.StatusConflict, CodeConflict},
		{"Unauthorized", Unauthorized("未登录"), http.StatusUnauthorized, CodeUnauthorized},
		{"TokenExpired", TokenExpired("过期"), http.StatusUnauthorized, CodeTokenExpired},
		{"Forbidden", Forbidden("无权"), http.StatusForbidden, CodeForbidden},
		{"StateInvalid", StateInvalid("状态非法"), http.StatusConflict, CodeStateInvalid},
		{"Validation", Validation("参数错误", nil), http.StatusUnprocessableEntity, CodeValidation},
		{"Upstream", Upstream("上游失败", errors.New("boom")), http.StatusBadGateway, CodeUpstream},
		{"RateLimited", RateLimited("过频"), http.StatusTooManyRequests, CodeRateLimited},
		{"PayloadTooLarge", PayloadTooLarge("过大"), http.StatusRequestEntityTooLarge, CodeValidation},
		{"Internal", Internal("内部错误", errors.New("boom")), http.StatusInternalServerError, CodeInternal},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.err.Status != c.status {
				t.Errorf("Status = %d, want %d", c.err.Status, c.status)
			}
			if c.err.Code != c.code {
				t.Errorf("Code = %q, want %q", c.err.Code, c.code)
			}
		})
	}
}

func TestValidationDetails(t *testing.T) {
	e := Validation("字段非法", map[string]string{"email": "格式错误"})
	if e.Details == nil {
		t.Fatalf("Validation 应携带 Details")
	}
}

func TestErrorStringAndUnwrap(t *testing.T) {
	cause := errors.New("底层原因")
	e := Internal("内部错误", cause)
	if !errors.Is(e, cause) {
		t.Fatalf("Unwrap 后应能被 errors.Is 匹配到底层原因")
	}
	if got := e.Error(); got == "" {
		t.Fatalf("Error() 不应为空")
	}

	plain := NotFound("主机")
	if plain.Error() == "" {
		t.Fatalf("无 Cause 时 Error() 不应为空")
	}
}

func TestAsError(t *testing.T) {
	// 已识别的业务错误原样返回。
	e := Unauthorized("未登录")
	if got := AsError(e); got != e {
		t.Fatalf("AsError 应原样返回 *Error")
	}

	// 未知错误统一归一成内部错误，且保留底层原因。
	err := errors.New("未知失败")
	got := AsError(err)
	if got.Status != http.StatusInternalServerError || got.Code != CodeInternal {
		t.Fatalf("AsError(未知错误) = status %d code %q", got.Status, got.Code)
	}
	if !errors.Is(got, err) {
		t.Fatalf("AsError 应保留底层原因")
	}

	// 包装过的 *Error 也能被识别。
	wrapped := fmt.Errorf("上下文: %w", Unauthorized("包装"))
	if got := AsError(wrapped); got.Code != CodeUnauthorized {
		t.Fatalf("AsError(包装) code = %q", got.Code)
	}
}

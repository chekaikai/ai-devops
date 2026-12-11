// Package apperr 定义贯穿全应用的业务错误。
//
// 单独成包的关键原因：领域服务要能返回「找不到」「冲突」「状态非法」这类错误，
// 但绝不能为了这个去 import HTTP 层。这里只依赖 status 的语义（一个整数），
// 不依赖任何 Web 框架，所以 service / repository / handler 都能用同一套错误。
package apperr

import (
	"errors"
	"fmt"
	"net/http"
)

// Code 是稳定的机器可读错误码。前端按 code 做文案映射与分支判断，
// 因此这些字符串一旦发布就不能再改。
type Code string

const (
	CodeUnauthorized Code = "UNAUTHORIZED"
	CodeTokenExpired Code = "TOKEN_EXPIRED"
	CodeForbidden    Code = "FORBIDDEN"
	CodeNotFound     Code = "NOT_FOUND"
	CodeConflict     Code = "CONFLICT"
	CodeStateInvalid Code = "STATE_INVALID"
	CodeValidation   Code = "VALIDATION_FAILED"
	CodeUpstream     Code = "UPSTREAM_ERROR"
	CodeRateLimited  Code = "RATE_LIMITED"
	CodeInternal     Code = "INTERNAL_ERROR"
)

// Error 是业务错误的统一表示。
//
//   - Status 决定 HTTP 状态码，Code 决定前端行为，Message 直接给用户看；
//   - Cause 保留底层原因，只进日志不进响应，避免把 SQL 报错或内网地址泄露出去。
type Error struct {
	Status  int
	Code    Code
	Message string
	Details any
	Cause   error
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %s (%v)", e.Code, e.Message, e.Cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Cause }

func newError(status int, code Code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

func NotFound(what string) *Error {
	return newError(http.StatusNotFound, CodeNotFound, what+"不存在")
}

func Conflict(message string) *Error { return newError(http.StatusConflict, CodeConflict, message) }

func Unauthorized(message string) *Error {
	return newError(http.StatusUnauthorized, CodeUnauthorized, message)
}

func TokenExpired(message string) *Error {
	return newError(http.StatusUnauthorized, CodeTokenExpired, message)
}

func Forbidden(message string) *Error { return newError(http.StatusForbidden, CodeForbidden, message) }

func StateInvalid(message string) *Error {
	return newError(http.StatusConflict, CodeStateInvalid, message)
}

func Validation(message string, details any) *Error {
	e := newError(http.StatusUnprocessableEntity, CodeValidation, message)
	e.Details = details
	return e
}

func Upstream(message string, cause error) *Error {
	e := newError(http.StatusBadGateway, CodeUpstream, message)
	e.Cause = cause
	return e
}

func RateLimited(message string) *Error {
	return newError(http.StatusTooManyRequests, CodeRateLimited, message)
}

// PayloadTooLarge 表示请求体超过服务端上限（当前 1MB）。
// 复用 CodeValidation：前端对这类错误本来就走「请求参数有问题」的提示分支，
// 真正需要区分的是 413 这个状态码，而不是新增一个前端还不认识的错误码。
func PayloadTooLarge(message string) *Error {
	return newError(http.StatusRequestEntityTooLarge, CodeValidation, message)
}

func Internal(message string, cause error) *Error {
	e := newError(http.StatusInternalServerError, CodeInternal, message)
	e.Cause = cause
	return e
}

// AsError 把任意错误归一成 *Error。未识别的错误一律按内部错误处理，
// 这样 handler 可以直接 return err，不必到处写类型断言。
func AsError(err error) *Error {
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr
	}
	return Internal("服务器内部错误", err)
}

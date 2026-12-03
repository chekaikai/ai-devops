package httpapi

import "github.com/pcxx/ops-platform/internal/apperr"

// 错误类型统一放在 apperr，这里只做别名转发。
// 好处是领域服务可以直接返回业务错误，不必 import HTTP 层。
type (
	Error = apperr.Error
	Code  = apperr.Code
)

const (
	CodeUnauthorized = apperr.CodeUnauthorized
	CodeTokenExpired = apperr.CodeTokenExpired
	CodeForbidden    = apperr.CodeForbidden
	CodeNotFound     = apperr.CodeNotFound
	CodeConflict     = apperr.CodeConflict
	CodeStateInvalid = apperr.CodeStateInvalid
	CodeValidation   = apperr.CodeValidation
	CodeUpstream     = apperr.CodeUpstream
	CodeRateLimited  = apperr.CodeRateLimited
	CodeInternal     = apperr.CodeInternal
)

var (
	NotFound        = apperr.NotFound
	Conflict        = apperr.Conflict
	Unauthorized    = apperr.Unauthorized
	TokenExpired    = apperr.TokenExpired
	Forbidden       = apperr.Forbidden
	StateInvalid    = apperr.StateInvalid
	Validation      = apperr.Validation
	Upstream        = apperr.Upstream
	RateLimited     = apperr.RateLimited
	PayloadTooLarge = apperr.PayloadTooLarge
	Internal        = apperr.Internal
	AsError         = apperr.AsError
)

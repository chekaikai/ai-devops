package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func decodeRequest(t *testing.T, body string) error {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/x", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	var dst struct {
		Name string `json:"name"`
	}
	return DecodeJSON(r, &dst)
}

func TestDecodeJSONOK(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/x", strings.NewReader(`{"name":"hello"}`))
	r.Header.Set("Content-Type", "application/json")
	var dst struct {
		Name string `json:"name"`
	}
	if err := DecodeJSON(r, &dst); err != nil {
		t.Fatalf("合法请求体应解析成功: %v", err)
	}
	if dst.Name != "hello" {
		t.Fatalf("name = %q", dst.Name)
	}
}

func TestDecodeJSONEmptyBody(t *testing.T) {
	err := decodeRequest(t, ``)
	if err == nil {
		t.Fatalf("空请求体应报错")
	}
	appErr := AsError(err)
	if appErr.Status != 422 || appErr.Code != CodeValidation {
		t.Fatalf("空请求体应 422 VALIDATION_FAILED, got status=%d code=%q", appErr.Status, appErr.Code)
	}
}

func TestDecodeJSONSyntaxError(t *testing.T) {
	err := decodeRequest(t, `{"name":`)
	if err == nil {
		t.Fatalf("非法 JSON 应报错")
	}
	if appErr := AsError(err); appErr.Status != 422 {
		t.Fatalf("语法错误应 422, got %d", appErr.Status)
	}
}

func TestDecodeJSONTypeMismatch(t *testing.T) {
	err := decodeRequest(t, `{"name":123}`)
	if err == nil {
		t.Fatalf("类型不匹配应报错")
	}
	if appErr := AsError(err); appErr.Status != 422 {
		t.Fatalf("类型错误应 422, got %d", appErr.Status)
	}
}

func TestDecodeJSONUnknownField(t *testing.T) {
	err := decodeRequest(t, `{"name":"x","verison":"typo"}`)
	if err == nil {
		t.Fatalf("未知字段应报错")
	}
	if appErr := AsError(err); appErr.Status != 422 {
		t.Fatalf("未知字段应 422, got %d", appErr.Status)
	}
}

func TestDecodeJSONMultipleObjects(t *testing.T) {
	err := decodeRequest(t, `{"name":"a"}{"name":"b"}`)
	if err == nil {
		t.Fatalf("多个对象应报错")
	}
	if appErr := AsError(err); appErr.Status != 422 {
		t.Fatalf("多对象应 422, got %d", appErr.Status)
	}
}

func TestDecodeJSONTooLarge(t *testing.T) {
	body := `{"name":"` + strings.Repeat("x", 2<<20) + `"}`
	err := decodeRequest(t, body)
	if err == nil {
		t.Fatalf("超限请求体应报错")
	}
	appErr := AsError(err)
	if appErr.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限应 413, got %d", appErr.Status)
	}
	if appErr.Code != CodeValidation {
		t.Fatalf("超限错误码应复用 VALIDATION_FAILED, got %q", appErr.Code)
	}
}

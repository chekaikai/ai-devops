package service

import (
	"strings"
	"testing"
)

func TestDiagnoseByRules(t *testing.T) {
	cases := []struct {
		name     string
		errText  string
		evidence string
		wantWord string
	}{
		{"oom", "step failed", "container terminated with exit code 137 (OOMKilled)", "内存溢出"},
		{"auth", "unauthorized", "POST /v2/demo/app: 401 authentication required", "鉴权失败"},
		{"image pull", "rollout failed", "Pod stuck in ImagePullBackOff: manifest unknown", "镜像拉取失败"},
		{"timeout", "context deadline exceeded", "waiting for deployment", "超时"},
		{"host key", "SSH 主机指纹与登记记录不一致", "", "指纹"},
		{"fallback", "some unknown failure", "random log line", "请结合错误摘要"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := diagnoseByRules([]string{"step-1"}, tc.errText, tc.evidence)
			if res.Source != "rules" {
				t.Fatalf("source = %q, want rules", res.Source)
			}
			if !strings.Contains(res.Summary, tc.wantWord) {
				t.Fatalf("summary = %q, want substring %q", res.Summary, tc.wantWord)
			}
			if len(res.Suggestions) == 0 {
				t.Fatal("expected non-empty suggestions")
			}
		})
	}
}

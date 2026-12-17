package dsl

import (
	"reflect"
	"strings"
	"testing"

	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

const sampleYAML = `
name: hello-backend
description: 从 Gitee main 检出，Maven 打包，构建推送并部署到测试 K8s
options:
  timeout: 30m
  maxParallel: 4
variables:
  BRANCH: main
  IMAGE: "192.168.2.102/demo/hello-backend:main-c5ad2ad-test"
stages:
  - name: 构建
    steps:
      - key: build
        name: 检出并构建
        uses: image-build
        with:
          language: java
          branch: ${{ vars.BRANCH }}
          image: ${{ vars.IMAGE }}
          replicas: 2
        timeout: 20m
        retries: 1
  - name: 部署
    steps:
      - key: approve
        approval: true
      - name: 滚动发布
        uses: deploy-rolling
        needs: [build, approve]
        with:
          image: ${{ steps.build.outputs.image }}
          namespace: test
        when: success()
post:
  always:
    - key: notify
      uses: echo
      with:
        message: done
  failure:
    - uses: echo
      with:
        message: failed
`

func TestParseCompilesDefinition(t *testing.T) {
	result, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if result.Name != "hello-backend" {
		t.Fatalf("name = %q", result.Name)
	}
	if !strings.Contains(result.Description, "Gitee") {
		t.Fatalf("description = %q", result.Description)
	}
	def := result.Definition
	if def.TimeoutSec != 1800 || def.MaxParallel != 4 {
		t.Fatalf("options = %d/%d", def.TimeoutSec, def.MaxParallel)
	}
	if def.Variables["BRANCH"] != "main" || !strings.Contains(def.Variables["IMAGE"], "192.168.2.102") {
		t.Fatalf("variables = %v", def.Variables)
	}
	if len(def.Stages) != 3 {
		t.Fatalf("stages = %d, want 3 (2 main + post)", len(def.Stages))
	}
	build := def.Stages[0].Steps[0]
	if build.Plugin != "image-build" || build.TimeoutSec != 1200 || build.Retries != 1 {
		t.Fatalf("build step = %+v", build)
	}
	if build.Input["replicas"] != float64(2) {
		t.Fatalf("with 数字应统一成 float64, got %T %v", build.Input["replicas"], build.Input["replicas"])
	}
	if def.Stages[0].Key != "stage-1" || def.Stages[1].Steps[1].Key != "step-1" {
		t.Fatalf("auto keys = %q / %q", def.Stages[0].Key, def.Stages[1].Steps[1].Key)
	}

	post := def.Stages[2]
	if post.Key != "post" || len(post.Steps) != 2 {
		t.Fatalf("post stage = %+v", post)
	}
	wantNeeds := map[string]bool{"build": true, "approve": true, "step-1": true}
	var failureSeen, alwaysSeen bool
	for _, step := range post.Steps {
		if len(step.Needs) != len(wantNeeds) {
			t.Fatalf("post step %q needs = %v, want all main steps", step.Key, step.Needs)
		}
		for _, dep := range step.Needs {
			if !wantNeeds[dep] {
				t.Fatalf("post step %q needs unexpected %q", step.Key, dep)
			}
		}
		switch step.Condition {
		case "failure()":
			failureSeen = true
		case "always()":
			alwaysSeen = true
			if step.Key != "notify" {
				t.Fatalf("post always key = %q, want notify", step.Key)
			}
		default:
			t.Fatalf("unexpected post condition %q", step.Condition)
		}
	}
	if !failureSeen || !alwaysSeen {
		t.Fatalf("post conditions missing: failure=%v always=%v", failureSeen, alwaysSeen)
	}
}

func TestParseReportsProblems(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "unknown field",
			yaml: "stages:\n  - name: s\n    steps:\n      - uses: echo\n        with: {}\n        retries2: 1\n",
			want: "retries2",
		},
		{
			name: "missing uses",
			yaml: "stages:\n  - name: s\n    steps:\n      - name: no plugin\n",
			want: "缺少 uses",
		},
		{
			name: "bad duration",
			yaml: "options:\n  timeout: banana\nstages:\n  - name: s\n    steps:\n      - uses: echo\n",
			want: "无法解析时长",
		},
		{
			name: "unsupported expression",
			yaml: "stages:\n  - name: s\n    steps:\n      - uses: echo\n        with:\n          message: \"${{ env.HOME }}\"\n",
			want: "不支持的插值表达式",
		},
		{
			name: "output ref without needs",
			yaml: "stages:\n  - name: s\n    steps:\n      - key: a\n        uses: echo\n      - key: b\n        uses: echo\n        with:\n          message: \"${{ steps.a.outputs.x }}\"\n",
			want: "不在 needs 里",
		},
		{
			name: "unknown step ref",
			yaml: "stages:\n  - name: s\n    steps:\n      - key: b\n        uses: echo\n        with:\n          message: \"${{ steps.ghost.outputs.x }}\"\n",
			want: "不存在的步骤",
		},
		{
			name: "invalid variable name",
			yaml: "variables:\n  1BAD: x\nstages:\n  - name: s\n    steps:\n      - uses: echo\n",
			want: "变量名",
		},
		{
			name: "empty yaml",
			yaml: "   \n",
			want: "为空",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want contains %q", err.Error(), tc.want)
			}
		})
	}
}

func TestRenderParseRoundTrip(t *testing.T) {
	first, err := Parse([]byte(sampleYAML))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	rendered, err := Render(first.Definition)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(rendered, "uses: image-build") || !strings.Contains(rendered, "${{ steps.build.outputs.image }}") {
		t.Fatalf("rendered yaml missing expected content:\n%s", rendered)
	}
	if !strings.Contains(rendered, "post:") || !strings.Contains(rendered, "timeout: 20m") {
		t.Fatalf("rendered yaml missing post/timeout:\n%s", rendered)
	}
	second, err := Parse([]byte(rendered))
	if err != nil {
		t.Fatalf("Parse rendered: %v\n%s", err, rendered)
	}
	if !reflect.DeepEqual(first.Definition, second.Definition) {
		t.Fatalf("round trip mismatch:\nfirst:  %#v\nsecond: %#v\nyaml:\n%s", first.Definition, second.Definition, rendered)
	}
}

func TestRenderLegacyReferences(t *testing.T) {
	def := model.Definition{
		Stages: []model.Stage{{
			Key:  "s",
			Name: "s",
			Steps: []model.Step{
				{Key: "a", Name: "a", Plugin: "echo"},
				{Key: "b", Name: "b", Plugin: "deploy-rolling", Needs: []string{"a"}, Input: map[string]any{
					"image":  map[string]any{"$output": "a.image"},
					"branch": map[string]any{"$var": "BRANCH"},
				}},
			},
		}},
	}
	rendered, err := Render(def)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(rendered, "${{ steps.a.outputs.image }}") || !strings.Contains(rendered, "${{ vars.BRANCH }}") {
		t.Fatalf("legacy refs not rendered:\n%s", rendered)
	}
	parsed, err := Parse([]byte(rendered))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	got := parsed.Definition.Stages[0].Steps[1].Input
	if got["image"] != "${{ steps.a.outputs.image }}" || got["branch"] != "${{ vars.BRANCH }}" {
		t.Fatalf("input = %v", got)
	}
}

func TestInterpolate(t *testing.T) {
	got, err := Interpolate("hello ${{ vars.NAME }} / ${{ steps.build.outputs.count }}", func(expr string) (any, error) {
		switch expr {
		case "vars.NAME":
			return "world", nil
		case "steps.build.outputs.count":
			return 3, nil
		}
		return nil, nil
	})
	if err != nil {
		t.Fatalf("Interpolate: %v", err)
	}
	if got != "hello world / 3" {
		t.Fatalf("got %q", got)
	}
	if _, err := Interpolate("${{ env.X }}", func(string) (any, error) { return "", nil }); err == nil {
		t.Fatal("expected unsupported expression error")
	}
}

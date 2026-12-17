package service

import (
	"context"
	"strings"
	"testing"

	"github.com/pcxx/ops-platform/internal/apperr"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

func newPluginManager(t *testing.T) *plugins.Manager {
	t.Helper()
	reg := plugins.NewRegistry()
	if err := reg.Register(stubPlugin{}); err != nil {
		t.Fatal(err)
	}
	return plugins.NewManager(reg, 0, nil)
}

type stubPlugin struct{}

func (stubPlugin) Name() string    { return "echo" }
func (stubPlugin) Version() string { return "v1" }
func (stubPlugin) Execute(ctx context.Context, input map[string]interface{}) (map[string]interface{}, error) {
	return nil, nil
}

func TestCheckDefinitionRejectsUnknownPlugin(t *testing.T) {
	svc := &Service{plugins: newPluginManager(t)}
	_, err := svc.checkDefinition(model.Definition{Stages: []model.Stage{{
		Key: "s", Name: "s", Steps: []model.Step{{Key: "a", Name: "a", Plugin: "not-installed"}},
	}}})
	if err == nil {
		t.Fatal("未注册插件应被拒绝")
	}
	if !strings.Contains(err.Error(), "未注册的插件") {
		t.Fatalf("错误信息应说明插件未注册: %v", err)
	}
}

func TestCheckDefinitionReturnsValidationProblems(t *testing.T) {
	svc := &Service{plugins: newPluginManager(t)}
	_, err := svc.checkDefinition(model.Definition{Stages: []model.Stage{{
		Key: "s", Name: "s", Steps: []model.Step{{Key: "a", Name: "a", Plugin: "echo", Needs: []string{"a"}}},
	}}})
	if err == nil {
		t.Fatal("自依赖应被拒绝")
	}
	appErr, ok := err.(*apperr.Error)
	if !ok || appErr.Status != 422 {
		t.Fatalf("应返回 422 校验错误，实际 %T %v", err, err)
	}
	if appErr.Details == nil {
		t.Fatal("应把每条问题放进 Details")
	}
}

func TestValidateInputName(t *testing.T) {
	svc := &Service{plugins: newPluginManager(t)}
	if _, _, _, _, err := svc.validateInput(context.Background(), PipelineInput{Name: "  "}); err == nil {
		t.Fatal("空名称应被拒绝")
	}
	long := strings.Repeat("x", model.MaxNameLen+1)
	if _, _, _, _, err := svc.validateInput(context.Background(), PipelineInput{Name: long}); err == nil {
		t.Fatal("超长名称应被拒绝")
	}
}

func TestValidateInputFromYAML(t *testing.T) {
	svc := &Service{plugins: newPluginManager(t)}
	raw := `name: yaml-pipeline
description: 来自仓库
variables:
  ENV: test
stages:
  - name: build
    steps:
      - key: hello
        uses: echo
        with:
          message: "hello ${{ vars.ENV }}"
`
	name, desc, def, sourceYAML, err := svc.validateInput(context.Background(), PipelineInput{YAML: raw})
	if err != nil {
		t.Fatalf("validateInput() error = %v", err)
	}
	if name != "yaml-pipeline" || desc != "来自仓库" {
		t.Fatalf("name/description = %q/%q", name, desc)
	}
	if sourceYAML != raw {
		t.Fatal("应原样保留提交的 YAML")
	}
	if def.Variables["ENV"] != "test" {
		t.Fatalf("variables = %v", def.Variables)
	}
	if len(def.Stages) != 1 || len(def.Stages[0].Steps) != 1 || def.Stages[0].Steps[0].Plugin != "echo" {
		t.Fatalf("解析出的定义不符合预期: %+v", def)
	}
}

func TestValidateInputRejectsBadYAML(t *testing.T) {
	svc := &Service{plugins: newPluginManager(t)}
	_, _, _, _, err := svc.validateInput(context.Background(), PipelineInput{Name: "x", YAML: "stages: ["})
	if err == nil {
		t.Fatal("非法 YAML 应被拒绝")
	}
	raw := `stages:
  - steps:
      - key: a
        uses: not-installed
`
	_, _, _, _, err = svc.validateInput(context.Background(), PipelineInput{Name: "x", YAML: raw})
	if err == nil || !strings.Contains(err.Error(), "未注册的插件") {
		t.Fatalf("未注册插件应被拒绝，实际 %v", err)
	}
}

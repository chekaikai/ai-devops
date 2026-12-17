package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

func defOf(stages ...model.Stage) model.Definition {
	return model.Definition{Version: 1, Stages: stages}
}

func stageOf(key string, steps ...model.Step) model.Stage {
	return model.Stage{Key: key, Name: key, Steps: steps}
}

func stepOf(key string, needs ...string) model.Step {
	return model.Step{Key: key, Name: key, Plugin: "echo", Needs: needs}
}

func TestValidateRejectsBrokenDefinitions(t *testing.T) {
	cases := []struct {
		name string
		def  model.Definition
		want string
	}{
		{
			name: "没有阶段",
			def:  model.Definition{},
			want: "至少需要一个阶段",
		},
		{
			name: "阶段没有步骤",
			def:  defOf(model.Stage{Key: "build", Name: "构建"}),
			want: "至少需要一个步骤",
		},
		{
			name: "重复步骤 key",
			def: defOf(
				stageOf("a", stepOf("step")),
				stageOf("b", stepOf("step")),
			),
			want: "重复",
		},
		{
			name: "自依赖",
			def:  defOf(stageOf("a", stepOf("step", "step"))),
			want: "不能依赖自己",
		},
		{
			name: "依赖不存在",
			def:  defOf(stageOf("a", stepOf("step", "ghost"))),
			want: "不存在",
		},
		{
			name: "环路",
			def: defOf(stageOf("a",
				stepOf("a1", "b1"),
				stepOf("b1", "a1"),
			)),
			want: "存在环",
		},
		{
			name: "非法 key",
			def:  defOf(stageOf("Build Stage", model.Step{Key: "a", Name: "a", Plugin: "echo"})),
			want: "key",
		},
		{
			name: "缺少插件",
			def:  defOf(stageOf("a", model.Step{Key: "step", Name: "step"})),
			want: "必须指定插件",
		},
		{
			name: "条件语法错误",
			def:  defOf(stageOf("a", model.Step{Key: "step", Name: "step", Plugin: "echo", Condition: "when()"})),
			want: "执行条件不合法",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := Validate(c.def)
			if err == nil {
				t.Fatal("期望校验失败")
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("错误类型应为 ValidationError，实际 %T", err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("错误信息 %q 不包含 %q", err.Error(), c.want)
			}
		})
	}
}

func TestValidateAcceptsApprovalOnlyStep(t *testing.T) {
	def := defOf(stageOf("release", model.Step{
		Key: "gate", Name: "人工确认", Approval: true,
	}))
	if err := Validate(def); err != nil {
		t.Fatalf("纯审批节点应通过校验: %v", err)
	}
}

func TestTopoOrderStable(t *testing.T) {
	def := defOf(
		stageOf("s1", stepOf("b"), stepOf("a")),
		stageOf("s2", stepOf("c", "a", "b"), stepOf("d", "c")),
	)
	got := TopoOrder(def)
	want := []string{"b", "a", "c", "d"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("TopoOrder = %v, want %v", got, want)
	}
}

func TestValidateCycleReportsPath(t *testing.T) {
	def := defOf(stageOf("s",
		stepOf("a", "c"),
		stepOf("b", "a"),
		stepOf("c", "b"),
	))
	err := Validate(def)
	if err == nil {
		t.Fatal("期望检测到环")
	}
	if !strings.Contains(err.Error(), "→") {
		t.Fatalf("环错误应给出路径，实际: %v", err)
	}
}

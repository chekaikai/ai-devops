package engine

import (
	"testing"

	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

func TestEvalCondition(t *testing.T) {
	success := ConditionContext{Deps: []model.Status{model.StatusSuccess}}
	failed := ConditionContext{Deps: []model.Status{model.StatusFailed}}
	canceled := ConditionContext{Deps: []model.Status{model.StatusCanceled}}
	noDeps := ConditionContext{}
	vars := ConditionContext{
		Vars: map[string]string{"env": "prod", "region": "cn-north"},
		Deps: []model.Status{model.StatusSuccess},
	}

	cases := []struct {
		name    string
		expr    string
		ctx     ConditionContext
		want    bool
		wantErr bool
	}{
		{name: "空条件默认成功", expr: "", ctx: success, want: true},
		{name: "空条件依赖失败", expr: "", ctx: failed, want: false},
		{name: "success 无依赖", expr: "success()", ctx: noDeps, want: true},
		{name: "success 依赖成功", expr: "success()", ctx: success, want: true},
		{name: "success 依赖失败", expr: "success()", ctx: failed, want: false},
		{name: "failure 依赖失败", expr: "failure()", ctx: failed, want: true},
		{name: "failure 依赖成功", expr: "failure()", ctx: success, want: false},
		{name: "always", expr: "always()", ctx: failed, want: true},
		{name: "canceled", expr: "canceled()", ctx: canceled, want: true},
		{name: "canceled 未取消", expr: "canceled()", ctx: failed, want: false},
		{name: "变量相等", expr: `vars.env == "prod"`, ctx: vars, want: true},
		{name: "单引号变量", expr: `vars.env == 'prod'`, ctx: vars, want: true},
		{name: "变量不等", expr: `vars.env != 'prod'`, ctx: vars, want: false},
		{name: "变量不存在按空串", expr: `vars.missing == ''`, ctx: vars, want: true},
		{name: "与", expr: `vars.env == 'prod' && vars.region == 'cn-north'`, ctx: vars, want: true},
		{name: "或", expr: `vars.env == 'dev' || failure()`, ctx: vars, want: false},
		{name: "非", expr: `!failure()`, ctx: success, want: true},
		{name: "括号", expr: `(vars.env == 'prod' && success())`, ctx: vars, want: true},
		{name: "未知函数", expr: "sometimes()", ctx: success, wantErr: true},
		{name: "缺少比较符", expr: "vars.env = 'prod'", ctx: vars, wantErr: true},
		{name: "值未加引号", expr: "vars.env == prod", ctx: vars, wantErr: true},
		{name: "尾部多余", expr: "success() &&", ctx: success, wantErr: true},
		{name: "未知标识符", expr: "env == 'prod'", ctx: vars, wantErr: true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := EvalCondition(c.expr, c.ctx)
			if c.wantErr {
				if err == nil {
					t.Fatalf("期望报错，实际得到 %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("EvalCondition(%q) error: %v", c.expr, err)
			}
			if got != c.want {
				t.Fatalf("EvalCondition(%q) = %v, want %v", c.expr, got, c.want)
			}
		})
	}
}

func TestEvalConditionSkippedIsNotSuccess(t *testing.T) {
	// 上游被跳过时，下游默认也应跳过；否则条件分支会在不该跑的环境继续跑。
	ctx := ConditionContext{Deps: []model.Status{model.StatusSkipped}}
	if ok, err := EvalCondition("", ctx); err != nil || ok {
		t.Fatalf("skipped 依赖不应视为成功: ok=%v err=%v", ok, err)
	}
	if ok, err := EvalCondition("always()", ctx); err != nil || !ok {
		t.Fatalf("always 应无视 skipped: ok=%v err=%v", ok, err)
	}
}

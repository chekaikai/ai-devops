package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/pcxx/ops-platform/internal/pipeline/dsl"
	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

// resolveStepInputs 在执行前把步骤输入里的引用替换成真实值。
//
// 支持四种写法（前两种是既有 JSON 形态，后两种是 YAML DSL 编译出来的写法）：
//   - {"$var": "BRANCH"}                    整值引用变量，保留原类型；
//   - {"$output": "build.image"}            整值引用上游步骤输出的字段；
//   - "${{ vars.BRANCH }}"                  YAML 字符串插值（可整值，也可嵌在文本里）；
//   - "${{ steps.build.outputs.image }}"    同上，引用直接依赖的输出。
//
// 输出引用必须指向 needs 里的直接依赖，避免隐式依赖绕过 DAG 排序。
func (e *Engine) resolveStepInputs(ctx context.Context, id string, step model.Step, vars map[string]string) (model.Step, error) {
	if len(step.Input) == 0 {
		return step, nil
	}
	var executions map[string]*model.StepExecution
	loadSteps := func() (map[string]*model.StepExecution, error) {
		if executions != nil {
			return executions, nil
		}
		var err error
		executions, err = e.store.LoadSteps(ctx, id)
		return executions, err
	}

	resolveVariable := func(name string) (string, error) {
		v, exists := vars[name]
		if !exists {
			return "", fmt.Errorf("步骤 %s 引用了未知变量 %s", step.Key, name)
		}
		return v, nil
	}
	resolveOutput := func(path string) (any, error) {
		split := strings.LastIndexByte(path, '.')
		if split < 1 || !slices.Contains(step.Needs, path[:split]) {
			return nil, fmt.Errorf("步骤 %s 只能引用直接依赖的输出", step.Key)
		}
		steps, err := loadSteps()
		if err != nil {
			return nil, err
		}
		upstream := steps[path[:split]]
		if upstream == nil || upstream.Status != model.StatusSuccess {
			return nil, fmt.Errorf("依赖步骤 %s 没有成功输出", path[:split])
		}
		v, exists := upstream.Output[path[split+1:]]
		if !exists {
			return nil, fmt.Errorf("缺少步骤输出 %s", path)
		}
		return v, nil
	}

	var resolveExpr func(expr string) (any, error)
	resolveExpr = func(expr string) (any, error) {
		expr = strings.TrimSpace(expr)
		if name, ok := strings.CutPrefix(expr, "vars."); ok {
			if name == "" || strings.ContainsAny(name, " \t\n.{}") {
				return nil, fmt.Errorf("步骤 %s 的变量表达式不合法：%q", step.Key, expr)
			}
			return resolveVariable(name)
		}
		if rest, ok := strings.CutPrefix(expr, "steps."); ok {
			at := strings.Index(rest, ".outputs.")
			if at < 1 {
				return nil, fmt.Errorf("步骤 %s 的输出引用不合法：%q（示例：steps.build.outputs.image）", step.Key, expr)
			}
			dep, field := rest[:at], rest[at+len(".outputs."):]
			if field == "" {
				return nil, fmt.Errorf("步骤 %s 的输出引用缺少字段名", step.Key)
			}
			return resolveOutput(dep + "." + field)
		}
		return nil, fmt.Errorf("步骤 %s 的输入包含不支持的插值表达式 %q（只支持 vars.KEY 与 steps.KEY.outputs.FIELD）", step.Key, expr)
	}

	var resolveValue func(value any) (any, error)
	resolveValue = func(value any) (any, error) {
		switch typed := value.(type) {
		case map[string]any:
			if len(typed) == 1 {
				if name, ok := typed["$var"].(string); ok {
					return resolveVariable(name)
				}
				if path, ok := typed["$output"].(string); ok {
					return resolveOutput(path)
				}
			}
			out := make(map[string]any, len(typed))
			for key, child := range typed {
				resolved, err := resolveValue(child)
				if err != nil {
					return nil, err
				}
				out[key] = resolved
			}
			return out, nil
		case []any:
			out := make([]any, len(typed))
			for index, child := range typed {
				resolved, err := resolveValue(child)
				if err != nil {
					return nil, err
				}
				out[index] = resolved
			}
			return out, nil
		case string:
			if !strings.Contains(typed, "${{") {
				return typed, nil
			}
			// 整串只有一个表达式时保留原始类型（数字/对象也能传给插件）；
			// 内嵌在文本里的表达式按字符串拼接。
			if trimmed := strings.TrimSpace(typed); strings.HasPrefix(trimmed, "${{") &&
				strings.HasSuffix(trimmed, "}}") && strings.Count(trimmed, "${{") == 1 && strings.Count(trimmed, "}}") == 1 {
				return resolveExpr(trimmed[3 : len(trimmed)-2])
			}
			return dsl.Interpolate(typed, resolveExpr)
		default:
			return value, nil
		}
	}

	input := make(map[string]any, len(step.Input))
	for key, value := range step.Input {
		resolved, err := resolveValue(value)
		if err != nil {
			return step, err
		}
		input[key] = resolved
	}
	step.Input = input
	return step, nil
}

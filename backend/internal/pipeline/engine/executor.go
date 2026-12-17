package engine

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/pcxx/ops-platform/internal/pipeline/model"
	"github.com/pcxx/ops-platform/internal/pipeline/plugins"
)

// Executor 负责「跑一次插件」。重试、审批、状态落库都在引擎层，
// 这里只关心单次调用：注入输入、限时、收集输出。
type Executor struct {
	manager *plugins.Manager
}

func NewExecutor(manager *plugins.Manager) *Executor {
	return &Executor{manager: manager}
}

// Run 执行一次插件调用。返回的 output 已经去掉 logs（日志走事件流），
// 但保留 artifacts，由引擎转成制品记录。
func (e *Executor) Run(ctx context.Context, step model.Step, executionID string, vars map[string]string, logLine func(string)) (map[string]any, error) {
	input := make(map[string]any, len(step.Input)+3)
	for k, v := range step.Input {
		input[k] = v
	}
	input["vars"] = vars
	input["executionId"] = executionID
	input["stepKey"] = step.Key

	output, err := e.manager.Execute(ctx, step.Plugin, input, stepDuration(step), logLine)
	if output == nil {
		return nil, err
	}

	// 插件可以在 output.logs 里一次性返回多行日志（例如命令输出）。
	// 统一转成事件，前端不必为「实时日志」与「结果日志」写两套渲染。
	if raw, ok := output[plugins.OutputLogs]; ok {
		for _, line := range stringList(raw) {
			logLine(line)
		}
		delete(output, plugins.OutputLogs)
	}
	return output, err
}

// Artifacts 从插件输出里解析制品。
func Artifacts(output map[string]any, executionID, stepKey string) []model.Artifact {
	raw, ok := output[plugins.OutputArtifacts]
	if !ok {
		return nil
	}
	var list []any
	switch typed := raw.(type) {
	case []any:
		list = typed
	case []map[string]any:
		list = make([]any, 0, len(typed))
		for _, item := range typed {
			list = append(list, item)
		}
	default:
		return nil
	}
	out := make([]model.Artifact, 0, len(list))
	for _, item := range list {
		fields, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ref, _ := fields["ref"].(string)
		if strings.TrimSpace(ref) == "" {
			continue
		}
		a := model.Artifact{
			ExecutionID: executionID,
			StepKey:     stepKey,
			Name:        stringField(fields, "name"),
			Kind:        stringField(fields, "kind"),
			Ref:         ref,
			Digest:      stringField(fields, "digest"),
		}
		if a.Name == "" {
			a.Name = ref
		}
		if size, ok := fields["size"].(float64); ok {
			a.Size = int64(size)
		}
		out = append(out, a)
	}
	return out
}

// SanitizeOutput 序列化前做两件事：抹掉密钥、限制体积。
//
// 密钥泄漏最常见的路径不是日志，而是插件把整个输入原样回显到 output 里。
// 在落库前统一过一遍，比要求每个插件自觉可靠得多。
func SanitizeOutput(output map[string]any, secrets []string) map[string]any {
	if len(output) == 0 {
		return nil
	}
	raw, err := json.Marshal(output)
	if err != nil {
		return map[string]any{"error": "输出无法序列化"}
	}
	var cleaned map[string]any
	if err := json.Unmarshal(raw, &cleaned); err != nil {
		return map[string]any{"error": "输出包含无法解析的内容"}
	}
	return redactOutputValue(cleaned, secrets).(map[string]any)
}

func redactOutputValue(value any, secrets []string) any {
	switch item := value.(type) {
	case string:
		return Redact(item, secrets)
	case map[string]any:
		clean := make(map[string]any, len(item))
		for key, child := range item {
			clean[Redact(key, secrets)] = redactOutputValue(child, secrets)
		}
		return clean
	case []any:
		for index, child := range item {
			item[index] = redactOutputValue(child, secrets)
		}
	}
	return value
}

// Redact 把已知密钥值替换成掩码。
//
// 按长度倒序替换：先替换长串，避免短密钥是长密钥子串时留下半截明文。
func Redact(text string, secrets []string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	ordered := append([]string(nil), secrets...)
	sort.Slice(ordered, func(i, j int) bool { return len(ordered[i]) > len(ordered[j]) })
	pairs := make([]string, 0, len(ordered)*2)
	for _, secret := range ordered {
		if secret != "" {
			pairs = append(pairs, secret, "***")
		}
	}
	return strings.NewReplacer(pairs...).Replace(text)

}

// SecretValues 从变量表里挑出密钥值，供 Redact 使用。
func SecretValues(vars map[string]string, secret map[string]bool) []string {
	if len(secret) == 0 {
		return nil
	}
	out := make([]string, 0, len(secret))
	for key, isSecret := range secret {
		if !isSecret {
			continue
		}
		if v := vars[key]; v != "" {
			out = append(out, v)
		}
	}
	return out
}

func stepDuration(step model.Step) time.Duration {
	if step.TimeoutSec <= 0 {
		return 0
	}
	return time.Duration(step.TimeoutSec) * time.Second
}

func stringField(fields map[string]any, key string) string {
	v, _ := fields[key].(string)
	return strings.TrimSpace(v)
}

func stringList(raw any) []string {
	switch v := raw.(type) {
	case string:
		if v == "" {
			return nil
		}
		return strings.Split(strings.TrimRight(v, "\n"), "\n")
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

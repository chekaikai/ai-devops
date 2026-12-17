package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

func TestResolveStepInputsInterpolation(t *testing.T) {
	def := defOf(stageOf("s",
		stepOf("build"),
		model.Step{Key: "deploy", Name: "deploy", Plugin: "echo", Needs: []string{"build"}, Input: map[string]any{
			"image":        "${{ steps.build.outputs.image }}",
			"text":         "hi ${{ vars.NAME }} from ${{ steps.build.outputs.image }}",
			"replicas":     "${{ steps.build.outputs.count }}",
			"legacyOutput": map[string]any{"$output": "build.image"},
			"legacyVar":    map[string]any{"$var": "NAME"},
			"nested": map[string]any{
				"args": []any{"--tag", "${{ vars.TAG }}"},
			},
		}},
	))
	e, store := newTestEngine(t, def, map[string]string{"NAME": "world", "TAG": "v1"}, nil)
	store.mu.Lock()
	store.steps["build"].Status = model.StatusSuccess
	store.steps["build"].Output = map[string]any{"image": "repo/app:1", "count": 3}
	store.mu.Unlock()

	resolved, err := e.resolveStepInputs(context.Background(), "exec-1", def.Stages[0].Steps[1], map[string]string{"NAME": "world", "TAG": "v1"})
	if err != nil {
		t.Fatalf("resolveStepInputs: %v", err)
	}
	got := resolved.Input
	if got["image"] != "repo/app:1" {
		t.Fatalf("image = %#v", got["image"])
	}
	if got["text"] != "hi world from repo/app:1" {
		t.Fatalf("text = %#v", got["text"])
	}
	if got["replicas"] != 3 {
		t.Fatalf("replicas = %#v (%T), want int 3", got["replicas"], got["replicas"])
	}
	if got["legacyOutput"] != "repo/app:1" || got["legacyVar"] != "world" {
		t.Fatalf("legacy refs = %#v / %#v", got["legacyOutput"], got["legacyVar"])
	}
	nested, _ := got["nested"].(map[string]any)
	args, _ := nested["args"].([]any)
	if len(args) != 2 || args[1] != "v1" {
		t.Fatalf("nested args = %#v", nested)
	}
}

func TestResolveStepInputsErrors(t *testing.T) {
	step := model.Step{Key: "deploy", Name: "deploy", Plugin: "echo", Needs: []string{"build"}, Input: map[string]any{}}
	e, store := newTestEngine(t, defOf(stageOf("s", stepOf("build"), step)), nil, nil)
	store.mu.Lock()
	store.steps["build"].Status = model.StatusSuccess
	store.steps["build"].Output = map[string]any{"image": "repo/app:1"}
	store.mu.Unlock()

	step.Input = map[string]any{"x": "${{ vars.MISSING }}"}
	if _, err := e.resolveStepInputs(context.Background(), "exec-1", step, map[string]string{}); err == nil || !strings.Contains(err.Error(), "未知变量") {
		t.Fatalf("missing var error = %v", err)
	}
	step.Input = map[string]any{"x": "${{ steps.other.outputs.image }}"}
	if _, err := e.resolveStepInputs(context.Background(), "exec-1", step, nil); err == nil || !strings.Contains(err.Error(), "直接依赖") {
		t.Fatalf("non-direct dependency error = %v", err)
	}
	step.Input = map[string]any{"x": "${{ env.HOME }}"}
	if _, err := e.resolveStepInputs(context.Background(), "exec-1", step, nil); err == nil || !strings.Contains(err.Error(), "不支持的插值表达式") {
		t.Fatalf("unsupported expression error = %v", err)
	}
}

// YAML 里声明的变量随版本快照固定；平台变量表与单次覆盖依次覆盖它。
func TestExecuteMergesSnapshotVariables(t *testing.T) {
	def := defOf(stageOf("s", model.Step{
		Key: "a", Name: "a", Plugin: "echo",
		Input: map[string]any{"message": "${{ vars.GREETING }} ${{ vars.NAME }}"},
	}))
	def.Variables = map[string]string{"GREETING": "hello", "NAME": "default"}
	e, store := newTestEngine(t, def, map[string]string{"NAME": "override"}, nil)
	if err := e.Execute(context.Background(), "exec-1"); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if got := store.steps["a"].Output["message"]; got != "hello override" {
		t.Fatalf("output message = %#v, want hello override", got)
	}
}

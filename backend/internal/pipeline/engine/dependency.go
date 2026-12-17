package engine

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

// 标识符规则：小写字母开头，允许数字、下划线、点、短横线。
// 不允许中文与空格，是因为 step key 会出现在事件、日志、依赖表达式里，
// 一旦有空格，条件表达式和 URL 参数都很难写对。
var keyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// ValidationError 汇总一份定义里的所有问题。
//
// 一次返回全部错误而不是遇到第一个就退出：配置是用户手写的，
// 逐个报错会让人来回改十几次。
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return "流水线定义不合法：" + strings.Join(e.Problems, "；")
}

// Validate 校验定义的结构与 DAG 合法性。
// 返回的错误一定是 *ValidationError，调用方据此映射成 422。
func Validate(def model.Definition) error {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	if len(def.Stages) == 0 {
		add("至少需要一个阶段")
	}
	if len(def.Stages) > model.MaxStages {
		add("阶段数不能超过 %d", model.MaxStages)
	}
	if def.TimeoutSec < 0 || def.TimeoutSec > 24*3600 {
		add("整体超时必须在 0（不限制）到 86400 秒之间")
	}
	if def.MaxParallel < 0 || def.MaxParallel > 32 {
		add("并行数必须在 0（默认 %d）到 32 之间", model.DefaultParallel)
	}

	stageKeys := make(map[string]bool, len(def.Stages))
	stepKeys := make(map[string]bool)
	needs := make(map[string][]string)
	stepCount := 0

	for i, stage := range def.Stages {
		if !keyPattern.MatchString(stage.Key) {
			add("第 %d 个阶段的 key %q 不合法（小写字母开头，只含 a-z0-9_.-，最长 64）", i+1, stage.Key)
		}
		if stage.Key != "" && stageKeys[stage.Key] {
			add("阶段 key %q 重复", stage.Key)
		}
		stageKeys[stage.Key] = true
		if strings.TrimSpace(stage.Name) == "" {
			add("第 %d 个阶段缺少名称", i+1)
		}
		if len(stage.Steps) == 0 {
			add("阶段 %q 至少需要一个步骤", stage.Key)
		}
		for j, step := range stage.Steps {
			stepCount++
			label := fmt.Sprintf("阶段 %q 的第 %d 个步骤", stage.Key, j+1)
			if pos := step.Position; pos != nil && (pos.X < 0 || pos.Y < 0 || pos.X > 50000 || pos.Y > 50000) {
				add("%s的画布坐标必须位于 0–50000", label)
			}
			if !keyPattern.MatchString(step.Key) {
				add("%s key %q 不合法（小写字母开头，只含 a-z0-9_.-，最长 64）", label, step.Key)
			}
			if step.Key != "" && stepKeys[step.Key] {
				add("步骤 key %q 重复：步骤 key 必须在整条流水线内唯一", step.Key)
			}
			stepKeys[step.Key] = true
			if strings.TrimSpace(step.Name) == "" {
				add("%s key=%q 缺少名称", label, step.Key)
			}
			if step.Plugin == "" && !step.Approval {
				add("步骤 %q 必须指定插件，或标记为纯审批节点（approval=true）", step.Key)
			}
			if step.Plugin != "" && !keyPattern.MatchString(step.Plugin) {
				add("步骤 %q 的插件名 %q 不合法", step.Key, step.Plugin)
			}
			if step.Retries < 0 || step.Retries > 10 {
				add("步骤 %q 的重试次数必须在 0 到 10 之间", step.Key)
			}
			if step.TimeoutSec < 0 || step.TimeoutSec > 24*3600 {
				add("步骤 %q 的超时必须在 0（继承整体）到 86400 秒之间", step.Key)
			}
			if err := ValidateCondition(step.Condition); err != nil {
				add("步骤 %q 的执行条件不合法：%v", step.Key, err)
			}
			if len(step.Input) > 0 {
				raw, err := json.Marshal(step.Input)
				if err != nil {
					add("步骤 %q 的输入无法序列化：%v", step.Key, err)
				} else if len(raw) > model.MaxInputBytes {
					add("步骤 %q 的输入超过 %d 字节上限", step.Key, model.MaxInputBytes)
				}
			}
			if len(step.Needs) > 0 {
				if err := checkNeeds(step.Key, step.Needs); err != nil {
					add("%v", err)
				}
				needs[step.Key] = append(needs[step.Key], step.Needs...)
			}
		}
	}

	if stepCount == 0 {
		add("至少需要一个步骤")
	}
	if stepCount > model.MaxSteps {
		add("步骤数不能超过 %d", model.MaxSteps)
	}

	// 依赖必须指向本流水线里真实存在的步骤。
	for stepKey, deps := range needs {
		for _, dep := range deps {
			if !stepKeys[dep] {
				add("步骤 %q 依赖了不存在的步骤 %q", stepKey, dep)
			}
		}
	}

	if cycle := findCycle(stepKeys, needs); len(cycle) > 0 {
		add("步骤依赖存在环：%s", strings.Join(cycle, " → "))
	}

	if len(problems) > 0 {
		return &ValidationError{Problems: problems}
	}
	return nil
}

func checkNeeds(stepKey string, deps []string) error {
	if len(deps) > model.MaxSteps {
		return fmt.Errorf("步骤 %q 的依赖数超过上限", stepKey)
	}
	seen := make(map[string]bool, len(deps))
	for _, dep := range deps {
		if dep == stepKey {
			return fmt.Errorf("步骤 %q 不能依赖自己", stepKey)
		}
		if seen[dep] {
			return fmt.Errorf("步骤 %q 重复依赖了 %q", stepKey, dep)
		}
		seen[dep] = true
	}
	return nil
}

// findCycle 用 Kahn 算法判断是否有环，并在有环时给出一条可读的环路径。
// 只报「存在环」而不给路径，用户面对 50 个节点时根本找不到问题在哪。
func findCycle(stepKeys map[string]bool, needs map[string][]string) []string {
	indegree := make(map[string]int, len(stepKeys))
	dependents := make(map[string][]string, len(stepKeys))
	for key := range stepKeys {
		indegree[key] = 0
	}
	for stepKey, deps := range needs {
		for _, dep := range deps {
			if !stepKeys[dep] {
				continue
			}
			indegree[stepKey]++
			dependents[dep] = append(dependents[dep], stepKey)
		}
	}

	// 稳定顺序：测试失败信息与线上日志才不会每次不同。
	queue := make([]string, 0, len(stepKeys))
	for key := range stepKeys {
		if indegree[key] == 0 {
			queue = append(queue, key)
		}
	}
	sort.Strings(queue)

	visited := 0
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		visited++
		for _, next := range dependents[key] {
			indegree[next]--
			if indegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	if visited == len(stepKeys) {
		return nil
	}

	// 还有入度的节点都参与或指向环，从任一节点出发沿依赖回走即可找到闭环。
	remaining := make([]string, 0)
	for key, deg := range indegree {
		if deg > 0 {
			remaining = append(remaining, key)
		}
	}
	sort.Strings(remaining)
	if len(remaining) == 0 {
		return nil
	}

	start := remaining[0]
	path := []string{start}
	seen := map[string]bool{start: true}
	current := start
	for {
		next := ""
		// 沿 needs 往上游走：环上的任一节点一定能走回自己。
		for _, dep := range needs[current] {
			if !stepKeys[dep] {
				continue
			}
			next = dep
			break
		}
		if next == "" {
			break
		}
		if seen[next] {
			// 截出真正的环：从 next 第一次出现的位置到末尾。
			for i, key := range path {
				if key == next {
					return append(path[i:], next)
				}
			}
			return append(path, next)
		}
		seen[next] = true
		path = append(path, next)
		current = next
		if len(path) > len(stepKeys)+1 {
			break
		}
	}
	return append(path, start)
}

// TopoOrder 返回步骤的拓扑顺序；同一层内按阶段与书写顺序排列，
// 保证「同样的定义每次调度顺序一致」，日志与测试都可复现。
func TopoOrder(def model.Definition) []string {
	index := make(map[string]int)
	steps := make(map[string]model.Step)
	order := 0
	for _, stage := range def.Stages {
		for _, step := range stage.Steps {
			index[step.Key] = order
			steps[step.Key] = step
			order++
		}
	}

	indegree := make(map[string]int, len(steps))
	dependents := make(map[string][]string, len(steps))
	for key := range steps {
		indegree[key] = 0
	}
	for key, step := range steps {
		for _, dep := range step.Needs {
			if _, ok := steps[dep]; !ok {
				continue
			}
			indegree[key]++
			dependents[dep] = append(dependents[dep], key)
		}
	}

	ready := make([]string, 0, len(steps))
	for key, deg := range indegree {
		if deg == 0 {
			ready = append(ready, key)
		}
	}
	sort.Slice(ready, func(i, j int) bool { return index[ready[i]] < index[ready[j]] })

	out := make([]string, 0, len(steps))
	for len(ready) > 0 {
		key := ready[0]
		ready = ready[1:]
		out = append(out, key)
		for _, next := range dependents[key] {
			indegree[next]--
			if indegree[next] == 0 {
				ready = append(ready, next)
			}
		}
		sort.Slice(ready, func(i, j int) bool { return index[ready[i]] < index[ready[j]] })
	}
	return out
}

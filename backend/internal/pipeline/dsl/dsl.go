// Package dsl 解析流水线即代码文件（.ops-pipeline.yaml）。
//
// 设计目标：
//   - 贴近 Jenkinsfile 声明式流水线的阅读体验（stages / steps / uses / with / when / post）；
//   - 解析后编译为平台已有的 model.Definition，引擎与插件完全不需要感知 YAML；
//   - 同时提供 Render，把可视化编辑的定义还原成 YAML，供双 Tab 编辑器互转。
//
// 与 Jenkinsfile 的差异是有意为之：这里不执行任意 Groovy，只支持静态声明式子集，
// 所有能力最终都落到已有的 DAG 引擎语义上（依赖、并行、条件、重试、超时、审批）。
package dsl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

// DefaultPath 是服务仓库里默认的流水线文件路径。
const DefaultPath = ".ops-pipeline.yaml"

// 变量名规则与平台变量表一致，保证条件表达式里的 vars.KEY 无歧义。
var varPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// exprPattern 只接受两种受控插值：vars.KEY 与 steps.KEY.outputs.FIELD。
var exprPattern = regexp.MustCompile(`^\s*(vars\.[A-Za-z_][A-Za-z0-9_]*|steps\.[a-z0-9][a-z0-9_.-]*\.outputs\.[A-Za-z0-9_-]+)\s*$`)

// 字符串内嵌插值：${{ ... }}，与可视化表单里的整值替换共用同一套语义。
var inlinePattern = regexp.MustCompile(`\$\{\{\s*([^}]+?)\s*\}\}`)

// ParseError 汇总 YAML 解析/编译中的全部问题，一次返回给用户。
type ParseError struct {
	Problems []string
}

func (e *ParseError) Error() string {
	if len(e.Problems) == 0 {
		return "流水线 YAML 不合法"
	}
	return strings.Join(e.Problems, "；")
}

// Result 是解析后的结果：头信息（可选）+ 可执行定义。
type Result struct {
	Name        string
	Description string
	Definition  model.Definition
}

// ── YAML 文档结构 ────────────────────────────────────────────

type Document struct {
	Name        string            `yaml:"name,omitempty"`
	Description string            `yaml:"description,omitempty"`
	Options     Options           `yaml:"options,omitempty"`
	Variables   map[string]string `yaml:"variables,omitempty"`
	Stages      []StageDoc        `yaml:"stages"`
	Post        *PostDoc          `yaml:"post,omitempty"`
}

type Options struct {
	Timeout     Duration `yaml:"timeout,omitempty"`
	MaxParallel int      `yaml:"maxParallel,omitempty"`
}

type StageDoc struct {
	Key   string    `yaml:"key,omitempty"`
	Name  string    `yaml:"name,omitempty"`
	Steps []StepDoc `yaml:"steps"`
}

type StepDoc struct {
	Key             string         `yaml:"key,omitempty"`
	Name            string         `yaml:"name,omitempty"`
	Uses            string         `yaml:"uses,omitempty"`
	With            map[string]any `yaml:"with,omitempty"`
	Needs           []string       `yaml:"needs,omitempty"`
	When            string         `yaml:"when,omitempty"`
	Retries         int            `yaml:"retries,omitempty"`
	Timeout         Duration       `yaml:"timeout,omitempty"`
	ContinueOnError bool           `yaml:"continueOnError,omitempty"`
	Approval        bool           `yaml:"approval,omitempty"`
}

type PostDoc struct {
	Success []StepDoc `yaml:"success,omitempty"`
	Failure []StepDoc `yaml:"failure,omitempty"`
	Always  []StepDoc `yaml:"always,omitempty"`
}

// Duration 支持 "20m" / "1h30m" 这类时长写法，也兼容直接写秒数。
type Duration int

func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	if node.Tag == "!!int" {
		var seconds int
		if err := node.Decode(&seconds); err != nil {
			return err
		}
		if seconds < 0 {
			return fmt.Errorf("时长不能为负数")
		}
		*d = Duration(seconds)
		return nil
	}
	var text string
	if err := node.Decode(&text); err != nil {
		return fmt.Errorf("时长必须是 \"20m\" 或秒数")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		*d = 0
		return nil
	}
	parsed, err := time.ParseDuration(text)
	if err != nil {
		return fmt.Errorf("无法解析时长 %q（示例：30s、20m、1h）", text)
	}
	if parsed < 0 {
		return fmt.Errorf("时长不能为负数")
	}
	*d = Duration(int(parsed.Seconds()))
	return nil
}

// ── 解析 ────────────────────────────────────────────────────

// Parse 解析 YAML 并编译为 Definition。错误统一返回 *ParseError，
// 调用方可以把它映射成 422 并把 Problems 原样展示给用户。
func Parse(raw []byte) (*Result, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, &ParseError{Problems: []string{"YAML 内容为空"}}
	}
	var doc Document
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	// KnownFields 让拼错的字段（如 needs 写成 need）立刻报错，而不是被静默忽略。
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, &ParseError{Problems: []string{normalizeYAMLError(err)}}
	}

	problems := make([]string, 0, 4)
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	def := model.Definition{
		TimeoutSec:  int(doc.Options.Timeout),
		MaxParallel: doc.Options.MaxParallel,
	}
	if doc.Options.MaxParallel < 0 || doc.Options.MaxParallel > 32 {
		add("options.maxParallel 必须在 0（默认 %d）到 32 之间", model.DefaultParallel)
	}
	if def.TimeoutSec < 0 || def.TimeoutSec > 24*3600 {
		add("options.timeout 必须在 0（不限制）到 24h 之间")
	}

	if len(doc.Variables) > 0 {
		if len(doc.Variables) > 100 {
			add("variables 不能超过 100 个")
		}
		keys := make([]string, 0, len(doc.Variables))
		for key := range doc.Variables {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if !varPattern.MatchString(key) {
				add("变量名 %q 不合法（字母或下划线开头，只含字母数字下划线）", key)
				continue
			}
			if len(doc.Variables[key]) > 4096 {
				add("变量 %s 的值不能超过 4096 个字符", key)
			}
		}
		def.Variables = doc.Variables
	}

	if len(doc.Stages) == 0 {
		add("至少需要 stages")
	}
	if len(doc.Stages) > model.MaxStages {
		add("阶段数不能超过 %d", model.MaxStages)
	}

	stepKeys := make(map[string]bool)
	auto := &autoStep{next: 1, used: stepKeys}
	for si, stageDoc := range doc.Stages {
		key := strings.TrimSpace(stageDoc.Key)
		if key == "" {
			key = fmt.Sprintf("stage-%d", si+1)
		}
		name := strings.TrimSpace(stageDoc.Name)
		if name == "" {
			name = key
		}
		stage := model.Stage{Key: key, Name: name}
		if len(stageDoc.Steps) == 0 {
			add("阶段 %q 至少需要一个步骤", key)
		}
		for pi, stepDoc := range stageDoc.Steps {
			step, stepProblems := compileStep(stepDoc, fmt.Sprintf("阶段 %q 第 %d 个步骤", key, pi+1), auto)
			problems = append(problems, stepProblems...)
			stage.Steps = append(stage.Steps, step)
		}
		def.Stages = append(def.Stages, stage)
	}

	// post 编译成收尾阶段：等所有主步骤都是终态后再按条件执行。
	// needs 覆盖全部主步骤，避免 post 步骤按「无依赖」提前并行跑掉。
	if doc.Post != nil {
		mainKeys := make([]string, 0, len(stepKeys))
		for _, stage := range def.Stages {
			for _, step := range stage.Steps {
				mainKeys = append(mainKeys, step.Key)
			}
		}
		postStage := model.Stage{Key: "post", Name: "收尾"}
		appendPost := func(kind, condition string, docs []StepDoc) {
			for _, stepDoc := range docs {
				step, stepProblems := compileStep(stepDoc, fmt.Sprintf("post.%s 第 %d 个步骤", kind, len(postStage.Steps)+1), auto)
				problems = append(problems, stepProblems...)
				step.Needs = append([]string(nil), mainKeys...)
				step.Condition = condition
				postStage.Steps = append(postStage.Steps, step)
			}
		}
		appendPost("success", "success()", doc.Post.Success)
		appendPost("failure", "failure()", doc.Post.Failure)
		appendPost("always", "always()", doc.Post.Always)
		if len(postStage.Steps) > 0 {
			def.Stages = append(def.Stages, postStage)
		}
	}

	// 输入插值校验：引用的步骤必须存在，且必须是直接依赖（引擎运行时同规则）。
	allKeys := make(map[string]model.Step)
	for _, stage := range def.Stages {
		for _, step := range stage.Steps {
			allKeys[step.Key] = step
		}
	}
	for _, stage := range def.Stages {
		for _, step := range stage.Steps {
			checkInputExpressions(step, allKeys, add)
		}
	}

	if len(problems) > 0 {
		return nil, &ParseError{Problems: problems}
	}
	def.Version = 0
	return &Result{
		Name:        strings.TrimSpace(doc.Name),
		Description: strings.TrimSpace(doc.Description),
		Definition:  def,
	}, nil
}

type autoStep struct {
	next int
	used map[string]bool
}

func compileStep(doc StepDoc, label string, auto *autoStep) (model.Step, []string) {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	key := strings.TrimSpace(doc.Key)
	if key == "" {
		// 自动 key 避开用户已显式指定的 key，避免重名。
		for {
			key = fmt.Sprintf("step-%d", auto.next)
			auto.next++
			if !auto.used[key] {
				break
			}
		}
	}
	auto.used[key] = true

	name := strings.TrimSpace(doc.Name)
	if name == "" {
		name = key
	}
	plugin := strings.TrimSpace(doc.Uses)
	if plugin == "" && !doc.Approval {
		add("%s 缺少 uses（或设置 approval: true 作为纯审批节点）", label)
	}

	step := model.Step{
		Key:             key,
		Name:            name,
		Plugin:          plugin,
		Needs:           append([]string(nil), doc.Needs...),
		Condition:       strings.TrimSpace(doc.When),
		Retries:         doc.Retries,
		TimeoutSec:      int(doc.Timeout),
		ContinueOnError: doc.ContinueOnError,
		Approval:        doc.Approval,
	}
	if len(doc.With) > 0 {
		// 经过一次 JSON 往返：把 YAML 解码出来的 int 统一成 float64，
		// 与 HTTP JSON 请求解出的 input 形态一致，插件里的类型断言不会两边不一样。
		raw, err := json.Marshal(doc.With)
		if err != nil {
			add("%s 的 with 无法序列化：%v", label, err)
		} else {
			var normalized map[string]any
			if err := json.Unmarshal(raw, &normalized); err != nil {
				add("%s 的 with 无法解析：%v", label, err)
			} else {
				step.Input = normalized
			}
		}
	}
	return step, problems
}

func checkInputExpressions(step model.Step, all map[string]model.Step, add func(string, ...any)) {
	needs := make(map[string]bool, len(step.Needs))
	for _, dep := range step.Needs {
		needs[dep] = true
	}
	var walk func(value any)
	walk = func(value any) {
		switch typed := value.(type) {
		case string:
			for _, match := range inlinePattern.FindAllStringSubmatch(typed, -1) {
				expr := strings.TrimSpace(match[1])
				if !exprPattern.MatchString(expr) {
					add("步骤 %q 的输入包含不支持的插值表达式 %q（只支持 vars.KEY 与 steps.KEY.outputs.FIELD）", step.Key, expr)
					continue
				}
				if strings.HasPrefix(expr, "steps.") {
					parts := strings.Split(expr, ".")
					if len(parts) >= 4 && parts[2] == "outputs" {
						dep := parts[1]
						if _, ok := all[dep]; !ok {
							add("步骤 %q 的输入引用了不存在的步骤 %q", step.Key, dep)
						} else if !needs[dep] {
							add("步骤 %q 的输入引用了步骤 %q 的输出，但 %q 不在 needs 里", step.Key, dep, dep)
						}
					}
				}
			}
		case map[string]any:
			for _, child := range typed {
				walk(child)
			}
		case []any:
			for _, child := range typed {
				walk(child)
			}
		}
	}
	walk(step.Input)
}

// normalizeYAMLError 把 yaml.v3 多行错误压成可读文本，保留行号。
func normalizeYAMLError(err error) string {
	text := strings.TrimSpace(err.Error())
	text = strings.TrimPrefix(text, "yaml: ")
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "-"))
		line = strings.TrimPrefix(line, "yaml: ")
		if line != "" {
			out = append(out, line)
		}
	}
	return "YAML 解析失败：" + strings.Join(out, "；")
}

// ── 渲染（Definition → YAML）────────────────────────────────

type renderDocument struct {
	Options   *renderOptions    `yaml:"options,omitempty"`
	Variables map[string]string `yaml:"variables,omitempty"`
	Stages    []renderStage     `yaml:"stages"`
	Post      *renderPost       `yaml:"post,omitempty"`
}

type renderOptions struct {
	Timeout     string `yaml:"timeout,omitempty"`
	MaxParallel int    `yaml:"maxParallel,omitempty"`
}

type renderStage struct {
	Key   string       `yaml:"key,omitempty"`
	Name  string       `yaml:"name,omitempty"`
	Steps []renderStep `yaml:"steps"`
}

type renderStep struct {
	Key             string         `yaml:"key,omitempty"`
	Name            string         `yaml:"name,omitempty"`
	Uses            string         `yaml:"uses,omitempty"`
	With            map[string]any `yaml:"with,omitempty"`
	Needs           []string       `yaml:"needs,omitempty"`
	When            string         `yaml:"when,omitempty"`
	Retries         int            `yaml:"retries,omitempty"`
	Timeout         string         `yaml:"timeout,omitempty"`
	ContinueOnError bool           `yaml:"continueOnError,omitempty"`
	Approval        bool           `yaml:"approval,omitempty"`
}

type renderPost struct {
	Success []renderStep `yaml:"success,omitempty"`
	Failure []renderStep `yaml:"failure,omitempty"`
	Always  []renderStep `yaml:"always,omitempty"`
}

// Render 把 Definition 转成规范 YAML。输出不包含 name/description（由平台头信息保存），
// 保证 YAML 编辑器与可视化编辑器在同一份定义上可以稳定往返。
func Render(def model.Definition) (string, error) {
	doc := renderDocument{}
	if def.TimeoutSec > 0 || def.MaxParallel > 0 {
		doc.Options = &renderOptions{MaxParallel: def.MaxParallel}
		if def.TimeoutSec > 0 {
			doc.Options.Timeout = formatDuration(def.TimeoutSec)
		}
	}
	if len(def.Variables) > 0 {
		doc.Variables = def.Variables
	}

	// 识别编译出来的 post 收尾阶段，还原成 post 块，避免 Render→Parse 多出一层 stage。
	postStageIndex := -1
	var postBlock *renderPost
	if len(def.Stages) > 0 {
		last := def.Stages[len(def.Stages)-1]
		if last.Key == "post" {
			mainKeys := make(map[string]bool)
			for _, stage := range def.Stages[:len(def.Stages)-1] {
				for _, step := range stage.Steps {
					mainKeys[step.Key] = true
				}
			}
			allMainDeps := true
			for _, step := range last.Steps {
				if len(step.Needs) != len(mainKeys) {
					allMainDeps = false
					break
				}
				for _, dep := range step.Needs {
					if !mainKeys[dep] {
						allMainDeps = false
						break
					}
				}
			}
			if allMainDeps && len(last.Steps) > 0 {
				block := &renderPost{}
				ok := true
				for _, step := range last.Steps {
					rendered := renderStepOf(step)
					rendered.Needs = nil
					switch strings.TrimSpace(step.Condition) {
					case "", "success()":
						rendered.When = ""
						block.Success = append(block.Success, rendered)
					case "failure()":
						rendered.When = ""
						block.Failure = append(block.Failure, rendered)
					case "always()":
						rendered.When = ""
						block.Always = append(block.Always, rendered)
					default:
						ok = false
					}
					if !ok {
						break
					}
				}
				if ok {
					postStageIndex = len(def.Stages) - 1
					postBlock = block
				}
			}
		}
	}

	for index, stage := range def.Stages {
		if index == postStageIndex {
			continue
		}
		rs := renderStage{Key: stage.Key, Name: stage.Name}
		for _, step := range stage.Steps {
			rs.Steps = append(rs.Steps, renderStepOf(step))
		}
		doc.Stages = append(doc.Stages, rs)
	}
	doc.Post = postBlock

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func renderStepOf(step model.Step) renderStep {
	out := renderStep{
		Key:             step.Key,
		Name:            step.Name,
		Uses:            step.Plugin,
		Needs:           append([]string(nil), step.Needs...),
		When:            step.Condition,
		Retries:         step.Retries,
		ContinueOnError: step.ContinueOnError,
		Approval:        step.Approval,
	}
	if step.TimeoutSec > 0 {
		out.Timeout = formatDuration(step.TimeoutSec)
	}
	if len(step.Input) > 0 {
		out.With = renderInput(step.Input)
	}
	return out
}

// renderInput 把内部的引用形态还原成 YAML 里的 ${{ }} 写法。
func renderInput(input map[string]any) map[string]any {
	out := make(map[string]any, len(input))
	for key, value := range input {
		out[key] = renderValue(value)
	}
	return out
}

func renderValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		if len(typed) == 1 {
			if path, ok := typed["$output"].(string); ok {
				if split := strings.LastIndexByte(path, '.'); split > 0 {
					return "${{ steps." + path[:split] + ".outputs." + path[split+1:] + " }}"
				}
			}
			if name, ok := typed["$var"].(string); ok {
				return "${{ vars." + name + " }}"
			}
		}
		clean := make(map[string]any, len(typed))
		for k, v := range typed {
			clean[k] = renderValue(v)
		}
		return clean
	case []any:
		clean := make([]any, len(typed))
		for i, v := range typed {
			clean[i] = renderValue(v)
		}
		return clean
	}
	return value
}

func formatDuration(seconds int) string {
	if seconds <= 0 {
		return ""
	}
	if seconds%3600 == 0 {
		return fmt.Sprintf("%dh", seconds/3600)
	}
	if seconds%60 == 0 {
		return fmt.Sprintf("%dm", seconds/60)
	}
	return fmt.Sprintf("%ds", seconds)
}

// Interpolate 替换字符串里的 ${{ ... }} 表达式。resolve 收到的是表达式内部文本
// （已 trim）与原文匹配；返回替换值。字符串内嵌插值只支持标量结果，复杂对象会转成 JSON。
func Interpolate(text string, resolve func(expr string) (any, error)) (string, error) {
	if !strings.Contains(text, "${{") {
		return text, nil
	}
	var firstErr error
	result := inlinePattern.ReplaceAllStringFunc(text, func(match string) string {
		if firstErr != nil {
			return match
		}
		sub := inlinePattern.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		expr := strings.TrimSpace(sub[1])
		if !exprPattern.MatchString(expr) {
			firstErr = fmt.Errorf("不支持的插值表达式 %q（只支持 vars.KEY 与 steps.KEY.outputs.FIELD）", expr)
			return match
		}
		value, err := resolve(expr)
		if err != nil {
			firstErr = err
			return match
		}
		return stringify(value)
	})
	if firstErr != nil {
		return "", firstErr
	}
	return result, nil
}

func stringify(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case fmt.Stringer:
		return typed.String()
	case int, int64, float64, bool:
		return fmt.Sprint(typed)
	case nil:
		return ""
	default:
		raw, err := json.Marshal(typed)
		if err != nil {
			return fmt.Sprint(typed)
		}
		return string(raw)
	}
}

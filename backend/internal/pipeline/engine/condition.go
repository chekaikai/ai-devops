package engine

import (
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/pipeline/model"
)

// 条件表达式解决的是「同一条流水线在不同场景下走不同分支」：
//
//	success()                       默认：上游成功才执行
//	failure()                       只在上游失败时执行（告警 / 清理 / 回滚节点）
//	always()                        无论上游结果都执行
//	canceled()                      上游被取消时执行
//	vars.env == "prod"              按变量分支
//	vars.env != "prod" && success()  组合条件
//
// 刻意不引入完整的表达式引擎：可用语法越少，误配置和注入面越小。
// 需要更复杂的判断时，应该把逻辑放进插件，而不是把 DSL 做成半门语言。
type ConditionContext struct {
	Vars map[string]string
	// Deps 是当前步骤所有前置依赖的状态。空表示没有依赖。
	Deps []model.Status
}

// EvalCondition 求值条件表达式。空串等价 success()。
func EvalCondition(expr string, ctx ConditionContext) (bool, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return allDepsSucceeded(ctx.Deps), nil
	}
	p := &condParser{src: []rune(expr), ctx: ctx}
	value, err := p.parseOr()
	if err != nil {
		return false, err
	}
	p.skipSpace()
	if p.pos != len(p.src) {
		return false, fmt.Errorf("条件表达式在 %q 处有多余内容", string(p.src[p.pos:]))
	}
	return value, nil
}

// ValidateCondition 只做语法与函数名校验，不关心运行时的依赖状态。
func ValidateCondition(expr string) error {
	if strings.TrimSpace(expr) == "" {
		return nil
	}
	_, err := EvalCondition(expr, ConditionContext{
		Vars: map[string]string{},
		Deps: []model.Status{model.StatusSuccess},
	})
	return err
}

type condParser struct {
	src []rune
	pos int
	ctx ConditionContext
}

func (p *condParser) skipSpace() {
	for p.pos < len(p.src) && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t' || p.src[p.pos] == '\n') {
		p.pos++
	}
}

func (p *condParser) parseOr() (bool, error) {
	left, err := p.parseAnd()
	if err != nil {
		return false, err
	}
	for {
		p.skipSpace()
		if !p.consume("||") {
			return left, nil
		}
		right, err := p.parseAnd()
		if err != nil {
			return false, err
		}
		// 不做短路：右侧的语法错误必须在配置校验阶段就暴露，
		// 而不是等到某个分支真正走到才报错。
		left = left || right
	}
}

func (p *condParser) parseAnd() (bool, error) {
	left, err := p.parseUnary()
	if err != nil {
		return false, err
	}
	for {
		p.skipSpace()
		if !p.consume("&&") {
			return left, nil
		}
		right, err := p.parseUnary()
		if err != nil {
			return false, err
		}
		left = left && right
	}
}

func (p *condParser) parseUnary() (bool, error) {
	p.skipSpace()
	if p.consume("!") {
		v, err := p.parseUnary()
		return !v, err
	}
	if p.consume("(") {
		v, err := p.parseOr()
		if err != nil {
			return false, err
		}
		p.skipSpace()
		if !p.consume(")") {
			return false, fmt.Errorf("条件表达式缺少右括号")
		}
		return v, nil
	}
	return p.parsePrimary()
}

func (p *condParser) parsePrimary() (bool, error) {
	name := p.readIdent()
	if name == "" {
		return false, fmt.Errorf("条件表达式在 %q 处缺少函数或变量", string(p.src[p.pos:]))
	}

	p.skipSpace()
	// 函数形式：always() / success() / failure() / canceled()
	if p.pos < len(p.src) && p.src[p.pos] == '(' {
		p.pos++
		p.skipSpace()
		if !p.consume(")") {
			return false, fmt.Errorf("函数 %s() 不接受参数", name)
		}
		switch name {
		case "always":
			return true, nil
		case "success":
			return allDepsSucceeded(p.ctx.Deps), nil
		case "failure":
			return anyDepIn(p.ctx.Deps, model.StatusFailed, model.StatusTimeout, model.StatusCanceled), nil
		case "canceled":
			return anyDepIn(p.ctx.Deps, model.StatusCanceled), nil
		}
		return false, fmt.Errorf("未知的条件函数 %s()", name)
	}

	// 变量比较：vars.KEY == "value" / vars.KEY != "value"
	key, ok := strings.CutPrefix(name, "vars.")
	if !ok || key == "" {
		return false, fmt.Errorf("未知的条件标识符 %q（只支持 always()/success()/failure()/canceled() 与 vars.KEY）", name)
	}
	p.skipSpace()
	op := ""
	switch {
	case p.consume("=="):
		op = "=="
	case p.consume("!="):
		op = "!="
	default:
		return false, fmt.Errorf("变量 %s 后缺少 == 或 !=", name)
	}
	p.skipSpace()
	value, err := p.readString()
	if err != nil {
		return false, err
	}
	actual := p.ctx.Vars[key]
	if op == "==" {
		return actual == value, nil
	}
	return actual != value, nil
}

// readIdent 读取 [A-Za-z0-9_.-]+。变量名允许 - 是为了兼容已有的环境命名。
func (p *condParser) readIdent() string {
	start := p.pos
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' ||
			ch == '_' || ch == '.' || ch == '-' {
			p.pos++
			continue
		}
		break
	}
	return string(p.src[start:p.pos])
}

func (p *condParser) readString() (string, error) {
	if p.pos >= len(p.src) || (p.src[p.pos] != '\'' && p.src[p.pos] != '"') {
		return "", fmt.Errorf("条件表达式的变量值必须用引号包裹")
	}
	quote := p.src[p.pos]
	p.pos++
	var b strings.Builder
	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		p.pos++
		if ch == '\\' && p.pos < len(p.src) {
			b.WriteRune(p.src[p.pos])
			p.pos++
			continue
		}
		if ch == quote {
			return b.String(), nil
		}
		b.WriteRune(ch)
	}
	return "", fmt.Errorf("条件表达式的字符串未闭合")
}

func (p *condParser) consume(token string) bool {
	runes := []rune(token)
	if p.pos+len(runes) > len(p.src) {
		return false
	}
	for i, r := range runes {
		if p.src[p.pos+i] != r {
			return false
		}
	}
	p.pos += len(runes)
	return true
}

// allDepsSucceeded 要求所有依赖都成功。
//
// skipped 不算成功：上游因为条件不成立被跳过时，下游默认也应跳过，
// 否则「只在 prod 执行」的分支会在 dev 环境继续往下跑。
// 确实需要继续的分支可以显式写 always()。
func allDepsSucceeded(deps []model.Status) bool {
	for _, s := range deps {
		if s != model.StatusSuccess {
			return false
		}
	}
	return true
}

func anyDepIn(deps []model.Status, want ...model.Status) bool {
	for _, s := range deps {
		for _, w := range want {
			if s == w {
				return true
			}
		}
	}
	return false
}

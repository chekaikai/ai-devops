// Package plugins 定义流水线步骤的扩展点。
//
// 插件只负责「做一件事」：给定输入，执行，返回输出。
// 它不知道自己是第几个步骤、也不知道整条流水线的状态——
// 那些都由 engine 负责。边界清晰带来的好处是插件可以单独测试，
// 也可以在第三阶段接入 GitLab / SonarQube / Kaniko 而不改引擎。
package plugins

import "context"

// Plugin 是所有步骤插件的实现契约。
//
// input 里除步骤自己声明的字段外，引擎还会注入几个保留键：
//
//	vars          map[string]string  本次执行的变量（密钥已解密）
//	executionId   string             执行 ID，便于插件写外部系统时带上追踪信息
//	stepKey       string             步骤 key
//
// 插件返回的 output 会原样存入 step_executions.output_json；
// 其中保留键 artifacts（[]Artifact）会被引擎转成制品记录，
// logs（[]string 或 string）会被引擎当作日志事件补发。
type Plugin interface {
	Name() string
	Version() string
	Execute(ctx context.Context, input map[string]interface{}) (map[string]interface{}, error)
}

// Streaming 是可选的流式日志接口。
//
// 存成可选接口而不是塞进 Plugin：大部分插件没有长输出，
// 强制实现一个空的 log 回调只会让每个插件都多一行噪音。
type Streaming interface {
	ExecuteStream(ctx context.Context, input map[string]interface{}, log func(line string)) (map[string]interface{}, error)
}

// Metadata 是插件在列表接口里展示的信息。
type Metadata struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	Category    string `json:"category"`
}

// 输出保留键。
const (
	OutputLogs      = "logs"
	OutputArtifacts = "artifacts"
)

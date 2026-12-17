package releases

import (
	"sort"
	"strings"
	"sync"
)

// Toolchain 描述「某一种语言怎么编」。
//
// 这张表由「构建工具链」页面维护、存在数据库里，不再写死在代码里：
// 同一个环境里 Java 8 和 Java 17、Node 16 和 Node 20 往往同时存在，
// 版本只能由管理员按项目调整，不能靠改代码重新发版。
type Toolchain struct {
	ID string
	// Language 是唯一标识，同时写进 services.runtime，用于服务选语言。
	Language string
	// Label 给人看的名字，进脚本注释与界面下拉。
	Label string
	// Container 是该语言在 Pod agent 里的编译容器名。
	Container string
	// Image 是编译容器镜像。存完整引用（可含仓库地址），空表示这套语言不做编译。
	Image string
	// CompileCmds 是在编译容器里按顺序执行的命令。
	CompileCmds []string
	// ArtifactCheck 是编译后检查产物的命令，写进脚本方便失败时定位。
	ArtifactCheck string
	// BaseImage 是 Dockerfile 的 BASE_IMAGE 兜底，随语言版本一起调整。
	BaseImage string
	// CacheImage 是 Kaniko 缓存层镜像，留空则不启用缓存。
	CacheImage string
	// BuildNote 是这种语言的分工说明，进脚本头部注释。
	BuildNote string
	// Sort 决定界面与脚本里的顺序。
	Sort int
	// Enabled 为 false 时不参与新服务的语言选择，但存量服务仍可解析。
	Enabled bool
}

var (
	toolchainMu     sync.RWMutex
	toolchainByLang = map[string]Toolchain{}
	toolchainSorted []Toolchain
)

// SetToolchains 用数据库里的配置整体替换内存注册表。
//
// 启动时调用一次，之后每次在界面上增删改都重新调用：
// 读多写少，用整表替换避免逐条增量维护导致状态不一致。
func SetToolchains(list []Toolchain) {
	byLang := make(map[string]Toolchain, len(list))
	sorted := make([]Toolchain, 0, len(list))
	for _, tc := range list {
		key := strings.ToLower(strings.TrimSpace(tc.Language))
		if key == "" || strings.TrimSpace(tc.Image) == "" {
			continue
		}
		tc.Language = key
		if strings.TrimSpace(tc.Container) == "" {
			tc.Container = key
		}
		byLang[key] = tc
		if tc.Enabled {
			sorted = append(sorted, tc)
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Sort != sorted[j].Sort {
			return sorted[i].Sort < sorted[j].Sort
		}
		return sorted[i].Language < sorted[j].Language
	})

	toolchainMu.Lock()
	toolchainByLang = byLang
	toolchainSorted = sorted
	toolchainMu.Unlock()
}

// Toolchains 返回启用中的工具链，顺序即界面下拉顺序。
func Toolchains() []Toolchain {
	toolchainMu.RLock()
	defer toolchainMu.RUnlock()
	out := make([]Toolchain, len(toolchainSorted))
	copy(out, toolchainSorted)
	return out
}

// ToolchainFor 按语言取工具链，语言可以是别名（maven → java）。
func ToolchainFor(language string) (Toolchain, bool) {
	key := NormalizeLanguage(language)
	toolchainMu.RLock()
	defer toolchainMu.RUnlock()
	tc, ok := toolchainByLang[key]
	return tc, ok
}

// languageAliases 把用户的各种写法收敛到注册表里的语言标识。
// 注册表里的自定义语言优先于别名，管理员可以新增 java8 这类独立条目。
var languageAliases = map[string]string{
	"maven": "java", "spring": "java", "springboot": "java", "jdk": "java",
	"nodejs": "node", "npm": "node", "vue": "node", "react": "node", "frontend": "node", "web": "node",
	"py": "python", "django": "python", "flask": "python", "fastapi": "python",
	"golang": "go",
	"make":   "other", "makefile": "other",
}

// NormalizeLanguage 把用户填的各种写法收敛成注册表里的语言标识。
// 空值优先取 java：存量服务都是 Java，保持旧行为不变。
func NormalizeLanguage(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return defaultLanguage()
	}

	toolchainMu.RLock()
	_, exact := toolchainByLang[s]
	toolchainMu.RUnlock()
	if exact {
		return s
	}

	if canonical, ok := languageAliases[s]; ok {
		return canonical
	}
	return "other"
}

// ValidLanguage 判断语言是否可用：要么是已注册的语言，要么是能落到已注册语言的别名。
func ValidLanguage(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return true // 空 = 取默认值
	}
	if _, ok := ToolchainFor(s); ok {
		return true
	}
	canonical, ok := languageAliases[s]
	if !ok {
		return false
	}
	_, ok = ToolchainFor(canonical)
	return ok
}

// defaultLanguage 返回注册表里排在第一位的语言，空配置时兜底为 other。
func defaultLanguage() string {
	toolchainMu.RLock()
	defer toolchainMu.RUnlock()
	if len(toolchainSorted) > 0 {
		return toolchainSorted[0].Language
	}
	return "other"
}

// toolchainFor 按语言取工具链；取不到时返回零值，调用方据此跳过编译。
func toolchainFor(language string) Toolchain {
	if tc, ok := ToolchainFor(language); ok {
		return tc
	}
	return Toolchain{Language: NormalizeLanguage(language)}
}

// WithOverrides 应用服务级的构建覆盖。
//
// 粒度到服务是因为版本差异来自项目本身：同一个 Java 语言，A 服务用 8、B 服务用 17，
// 只改全局默认解决不了。留空的字段继续用工具链默认值。
func (t Toolchain) WithOverrides(image string, commands []string, baseImage string) Toolchain {
	if v := strings.TrimSpace(image); v != "" {
		t.Image = v
	}
	if len(commands) > 0 {
		t.CompileCmds = commands
	}
	if v := strings.TrimSpace(baseImage); v != "" {
		t.BaseImage = v
	}
	return t
}

// SplitCommands 把界面上的「每行一条命令」拆成命令列表，空行忽略。
//
// 命令落库时按行存：平台内构建会把它们用 && 串起来交给 sh -c，
// 所以每行必须是能独立执行的单行命令（条件分支请写成 xxx; then ...; fi 的单行形式）。
func SplitCommands(raw string) []string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	out := make([]string, 0, 4)
	for _, line := range strings.Split(raw, "\n") {
		if v := strings.TrimSpace(line); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// CompileCommands 返回平台内构建（Kaniko Job 的 compile initContainer）要执行的命令。
//
// 为什么统一从这里出：Jenkinsfile 预览和平台内构建必须说同一件事。以前两处各写一份
// 命令，改了 npm 的兜底逻辑却只改了一边，用户看到的脚本和实际跑的就对不上了。
func CompileCommands(language string) []string {
	tc := toolchainFor(language)
	out := make([]string, len(tc.CompileCmds))
	copy(out, tc.CompileCmds)
	return out
}

// BaseImageFor 返回该语言的 BASE_IMAGE 兜底值。
func BaseImageFor(language string) string {
	return toolchainFor(language).BaseImage
}

// CacheImageFor 返回该语言的 Kaniko 缓存层镜像。
func CacheImageFor(language string) string {
	return toolchainFor(language).CacheImage
}

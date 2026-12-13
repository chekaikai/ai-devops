package releases

import "strings"

// toolchain 描述「某一种语言在这次发布里怎么编」。
//
// 为什么按语言分模板：Java 用 Maven、Node 用 npm、Go 用 go build、Python 用 pip，
// 四者的编译容器、编译命令、产物位置、运行镜像基础镜像全都不一样。硬塞进同一个
// Pod agent 模板里，最后只能写成一堆 if/else；不如让服务显式声明语言，
// 每种语言输出一份通用、可复制、贴进 Jenkins 就能跑的 Jenkinsfile。
//
// 语言存在 services.runtime 列（复用，不新增列）：它原本就是「服务用什么跑」，
// 现在同时决定「用什么编」。服务构建配置弹窗里叫「语言」。
type toolchain struct {
	// Language 归一化后的标识，用于校验与展示判断。
	Language string
	// Label 给人看的名字，进脚本注释与界面下拉。
	Label string
	// Container 是该语言在 Pod agent 里的编译容器名。
	Container string
	// Image 是编译容器镜像，相对 ciRegistry()（即 <harbor>/demo），不含仓库地址。
	Image string
	// CompileCmds 是在编译容器里按顺序执行的命令。
	CompileCmds []string
	// ArtifactCheck 是编译后检查产物的命令，写进脚本方便失败时定位。
	ArtifactCheck string
	// BaseImage 是 Dockerfile 的 BASE_IMAGE 兜底，同样相对 ciRegistry()。
	// 内网构建机没有外网，不兜这个底就会去拉公网基础镜像直到超时。
	BaseImage string
	// BuildNote 是这种语言的分工说明，进脚本头部注释。
	BuildNote string
}

// toolchains 是支持的语言清单，顺序即界面下拉顺序。
//
// 镜像全部放在 Harbor 的 demo 项目下、以 ci- 开头，构成一套自洽的工具链：
// 同一台内网 Harbor、同一套命名，换语言只换容器与命令，不换构建机制。
var toolchains = []toolchain{
	{
		Language:      "java",
		Label:         "Java (Maven)",
		Container:     "maven",
		Image:         "ci-maven:3.9-temurin-17",
		BaseImage:     "ci-jre:17",
		CompileCmds:   []string{"mvn -B -ntp clean package -DskipTests"},
		BuildNote:     "Maven 编译打包，产物 jar 留在 workspace；运行镜像基于 ci-jre。",
		ArtifactCheck: "ls -lh */target/*.jar 2>/dev/null || ls -lh target/*.jar 2>/dev/null || true",
	},
	{
		Language:  "node",
		Label:     "Node (npm)",
		Container: "node",
		Image:     "ci-node:20",
		BaseImage: "ci-nginx:1.27",
		// 两条兜底都是为了把失败说清楚，而不是把 npm 的原始报错甩给用户：
		// 1) 根目录没有 package.json —— 多半是语言选错了（Maven/Go 仓库当成了前端），
		//    npm 这时只会回一句 EUSAGE，看不出真正原因；
		// 2) 没有 lockfile —— 不少仓库不提交 package-lock.json，硬跑 npm ci 直接退出，
		//    有 lockfile 才用 npm ci（可复现），否则退回 npm install。
		CompileCmds: []string{
			`if [ ! -f package.json ]; then echo "!! 仓库根目录没有 package.json：语言可能选错（Maven/Go 仓库请选对应语言），或前端在子目录"; exit 1; fi`,
			`if [ -f package-lock.json ] || [ -f npm-shrinkwrap.json ]; then npm ci --no-audit --no-fund; else echo "!! 未提交 package-lock.json，改用 npm install（依赖版本不可复现）"; npm install --no-audit --no-fund; fi`,
			// 构建脚本不一定叫 build：RuoYi 系列的前端只有 build:prod / build:stage，
			// 直接写死 npm run build 会以 "Missing script: build" 收场。
			// 这里先试标准名，失败再退到 build:prod（不丢弃第一段错误，方便对照）。
			`if npm run build; then :; else echo "!! package.json 里没有 build 脚本，改用 build:prod"; npm run build:prod; fi`,
		},
		BuildNote:     "npm 安装依赖并构建，产物 dist 留在 workspace；运行镜像基于 ci-nginx（静态文件服务）。",
		ArtifactCheck: "ls -lh dist 2>/dev/null || true",
	},
	{
		Language:      "python",
		Label:         "Python (pip)",
		Container:     "python",
		Image:         "ci-python:3.12",
		BaseImage:     "ci-python:3.12",
		CompileCmds:   []string{"pip install --no-cache-dir -r requirements.txt"},
		BuildNote:     "pip 安装依赖并做字节码预编译；运行镜像基于同一套 ci-python，保证依赖版本一致。",
		ArtifactCheck: "python -m compileall -q . > /dev/null && echo 'bytecode ok'",
	},
	{
		Language:      "go",
		Label:         "Go (go build)",
		Container:     "go",
		Image:         "ci-golang:1.23",
		BaseImage:     "ci-alpine:3.20",
		CompileCmds:   []string{"go build -trimpath -o bin/app ./..."},
		BuildNote:     "go build 输出静态二进制到 bin/app；运行镜像基于 ci-alpine，只装二进制。",
		ArtifactCheck: "ls -lh bin 2>/dev/null || true",
	},
	{
		Language:      "other",
		Label:         "其他 (Makefile)",
		Container:     "build",
		Image:         "ci-build-tools:1",
		BaseImage:     "ci-alpine:3.20",
		CompileCmds:   []string{"make build"},
		BuildNote:     "通用构建镜像，按仓库 Makefile 执行 make build；Dockerfile 自行决定产物形态。",
		ArtifactCheck: "ls -lh 2>/dev/null | head -20",
	},
}

// NormalizeLanguage 把用户填的各种写法收敛成 toolchain.Language。
// 空值按 java 处理：存量服务都是 Java，保持旧行为不变。
func NormalizeLanguage(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "java", "maven", "spring", "springboot", "jdk", "":
		return "java"
	case "node", "nodejs", "npm", "vue", "react", "frontend", "web":
		return "node"
	case "python", "py", "django", "flask", "fastapi":
		return "python"
	case "go", "golang":
		return "go"
	default:
		return "other"
	}
}

// ValidLanguage 判断语言是否在支持清单里（含各种别名写法）。
func ValidLanguage(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return true // 空 = 取默认值
	}
	switch s {
	case "java", "maven", "spring", "springboot", "jdk",
		"node", "nodejs", "npm", "vue", "react", "frontend", "web",
		"python", "py", "django", "flask", "fastapi",
		"go", "golang", "other", "make", "makefile":
		return true
	}
	return false
}

// toolchainFor 按语言取工具链。未知语言落到 other，不静默当 Java：
// 把 Python 项目按 Maven 编，报错信息会指向完全无关的地方。
func toolchainFor(language string) toolchain {
	key := NormalizeLanguage(language)
	for _, tc := range toolchains {
		if tc.Language == key {
			return tc
		}
	}
	return toolchains[len(toolchains)-1]
}

// CompileCommands 返回平台内构建（Kaniko Job 的 compile initContainer）要执行的命令。
//
// 为什么要导出：Jenkinsfile 预览和平台内构建必须说同一件事。以前两处各写一份
// 命令，改了 npm 的兜底逻辑却只改了一边，用户看到的脚本和实际跑的就对不上了。
//
// Java 的 ci-settings 判断写进 shell：有没有 .mvn/ci-settings.xml 要 clone 之后才知道，
// 生成命令时还看不见仓库内容。
func CompileCommands(language string) []string {
	tc := toolchainFor(language)
	if tc.Language == "java" {
		return []string{
			`if [ -f .mvn/ci-settings.xml ]; then ` +
				`mvn -B -ntp -s .mvn/ci-settings.xml clean package -DskipTests; ` +
				`else mvn -B -ntp clean package -DskipTests; fi`,
		}
	}
	return tc.CompileCmds
}

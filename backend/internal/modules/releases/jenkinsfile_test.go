package releases

import (
	"strings"
	"testing"
)

func TestScriptK8sMatchesStages(t *testing.T) {
	script := Script(ScriptInput{
		ServiceKey:  "order-api",
		ServiceName: "订单服务",
		Runtime:     "java",
		Env:         "prod",
		TargetType:  "k8s",
		Version:     "v1.4.2",
		Image:       "harbor.pcxx.internal/order-api:v1.4.2",
		Namespace:   "prod",
		Deployment:  "order-api",
		RepoURL:     "https://gitee.com/acme/order-api.git",
		DryRun:      true,
		BuildArgs:   map[string]string{"BASE_IMAGE": "harbor.pcxx.internal/library/jre:17"},
	})

	for _, want := range []string{
		// Pod agent：四个容器共用一个 workspace，工具链镜像全部来自 Harbor。
		"kubernetes {",
		"defaultContainer 'jnlp'",
		"image: ${ciRegistry()}/ci-jnlp:latest",
		"image: ${ciRegistry()}/ci-maven:3.9-temurin-17",
		"image: ${ciRegistry()}/ci-kaniko:v1.23.2-debug",
		"image: ${ciRegistry()}/ci-kubectl:1.27.4",
		// 编译、打包、部署各在各的容器里，不能混用。
		"container('maven')",
		"container('kaniko')",
		"container('kubectl')",
		"mvn -B -ntp -s .mvn/ci-settings.xml clean package -DskipTests",
		"/kaniko/executor",
		"--destination=$IMAGE",
		"--build-arg=BASE_IMAGE='harbor.pcxx.internal/library/jre:17'",
		// 凭据从 Jenkins 注入，脚本里不出现明文。
		"withCredentials([usernamePassword(",
		"withKubeConfig(credentialsId: \"${env.K8S_CREDENTIALS}\")",
		// 参数化：分支与版本可在 Jenkins 里选。
		"parameters {",
		"gitParameter(",
		"name: 'VERSION',",
		// 5 个 stage 与平台发布单的步骤一一对应。
		"stage('制品校验')",
		"stage('构建镜像')",
		"stage('更新 K8s 工作负载')",
		"stage('等待滚动就绪')",
		"stage('服务健康检查')",
		"kubectl -n \"$NAMESPACE\" set image deployment/\"$WORKLOAD\" \"$CONTAINER=$IMAGE\"",
		"cleanWs()",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("K8s 脚本缺少 %q\n---\n%s", want, script)
		}
	}

	// 镜像地址要从服务配置里推导出来，而不是留给用户手填。
	if !envIs(script, "HARBOR_HOST", "'harbor.pcxx.internal'") || !envIs(script, "IMAGE_NAME", "'order-api'") {
		t.Errorf("镜像地址未按服务配置拆分\n%s", script)
	}

	// Pod 里没有 docker daemon：出现 docker build 说明脚本回退到了跑不通的旧形态。
	if strings.Contains(script, "docker build") || strings.Contains(script, "docker push") {
		t.Errorf("Pod agent 里不能调用 docker，应改用 kaniko\n%s", script)
	}
	// slackSend 需要额外插件，没装时会让一次成功的构建在 post 阶段变红。
	if strings.Contains(script, "slackSend") {
		t.Errorf("post 阶段不要用需要额外插件的 step\n%s", script)
	}
	if n := strings.Count(script, "    stage('"); n != 5 {
		t.Errorf("期望 5 个 stage，实际 %d\n%s", n, script)
	}
	// 预演默认：DRY_RUN 必须是 true，否则脚本会被直接真跑。
	if !envIs(script, "DRY_RUN", "'true'") {
		t.Errorf("默认应为预演，脚本里 DRY_RUN 不是 true\n%s", script)
	}
}

func TestScriptSkipBuildAndRealRun(t *testing.T) {
	script := Script(ScriptInput{
		ServiceKey: "order-api",
		Env:        "prod",
		TargetType: "k8s",
		Version:    "v1.4.3",
		Namespace:  "prod",
		Deployment: "order-api",
		SkipBuild:  true,
		DryRun:     false,
	})

	if !strings.Contains(script, "stage('复用已有镜像')") {
		t.Errorf("跳过构建时应复用镜像\n%s", script)
	}
	if strings.Contains(script, "docker build") || strings.Contains(script, "mvn -B") {
		t.Errorf("跳过构建时不该出现构建命令\n%s", script)
	}
	// 跳过构建仍要核对 tag 在仓库里存在，否则「复用」可能复用到不存在的镜像。
	if !strings.Contains(script, "/manifests/$TAG") {
		t.Errorf("复用镜像时应核对仓库里 tag 存在\n%s", script)
	}
	if !envIs(script, "DRY_RUN", "'false'") {
		t.Errorf("真实执行时 DRY_RUN 应为 false\n%s", script)
	}
}

// envIs 判断 environment 块里某个键是否取到了期望值。
// 不直接匹配整行：键名对齐宽度会随字段增减变化，用等号右侧匹配更稳。
func envIs(script, key, value string) bool {
	for _, line := range strings.Split(script, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, key) {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(trimmed, key)), "=") &&
			strings.Contains(line, "= "+value) {
			return true
		}
	}
	return false
}

func TestScriptVM(t *testing.T) {
	script := Script(ScriptInput{
		ServiceKey:   "payment-gateway",
		Runtime:      "go",
		Env:          "staging",
		TargetType:   "vm",
		Version:      "1.2.0",
		AnsibleGroup: "payment-group",
		HealthURL:    "http://127.0.0.1:8080/healthz",
	})

	for _, want := range []string{
		"stage('下发制品与配置')",
		"stage('分批重启服务')",
		"ansible-playbook deploy.yml",
		"--forks 1",
		"go build -trimpath -o bin/app ./...",
		"TARGET_GROUP= 'payment-group'",
		"curl -fsS --max-time 10 \"$HEALTH_URL\"",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("虚拟机脚本缺少 %q\n---\n%s", want, script)
		}
	}
	// 阶段数必须与 PipelineFor 一致：5 个 stage 名各出现一次。
	if n := strings.Count(script, "    stage('"); n != 5 {
		t.Errorf("期望 5 个 stage，实际 %d\n%s", n, script)
	}
}

func TestGroovyStringEscapes(t *testing.T) {
	if got := groovyString(`it's a\path`); got != `'it\'s a\\path'` {
		t.Errorf("转义结果不对：%s", got)
	}
}

// 镜像地址拆分要能分清 host/name 与 project/name，否则 HARBOR_HOST 会填错。
func TestSplitImageRef(t *testing.T) {
	cases := []struct {
		image, host, project, name, tag string
	}{
		{"192.168.0.102/demo/ruoyi:v1.2.0", "192.168.0.102", "demo", "ruoyi", "v1.2.0"},
		{"harbor.pcxx.internal/order-api:v1.4.2", "harbor.pcxx.internal", "", "order-api", "v1.4.2"},
		{"demo/ruoyi:latest", "", "demo", "ruoyi", "latest"},
		{"localhost:5000/app:1.0", "localhost:5000", "", "app", "1.0"},
		{"app", "", "", "app", ""},
	}
	for _, c := range cases {
		host, project, name, tag := splitImageRef(c.image)
		if host != c.host || project != c.project || name != c.name || tag != c.tag {
			t.Errorf("%s => (%q,%q,%q,%q)，期望 (%q,%q,%q,%q)",
				c.image, host, project, name, tag, c.host, c.project, c.name, c.tag)
		}
	}
}

// 每种语言要输出对应的通用模板：编译容器、编译命令、基础镜像都随语言变。
// 这条测试是「每个语言一份通用 Jenkinsfile」的契约，改 toolchain 时必须同步这里。
func TestScriptPerLanguage(t *testing.T) {
	cases := []struct {
		lang      string
		container string
		image     string
		command   string
		baseImage string
	}{
		{"java", "maven", "ci-maven:3.9-temurin-17", "mvn -B -ntp", "ci-jre:17"},
		{"node", "node", "ci-node:20", "npm run build", "ci-nginx:1.27"},
		{"python", "python", "ci-python:3.12", "pip install --no-cache-dir", "ci-python:3.12"},
		{"go", "go", "ci-golang:1.23", "go build -trimpath", "ci-alpine:3.20"},
		{"other", "build", "ci-build-tools:1", "make build", "ci-alpine:3.20"},
	}
	for _, c := range cases {
		script := Script(ScriptInput{
			ServiceKey: "demo", Runtime: c.lang, Env: "test", TargetType: "k8s",
			Version: "v1.0.0", Branch: "master", Namespace: "test",
			Deployment: "demo", Container: "app",
			ImageRepo: "192.168.0.102/demo/demo",
		})
		for _, want := range []string{
			"    - name: " + c.container,
			"image: ${ciRegistry()}/" + c.image,
			"container('" + c.container + "')",
			c.command,
			"--build-arg=BASE_IMAGE='192.168.0.102/demo/" + c.baseImage + "'",
			"HARBOR_HOST        = '192.168.0.102'",
		} {
			if !strings.Contains(script, want) {
				t.Errorf("%s 模板缺少 %q", c.lang, want)
			}
		}
		// 别的语言的编译容器不该出现：每个模板只装自己需要的容器。
		for _, other := range cases {
			if other.container == c.container {
				continue
			}
			if strings.Contains(script, "    - name: "+other.container+"\n") {
				t.Errorf("%s 模板里混进了 %s 容器", c.lang, other.container)
			}
		}
	}
}

// 语言别名要归一化到四种工具链，未知语言落到 other 而不是静默当 Java。
func TestNormalizeLanguage(t *testing.T) {
	cases := map[string]string{
		"":           "java",
		"springboot": "java",
		"vue":        "node",
		"react":      "node",
		"py":         "python",
		"django":     "python",
		"golang":     "go",
		"rust":       "other",
		"cobol":      "other",
	}
	for in, want := range cases {
		if got := NormalizeLanguage(in); got != want {
			t.Errorf("NormalizeLanguage(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// 只给镜像仓库（自动版本模式）时要拼出真实地址，不能落到占位仓库。
func TestBuildImage(t *testing.T) {
	if got := buildImage("", "192.168.0.102/demo/ruoyi-vue", "ruoyi-vue", "v1.0.0"); got != "192.168.0.102/demo/ruoyi-vue:v1.0.0" {
		t.Errorf("带仓库地址时应拼出完整镜像，实际 %q", got)
	}
	if got := buildImage("reg/app:1", "192.168.0.102/demo/x", "x", "v1"); got != "reg/app:1" {
		t.Errorf("完整镜像应优先，实际 %q", got)
	}
	if got := buildImage("", "", "ruoyi", "v1"); !strings.HasPrefix(got, "<harbor>/") {
		t.Errorf("都没有时应显式占位，实际 %q", got)
	}
}

// Node 模板要能应付两种最常见的「一上来就失败」：没提交 lockfile、根目录压根没有前端。
// 顺带锁住引号约束：平台脚本整体被 sh -c '...' 包住，命令里出现单引号会把脚本撕坏。
func TestNodeCompileCommandsTolerant(t *testing.T) {
	cmds := CompileCommands("node")
	joined := strings.Join(cmds, " && ")
	for _, want := range []string{
		"npm ci --no-audit --no-fund",      // 有 lockfile：可复现
		"npm install --no-audit --no-fund", // 没 lockfile：仍能装
		"package-lock.json",
		"package.json",
		"npm run build",
		"build:prod",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("node 编译命令缺少 %q：%s", want, joined)
		}
	}
	for _, cmd := range cmds {
		if strings.Contains(cmd, "'") {
			t.Errorf("node 编译命令不能含单引号（会被 sh -c '...' 截断）：%s", cmd)
		}
	}

	// 平台内构建脚本必须是同一份命令，否则「预览」和「实际跑的」又是两件事。
	script := Script(ScriptInput{
		PlatformBuild: true, ServiceKey: "demo", Runtime: "node", Env: "test", TargetType: "k8s",
		Version: "v1.0.0", Branch: "master", Namespace: "test", Deployment: "demo", Container: "app",
		ImageRepo: "192.168.0.102/demo/demo", RepoURL: "https://gitee.com/x/y.git",
	})
	if !strings.Contains(script, "npm install --no-audit --no-fund") {
		t.Error("平台内构建脚本没有 npm install 兜底")
	}
	if strings.Contains(script, "sh -c 'if [ -f package-lock.json ]") {
		t.Error("平台内构建脚本的单引号包裹被命令内容破坏")
	}
}

// Java 的 ci-settings 判断必须是「有就用、没有就走默认」，不能写死路径。
func TestJavaCompileCommandsSettingsFallback(t *testing.T) {
	joined := strings.Join(CompileCommands("java"), " && ")
	if !strings.Contains(joined, "-s .mvn/ci-settings.xml") {
		t.Fatalf("java 编译命令缺少 ci-settings 分支：%s", joined)
	}
	if !strings.Contains(joined, "else mvn -B -ntp clean package") {
		t.Errorf("java 编译命令缺少无 ci-settings 时的兜底：%s", joined)
	}
}

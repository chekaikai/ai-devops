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
		DryRun:      true,
	})

	for _, want := range []string{
		"agent { label 'linux-docker' }",
		"timeout(time: 30, unit: 'MINUTES')",
		"buildDiscarder(logRotator(numToKeepStr: '10'))",
		"stage('制品校验')",
		"stage('Jenkins 构建')",
		"stage('更新 K8s 工作负载')",
		"stage('等待滚动就绪')",
		"stage('服务健康检查')",
		"kubectl -n \"$NAMESPACE\" set image \"deployment/$WORKLOAD\" \"$CONTAINER=$IMAGE\"",
		"cleanWs()",
		"slackSend color: 'danger'",
		"harbor.pcxx.internal/order-api:v1.4.2",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("K8s 脚本缺少 %q\n---\n%s", want, script)
		}
	}
	// 预演默认：DRY_RUN 必须是 true，否则脚本会被直接真跑。
	if !strings.Contains(script, "DRY_RUN    = 'true'") {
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
	if !strings.Contains(script, "DRY_RUN    = 'false'") {
		t.Errorf("真实执行时 DRY_RUN 应为 false\n%s", script)
	}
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
		"go build -o bin/app ./...",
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

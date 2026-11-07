package releases

import (
	"fmt"
	"strings"

	"github.com/pcxx/ops-platform/internal/deploy"
)

// ScriptInput 是渲染一条 Jenkinsfile 所需的上下文。
//
// 它与 PipelineFor 描述的是同一件事：这次发布按什么顺序、在哪个目标上做哪些动作。
// 区别只是 PipelineFor 给平台自己执行，Script 给人看 / 给 Jenkins 跑。
type ScriptInput struct {
	ServiceID    string
	ServiceKey   string
	ServiceName  string
	Runtime      string
	Env          string
	TargetType   string
	Version      string
	Branch       string
	Image        string
	Namespace    string
	Deployment   string
	Container    string
	AnsibleGroup string
	HealthURL    string
	Port         int
	// ArtifactType / Artifact 只在虚拟机 + jar/war 部署时用到：
	// 制品类型 image 是默认，jar/war 表示下发 Java 包而非镜像。
	ArtifactType string
	Artifact     string
	SkipBuild    bool
	DryRun       bool
}

// Script 渲染一条声明式流水线（Jenkins 的 pipeline {} 语法）。
//
// 约束：stage 的数量、名称、顺序必须与 PipelineFor 完全一致。
// 平台界面上的 5 个阶段、SSE 推的 5 个步骤、贴进 Jenkins 的 5 个 stage 是同一份定义，
// 否则用户按脚本去核对进度时会发现两边对不上。
func Script(in ScriptInput) string {
	targetType := deploy.TypeVM
	if in.TargetType == deploy.TypeK8s {
		targetType = deploy.TypeK8s
	}
	defs := PipelineFor(targetType, in.SkipBuild)
	stageName := func(seq int) string {
		if def, err := stepDefinition(defs, seq); err == nil {
			return def.Name
		}
		return fmt.Sprintf("Stage %d", seq)
	}

	serviceKey := firstNonEmpty(strings.TrimSpace(in.ServiceKey), "service")
	serviceName := firstNonEmpty(strings.TrimSpace(in.ServiceName), serviceKey)
	version := firstNonEmpty(strings.TrimSpace(in.Version), "v0.0.0")
	env := firstNonEmpty(strings.TrimSpace(in.Env), "prod")
	branch := firstNonEmpty(strings.TrimSpace(in.Branch), "master")
	image := strings.TrimSpace(in.Image)
	if image == "" {
		image = (deploy.Target{}).Image(serviceKey, version)
	}
	namespace := firstNonEmpty(strings.TrimSpace(in.Namespace), "<namespace>")
	workload := firstNonEmpty(strings.TrimSpace(in.Deployment), "<workload>")
	container := firstNonEmpty(strings.TrimSpace(in.Container), "*")
	group := firstNonEmpty(strings.TrimSpace(in.AnsibleGroup), "{{hosts}}")
	healthURL := strings.TrimSpace(in.HealthURL)
	// 制品类型：空串按 image（镜像部署）；jar / war 走 Java 包下发。
	artifactType := strings.TrimSpace(in.ArtifactType)
	if artifactType == "" {
		artifactType = deploy.ArtifactImage
	}
	artifact := strings.TrimSpace(in.Artifact)
	if artifact == "" && (artifactType == deploy.ArtifactJar || artifactType == deploy.ArtifactWar) {
		artifact = serviceKey + "-" + version + "." + artifactType
	}
	dryRun := "false"
	if in.DryRun {
		dryRun = "true"
	}

	var b strings.Builder
	write := func(text string) { b.WriteString(text) }
	writef := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	envLine := func(key, value string) {
		writef("    %-11s= %s\n", key, groovyString(value))
	}

	writef("// 由发布平台按服务配置生成：%s（%s）· %s · %s\n", serviceKey, serviceName, env, targetLabel(targetType, namespace, workload, group))
	write("// 阶段与平台上实际执行的 5 个步骤一致，可直接保存为该任务的 Jenkinsfile。\n")
	write("pipeline {\n")
	write("  agent { label 'linux-docker' }\n\n")

	write("  options {\n")
	write("    timeout(time: 30, unit: 'MINUTES')          // 防止僵尸构建\n")
	write("    buildDiscarder(logRotator(numToKeepStr: '10'))\n")
	write("    disableConcurrentBuilds()                   // 同服务同环境不并发，避免两个版本互相顶掉\n")
	write("  }\n\n")

	write("  environment {\n")
	envLine("SERVICE", serviceKey)
	envLine("ENV", env)
	envLine("VERSION", version)
	if artifactType == deploy.ArtifactImage {
		envLine("IMAGE", image)
	} else {
		envLine("ARTIFACT", artifact)
		envLine("ARTIFACT_TYPE", artifactType)
	}
	envLine("BRANCH", branch)
	envLine("DRY_RUN", dryRun)
	if targetType == deploy.TypeK8s {
		envLine("NAMESPACE", namespace)
		envLine("WORKLOAD", workload)
		envLine("CONTAINER", container)
	} else {
		envLine("TARGET_GROUP", group)
		envLine("PORT", fmt.Sprintf("%d", in.Port))
		if healthURL != "" {
			envLine("HEALTH_URL", healthURL)
		}
	}
	write("  }\n\n")

	write("  stages {\n")

	// 阶段 1：两种目标共用。校验的对象随制品类型变化（镜像 / Java 包）。
	artifactVar := "IMAGE"
	artifactDesc := "镜像"
	if artifactType != deploy.ArtifactImage {
		artifactVar = "ARTIFACT"
		artifactDesc = "制品"
	}
	writef("    stage('%s') {\n", stageName(1))
	write("      steps {\n")
	writef("        sh 'test -n \"$VERSION\" && test -n \"$%s\"'\n", artifactVar)
	writef("        sh 'echo \"$SERVICE $VERSION -> $%s\"'\n", artifactVar)
	write("      }\n")
	write("    }\n\n")

	// 阶段 2：构建 / 复用已有制品。
	if in.SkipBuild {
		writef("    stage('%s') {\n", stageName(2))
		write("      steps {\n")
		if artifactType == deploy.ArtifactImage {
			write("        // 代码已是最新、镜像已推进仓库：只核对 tag 存在，不再重新构建。\n")
			write("        sh 'docker manifest inspect \"$IMAGE\" > /dev/null'\n")
		} else {
			writef("        // 代码已是最新、%s 已上传：只核对制品可达，不再重新构建。\n", artifactDesc)
			write("        sh 'curl -fsSI \"$ARTIFACT\" > /dev/null'\n")
		}
		write("      }\n")
		write("    }\n\n")
	} else {
		writef("    stage('%s') {\n", stageName(2))
		write("      steps {\n")
		writef("        sh %s\n", groovyString(buildCommand(in.Runtime)))
		if artifactType == deploy.ArtifactImage {
			write("        sh 'docker build -t \"$IMAGE\" .'\n")
			write("        sh 'docker push \"$IMAGE\"'\n")
		} else {
			write("        // 上传 Java 包到制品库（按实际制品库替换）。\n")
			write("        sh 'curl -fsS -T \"target/*." + artifactType + "\" \"$ARTIFACT\"'\n")
		}
		write("      }\n")
		write("    }\n\n")
	}

	if targetType == deploy.TypeK8s {
		// 阶段 3：改镜像。
		writef("    stage('%s') {\n", stageName(3))
		write("      steps {\n")
		write("        sh '''\n")
		write("          if [ \"$DRY_RUN\" = \"true\" ]; then\n")
		write("            echo \"[预演] kubectl -n $NAMESPACE set image deployment/$WORKLOAD $CONTAINER=$IMAGE\"\n")
		write("          else\n")
		write("            kubectl -n \"$NAMESPACE\" set image \"deployment/$WORKLOAD\" \"$CONTAINER=$IMAGE\"\n")
		write("          fi\n")
		write("        '''\n")
		write("      }\n")
		write("    }\n\n")

		// 阶段 4：等滚动。
		writef("    stage('%s') {\n", stageName(4))
		write("      steps {\n")
		write("        sh 'kubectl -n \"$NAMESPACE\" rollout status \"deployment/$WORKLOAD\" --timeout=300s'\n")
		write("      }\n")
		write("    }\n\n")

		// 阶段 5：健康检查。
		writef("    stage('%s') {\n", stageName(5))
		write("      steps {\n")
		write("        // 以集群里实际运行的镜像为准：确认新 tag 真的接管了副本。\n")
		write("        sh '''\n")
		write("          kubectl -n \"$NAMESPACE\" get deploy \"$WORKLOAD\" \\\n")
		write("            -o jsonpath='{.spec.template.spec.containers[*].image}'\n")
		write("          kubectl -n \"$NAMESPACE\" rollout status \"deployment/$WORKLOAD\" --timeout=120s\n")
		write("        '''\n")
		write("      }\n")
		write("    }\n")
	} else {
		// 阶段 3：下发制品与配置。
		writef("    stage('%s') {\n", stageName(3))
		write("      steps {\n")
		write("        sh '''\n")
		write("          if [ \"$DRY_RUN\" = \"true\" ]; then\n")
		if artifactType == deploy.ArtifactImage {
			write("            echo \"[预演] ansible-playbook -l $TARGET_GROUP -e version=$VERSION image=$IMAGE\"\n")
		} else {
			write("            echo \"[预演] ansible-playbook -l $TARGET_GROUP -e version=$VERSION artifact=$ARTIFACT\"\n")
		}
		write("          else\n")
		write("            ansible-playbook deploy.yml -i \"inventory/$ENV\" -l \"$TARGET_GROUP\" \\\n")
		if artifactType == deploy.ArtifactImage {
			write("              -e \"version=$VERSION image=$IMAGE env=$ENV port=$PORT\"\n")
		} else {
			write("              -e \"version=$VERSION artifact=$ARTIFACT artifact_type=$ARTIFACT_TYPE env=$ENV port=$PORT\"\n")
		}
		write("          fi\n")
		write("        '''\n")
		write("      }\n")
		write("    }\n\n")

		// 阶段 4：分批重启。
		writef("    stage('%s') {\n", stageName(4))
		write("      steps {\n")
		write("        // 一台一台重启（--forks 1），保证发布过程中始终有实例在服务。\n")
		write("        sh 'ansible \"$TARGET_GROUP\" -i \"inventory/$ENV\" -b --forks 1 \\\n")
		write("          -m ansible.builtin.systemd -a \"name=$SERVICE state=restarted\"'\n")
		write("      }\n")
		write("    }\n\n")

		// 阶段 5：健康检查。
		writef("    stage('%s') {\n", stageName(5))
		write("      steps {\n")
		if healthURL == "" {
			write("        echo '未配置健康检查地址，跳过探活（建议在服务目录补上）'\n")
		} else {
			write("        sh 'curl -fsS --max-time 10 \"$HEALTH_URL\" > /dev/null'\n")
		}
		write("      }\n")
		write("    }\n")
	}

	write("  }\n\n")

	write("  post {\n")
	write("    always {\n")
	write("      cleanWs()                                  // 清理工作区，避免 Agent 磁盘膨胀\n")
	write("    }\n")
	write("    failure {\n")
	write("      slackSend color: 'danger', message: \"生产流水线失败: ${env.JOB_NAME} #${env.BUILD_NUMBER}\"\n")
	write("    }\n")
	write("  }\n")
	write("}\n")

	return b.String()
}

// buildCommand 按服务运行时给出构建命令。
// 只影响展示的 Jenkinsfile：平台自己执行构建时会调用真实 CI，不在这里跑命令。
func buildCommand(runtime string) string {
	switch strings.ToLower(strings.TrimSpace(runtime)) {
	case "java":
		return "mvn -B clean package -DskipTests"
	case "node", "vue", "react":
		return "npm ci && npm run build"
	case "go", "golang":
		return "go build -o bin/app ./..."
	case "python", "py":
		return "pip install -r requirements.txt && python -m compileall -q ."
	default:
		return "make build"
	}
}

func targetLabel(targetType, namespace, workload, group string) string {
	if targetType == deploy.TypeK8s {
		return fmt.Sprintf("K8s %s/%s", namespace, workload)
	}
	return "虚拟机 " + group
}

// groovyString 生成单引号 Groovy 字符串。
// 单引号在 Groovy 里不插值，$IMAGE 这类变量会原样交给 shell 展开，
// 正好避免「Groovy 先替换一次、shell 再替换一次」的重复插值问题。
func groovyString(value string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value)
	return "'" + escaped + "'"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

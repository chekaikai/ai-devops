package releases

import (
	"encoding/json"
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
	// PlatformBuild 为 true 时渲染「平台内构建」的等价脚本：
	// 没有 bind Jenkins 的服务由平台自己跑 Kaniko 构建 Pod 来执行，
	// 脚本描述的就是平台在背后实际做的事（不是给 Jenkins 跑的）。
	PlatformBuild bool
	// Engine 只用于「预览」，不影响真实执行路径。
	// 空串 = 按真实路径渲染；"jenkins" = 即使该服务实际由平台执行，也渲染 Jenkinsfile。
	// 用来让用户在构建配置里对照同一套配置的两种形态，而不是拿它去改执行方式。
	Engine string
	// RepoURL / DockerfilePath 只在 PlatformBuild 的脚本里出现：
	// 前者是 Kaniko 的 clone 源，后者是 --dockerfile 参数。
	RepoURL        string
	DockerfilePath string
	// BuildArgs 是服务里配的 docker build 参数（如 BASE_IMAGE 指内网基础镜像）。
	// Jenkinsfile 里要原样变成 --build-arg，否则 kaniko 会去外网拉基础镜像。
	BuildArgs map[string]string
	// ImageRepo 是「镜像仓库地址（不含 tag）」，形如 192.168.0.102/demo/ruoyi。
	// 自动版本模式下前端拿不到最终 tag，只传仓库地址；渲染时再拼 :<version>。
	// 少了它，脚本只能落到硬编码的占位仓库，用户复制过去就跑错仓库。
	ImageRepo string
	// 构建工具链的服务级覆盖，留空表示沿用「构建工具链」页面里的默认值。
	// 版本差异来自项目本身（同一个 Java，A 服务用 8、B 服务用 17），所以粒度到服务。
	BuildImage     string
	BuildCommands  string
	BuildBaseImage string
}

// toolchain 取本次渲染要用的工具链，并叠加服务的构建覆盖。
func (in ScriptInput) toolchain() Toolchain {
	return toolchainFor(in.Runtime).WithOverrides(in.BuildImage, SplitCommands(in.BuildCommands), in.BuildBaseImage)
}

// Script 渲染一条声明式流水线（Jenkins 的 pipeline {} 语法）。
//
// 约束：stage 的数量、名称、顺序必须与 PipelineFor 完全一致。
// 平台界面上的 5 个阶段、SSE 推的 5 个步骤、贴进 Jenkins 的 5 个 stage 是同一份定义，
// 否则用户按脚本去核对进度时会发现两边对不上。
//
// 三种出口：
//   - 平台内构建（未绑 Jenkins）：platformScript，描述平台背后真实发出的动作；
//   - K8s 目标：k8sPipeline，Kubernetes Pod agent 四容器（jnlp/maven/kaniko/kubectl）；
//   - 虚拟机目标：vmPipeline，静态 agent + ansible。
func Script(in ScriptInput) string {
	targetType := deploy.TypeVM
	if in.TargetType == deploy.TypeK8s {
		targetType = deploy.TypeK8s
	}
	switch {
	case in.PlatformBuild:
		return platformScript(in, targetType)
	case targetType == deploy.TypeK8s:
		return k8sPipeline(in)
	default:
		return vmPipeline(in)
	}
}

// k8sPipeline 渲染 K8s 目标的流水线：Kubernetes Pod agent，四个容器共用一个 workspace。
//
// 为什么不是 `agent { label 'linux-docker' } + docker build`：构建机没有 docker daemon，
// 也没有外网。平台所在的这套环境里，构建镜像全部来自内网 Harbor，构建靠 kaniko 直推仓库，
// 部署靠 pod 里的 kubectl。脚本按真实环境写，用户复制过去就能跑，而不是当参考文档看。
//
// 关键的职责划分：编译在 maven 容器里跑（产物落在共享 workspace），
// kaniko 只按 Dockerfile 把产物打成运行镜像。编译属于流水线，不属于镜像。
func k8sPipeline(in ScriptInput) string {
	defs := PipelineFor(deploy.TypeK8s, in.SkipBuild)
	stageName := func(seq int) string {
		if def, err := stepDefinition(defs, seq); err == nil {
			return def.Name
		}
		return fmt.Sprintf("Stage %d", seq)
	}

	tc := in.toolchain()
	serviceKey := firstNonEmpty(strings.TrimSpace(in.ServiceKey), "service")
	serviceName := firstNonEmpty(strings.TrimSpace(in.ServiceName), serviceKey)
	env := firstNonEmpty(strings.TrimSpace(in.Env), "prd")
	version := firstNonEmpty(strings.TrimSpace(in.Version), "v0.0.0")
	branch := firstNonEmpty(strings.TrimSpace(in.Branch), "master")
	image := buildImage(in.Image, in.ImageRepo, serviceKey, version)
	harborHost, project, imageName, tag := splitImageRef(image)
	if harborHost == "" {
		harborHost = "<harbor>"
	}
	if project == "" {
		project = "demo"
	}
	if imageName == "" {
		imageName = serviceKey
	}
	// IMAGE_REPO 直接取原地址去掉 tag：拼出来的路径一旦和用户配的不一致，
	// 推送就会推到一个仓库里有、部署时却拉不到的地方。
	imageRepo := image
	if tag != "" {
		imageRepo = strings.TrimSuffix(image, ":"+tag)
	}

	namespace := firstNonEmpty(strings.TrimSpace(in.Namespace), "<namespace>")
	workload := firstNonEmpty(strings.TrimSpace(in.Deployment), "<workload>")
	container := firstNonEmpty(strings.TrimSpace(in.Container), "<container>")
	if container == "*" {
		// set image 要求容器名真实存在，* 是 Jenkinsfile 里人写的通配，不能照抄。
		container = "<container>"
	}
	healthURL := strings.TrimSpace(in.HealthURL)
	dryRun := "false"
	if in.DryRun {
		dryRun = "true"
	}
	dockerfile := strings.TrimSpace(in.DockerfilePath)
	if dockerfile == "" {
		dockerfile = "Dockerfile"
	}
	buildArgs := buildArgsFor(tc, harborHost, in.BuildArgs)

	var b strings.Builder
	write := func(text string) { b.WriteString(text) }
	writef := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	// ── 头部与辅助函数 ───────────────────────────────────────────
	writef("// 由发布平台按服务配置生成：%s（%s）· %s · %s · %s\n",
		serviceKey, serviceName, env, targetLabel(deploy.TypeK8s, namespace, workload, ""), version)
	write("// 阶段与平台上实际执行的 5 个步骤一致，可直接保存为该任务的 Jenkinsfile。\n")
	write("//\n")
	writef("// 语言：%s —— %s\n", tc.Label, tc.BuildNote)
	write("//\n")
	write("// Kubernetes Pod agent，多容器共享一个 workspace，镜像全部来自内网 Harbor：\n")
	write("//   jnlp      Jenkins agent 本体 + git（检出、脚本编排）\n")
	writef("//   %-9s 编译打包，产物留在 workspace（镜像 %s）\n", tc.Container, tc.Image)
	write("//   kaniko    无特权构建镜像并直推 Harbor（不需要 docker daemon）\n")
	write("//   kubectl   改镜像、等滚动、核对线上版本\n")
	write("//\n")
	write("// 编译属于流水线、不写进 Dockerfile：Dockerfile 只负责把编译产物 COPY 进运行镜像。\n\n")

	write("// CI 工具镜像仓库：Harbor 地址 + 项目，改这一处即可切换整套工具链。\n")
	writef("def ciRegistry() { return '%s/demo' }\n\n", harborHost)

	write("// cloud 名按你 Jenkins 里「云」的配置名改；pod 模板走下面的 yaml。\n")
	write("// 检出后实际在哪个分支（Pipeline 通常是 detached HEAD，要兜一层）。\n")
	write("def currentBranch() {\n")
	write("  def b = sh(returnStdout: true, script: 'git rev-parse --abbrev-ref HEAD').trim()\n")
	write("  if (b == 'HEAD') {\n")
	write("    b = sh(returnStdout: true, script:\n")
	write("      \"git for-each-ref --points-at HEAD --format='%(refname:short)' refs/remotes/origin | head -1\").trim()\n")
	write("  }\n")
	write("  return b.replaceFirst('^origin/', '') ?: 'unknown'\n")
	write("}\n\n")

	// ── pipeline ────────────────────────────────────────────────
	write("pipeline {\n")
	write("  agent {\n")
	write("    kubernetes {\n")
	write("      cloud 'kubernetes'\n")
	write("      defaultContainer 'jnlp'\n")
	write("      yaml \"\"\"\n")
	write("apiVersion: v1\n")
	write("kind: Pod\n")
	write("spec:\n")
	write("  containers:\n")
	write("    - name: jnlp\n")
	write("      image: ${ciRegistry()}/ci-jnlp:latest\n")
	write("      tty: true\n")
	write("      command:\n")
	write("        - /bin/sh\n")
	write("        - -c\n")
	write("      args:\n")
	write("        - |\n")
	write("          exec /usr/local/bin/jenkins-agent\n")
	// 编译容器按语言装配：Java 用 maven 镜像，Node 用 node 镜像……只有该语言
	// 真正需要的那个容器会出现在模板里，不堆一屋子用不上的容器白占资源。
	writef("    - name: %s\n", tc.Container)
	writef("      image: %s\n", ciImage(tc.Image, "${ciRegistry()}"))
	write("      command:\n")
	write("        - cat\n")
	write("      tty: true\n")
	write("    - name: kaniko\n")
	write("      image: ${ciRegistry()}/ci-kaniko:v1.23.2-debug\n")
	write("      command:\n")
	write("        - cat\n")
	write("      tty: true\n")
	write("    - name: kubectl\n")
	write("      image: ${ciRegistry()}/ci-kubectl:1.27.4\n")
	write("      command:\n")
	write("        - cat\n")
	write("      tty: true\n")
	write("\"\"\"\n")
	write("    }\n")
	write("  }\n\n")

	write("  options {\n")
	write("    timestamps()\n")
	write("    timeout(time: 30, unit: 'MINUTES')\n")
	write("    disableConcurrentBuilds()          // 同服务同环境不并发，避免两个版本互相顶掉\n")
	write("    skipDefaultCheckout(true)          // 检出放在「构建镜像」阶段，要支持分支参数\n")
	write("    buildDiscarder(logRotator(numToKeepStr: '10'))\n")
	write("  }\n\n")

	write("  parameters {\n")
	write("    gitParameter(\n")
	write("      name: 'BRANCH',\n")
	write("      type: 'PT_BRANCH',\n")
	write("      branchFilter: 'origin/(.*)',\n")
	write("      defaultValue: '',\n")
	write("      selectedValue: 'NONE',\n")
	write("      quickFilterEnabled: true,\n")
	write("      sortMode: 'DESCENDING_SMART',\n")
	writef("      description: '分支，留空 = 用任务 SCM 里配的分支（默认 %s）'\n", branch)
	write("    )\n")
	write("    string(\n")
	write("      name: 'VERSION',\n")
	writef("      defaultValue: '%s',\n", version)
	write("      description: '镜像 tag，留空 = 本次构建号'\n")
	write("    )\n")
	write("  }\n\n")

	// environment：只放静态值。依赖参数的量（TAG / IMAGE）在第一个阶段里算，
	// 免得 environment 与 params 同名，读者分不清 $VERSION 到底是哪个。
	repoURL := firstNonEmpty(strings.TrimSpace(in.RepoURL), "<repo_url>")
	type kv struct{ k, v string }
	envs := []kv{
		{"SERVICE", serviceKey},
		{"ENV", env},
		{"DEFAULT_BRANCH", branch},
		{"REPO_URL", repoURL},
		{"NAMESPACE", namespace},
		{"WORKLOAD", workload},
		{"CONTAINER", container},
		{"IMAGE_NAME", imageName},
		{"IMAGE_REPO", imageRepo},
		{"HARBOR_HOST", harborHost},
		{"HARBOR_PROJECT", project},
		{"DRY_RUN", dryRun},
	}
	write("  environment {\n")
	for _, e := range envs {
		writef("    %-18s = %s\n", e.k, groovyString(e.v))
	}
	if healthURL != "" {
		writef("    %-18s = %s\n", "HEALTH_URL", groovyString(healthURL))
	}
	// 凭据 ID 按你 Jenkins 里的实际命名改：git 访问、Harbor 用户名密码、kubeconfig。
	writef("    %-18s = 'gitee-creds'       // 仓库访问凭据（任务没配 SCM 时用）\n", "GIT_CREDENTIALS")
	writef("    %-18s = 'harbor-creds'      // Harbor 用户名密码凭据\n", "HARBOR_CREDENTIALS")
	writef("    %-18s = 'kubeconfig-ci'     // kubeconfig 凭据（能操作目标命名空间）\n", "K8S_CREDENTIALS")
	write("  }\n\n")

	write("  stages {\n")

	// ── 阶段 1：制品校验 ────────────────────────────────────────
	writef("    stage('%s') {\n", stageName(1))
	write("      steps {\n")
	write("        script {\n")
	write("          // 版本号留空就用本次构建号：在这里定下来，后面所有阶段用同一个 TAG。\n")
	write("          def tag = (params.VERSION ?: '').trim()\n")
	write("          env.TAG = tag ? tag : \"${env.BUILD_NUMBER}\"\n")
	write("          env.IMAGE = \"${env.IMAGE_REPO}:${env.TAG}\"\n")
	write("        }\n")
	write("        // 只校验、不碰集群：目标或镜像地址不合法应当立刻失败。\n")
	write("        sh 'test -n \"$NAMESPACE\" && test -n \"$WORKLOAD\" && test -n \"$IMAGE\"'\n")
	write("        sh 'echo \"$SERVICE $TAG -> $NAMESPACE/$WORKLOAD  ($IMAGE)\"'\n")
	write("      }\n")
	write("    }\n\n")

	// ── 阶段 2：构建镜像（或复用已有镜像）────────────────────────
	writef("    stage('%s') {\n", stageName(2))
	write("      steps {\n")
	write("        script {\n")
	write("          // 检出：优先用任务 SCM 里配的地址与凭据；把脚本直接粘进「Pipeline script」\n")
	write("          // （任务没有 SCM 定义）时，退回服务里配的仓库地址 + GIT_CREDENTIALS。\n")
	write("          def url = env.REPO_URL\n")
	write("          def cred = env.GIT_CREDENTIALS\n")
	write("          try {\n")
	write("            def remote = scm.userRemoteConfigs[0]\n")
	write("            if (remote?.url) { url = remote.url }\n")
	write("            if (remote?.credentialsId) { cred = remote.credentialsId }\n")
	write("          } catch (ignored) { }\n")
	write("          def branch = (params.BRANCH ?: '').trim()\n")
	write("          if (!branch) { branch = env.DEFAULT_BRANCH }\n")
	write("          git(branch: branch, url: url, credentialsId: cred)\n")
	write("          env.BRANCH_USED = currentBranch()\n")
	write("          env.GIT_SHA = sh(returnStdout: true, script: 'git rev-parse --short=8 HEAD').trim()\n")
	write("          echo \"Branch: ${env.BRANCH_USED}    Commit: ${env.GIT_SHA}\"\n")
	write("        }\n")

	if in.SkipBuild {
		// 跳过构建：代码已是最新、镜像已推进仓库，只核对 tag 在 Harbor 里存在。
		write("        // 跳过构建：只核对镜像 tag 在仓库里存在，不再重新打包。\n")
		write("        withCredentials([usernamePassword(\n")
		write("            credentialsId: \"${HARBOR_CREDENTIALS}\",\n")
		write("            usernameVariable: 'HARBOR_USER',\n")
		write("            passwordVariable: 'HARBOR_PASSWORD')]) {\n")
		write("          sh '''\n")
		write("            set -e\n")
		write("            curl -fsS -u \"$HARBOR_USER:$HARBOR_PASSWORD\" \\\n")
		write("              -H 'Accept: application/vnd.docker.distribution.manifest.v2+json' \\\n")
		write("              \"http://$HARBOR_HOST/v2/$HARBOR_PROJECT/$IMAGE_NAME/manifests/$TAG\" > /dev/null\n")
		write("            echo \"镜像已存在：$IMAGE\"\n")
		write("          '''\n")
		write("        }\n")
	} else {
		// 编译：在语言对应的容器里跑，产物落共享 workspace。
		writef("        // 编译在 %s 容器里跑（%s），产物留在共享 workspace；Dockerfile 只 COPY 产物。\n",
			tc.Container, tc.Label)
		writef("        container('%s') {\n", tc.Container)
		write("          sh '''\n")
		write("            set -e\n")
		// 编译命令全部来自「构建工具链」配置：Java 的 ci-settings 条件分支、
		// Node 的 lockfile / build:prod 兜底也在那条配置里，代码不再区分语言。
		for _, cmd := range tc.CompileCmds {
			writef("            %s\n", cmd)
		}
		write("            # 产物不在预期位置时，Dockerfile 的 COPY 会失败，先在这里把话说清楚。\n")
		writef("            %s\n", tc.ArtifactCheck)
		write("            # 容器内多以 root 构建，产物交回 agent 用户，post 里的 cleanWs 才删得掉。\n")
		write("            chmod -R a+rwX .\n")
		write("          '''\n")
		write("        }\n")

		// 打包推送：kaniko 不用 docker daemon，凭据挂在 /kaniko/.docker。
		write("        // kaniko 直接构建并推送，不需要 docker daemon，也不落本地镜像。\n")
		write("        container('kaniko') {\n")
		write("          withCredentials([usernamePassword(\n")
		write("              credentialsId: \"${HARBOR_CREDENTIALS}\",\n")
		write("              usernameVariable: 'HARBOR_USER',\n")
		write("              passwordVariable: 'HARBOR_PASSWORD')]) {\n")
		write("            sh '''\n")
		write("              set -e\n")
		write("              mkdir -p /kaniko/.docker\n")
		write("              AUTH=$(echo -n \"$HARBOR_USER:$HARBOR_PASSWORD\" | base64 | tr -d '\\n')\n")
		write("              cat > /kaniko/.docker/config.json <<EOF\n")
		write("{\"auths\":{\"$HARBOR_HOST\":{\"auth\":\"$AUTH\"}}}\n")
		write("EOF\n")
		write("\n")
		write("              /kaniko/executor \\\n")
		write("                  --context=dir://$WORKSPACE \\\n")
		writef("                  --dockerfile=$WORKSPACE/%s \\\n", dockerfile)
		write("                  --destination=$IMAGE \\\n")
		for _, k := range sortedKeys(buildArgs) {
			writef("                  --build-arg=%s='%s' \\\n", k, buildArgs[k])
		}
		write("                  --insecure --insecure-pull --skip-tls-verify \\\n")
		write("                  --snapshot-mode=redo --use-new-run \\\n")
		write("                  --cleanup\n")
		write("            '''\n")
		write("          }\n")
		write("        }\n")
	}
	write("      }\n")
	write("    }\n\n")

	// ── 阶段 3：更新 K8s 工作负载 ───────────────────────────────
	writef("    stage('%s') {\n", stageName(3))
	write("      steps {\n")
	write("        script {\n")
	write("          // 平台侧这一步前面有人工审批（发布单 Approve）；prd 在 Jenkins 里也留一道。\n")
	write("          if (env.ENV == 'prd' && env.DRY_RUN != 'true') {\n")
	write("            input message: \"确认发布到 ${env.NAMESPACE}？\\n镜像：${env.IMAGE}\\n来源：${env.BRANCH_USED} @ ${env.GIT_SHA}\", ok: '发布'\n")
	write("          }\n")
	write("        }\n")
	write("        container('kubectl') {\n")
	write("          withKubeConfig(credentialsId: \"${env.K8S_CREDENTIALS}\") {\n")
	write("            sh '''\n")
	write("              set -e\n")
	write("              if [ \"$DRY_RUN\" = \"true\" ]; then\n")
	write("                echo \"[预演] kubectl -n $NAMESPACE set image deployment/$WORKLOAD $CONTAINER=$IMAGE\"\n")
	write("                exit 0\n")
	write("              fi\n")
	write("              # 首次发布时工作负载还不存在：先在仓库里 apply k8s/deployment.yaml，\n")
	write("              # 或者直接在平台上发起一次带 manifest 的首次发布。\n")
	write("              if ! kubectl -n \"$NAMESPACE\" get deployment \"$WORKLOAD\" > /dev/null 2>&1; then\n")
	write("                echo \"工作负载 $NAMESPACE/deployment/$WORKLOAD 不存在，无法改镜像\"\n")
	write("                exit 1\n")
	write("              fi\n")
	write("              kubectl -n \"$NAMESPACE\" set image deployment/\"$WORKLOAD\" \"$CONTAINER=$IMAGE\"\n")
	write("            '''\n")
	write("          }\n")
	write("        }\n")
	write("      }\n")
	write("    }\n\n")

	// ── 阶段 4：等待滚动就绪 ────────────────────────────────────
	writef("    stage('%s') {\n", stageName(4))
	write("      steps {\n")
	write("        container('kubectl') {\n")
	write("          withKubeConfig(credentialsId: \"${env.K8S_CREDENTIALS}\") {\n")
	write("            sh '''\n")
	write("              set -e\n")
	write("              if [ \"$DRY_RUN\" = \"true\" ]; then\n")
	write("                echo \"[预演] 跳过滚动等待\"\n")
	write("                exit 0\n")
	write("              fi\n")
	write("              kubectl -n \"$NAMESPACE\" rollout status deployment/\"$WORKLOAD\" --timeout=300s\n")
	write("            '''\n")
	write("          }\n")
	write("        }\n")
	write("      }\n")
	write("    }\n\n")

	// ── 阶段 5：服务健康检查 ────────────────────────────────────
	writef("    stage('%s') {\n", stageName(5))
	write("      steps {\n")
	write("        container('kubectl') {\n")
	write("          withKubeConfig(credentialsId: \"${env.K8S_CREDENTIALS}\") {\n")
	write("            sh '''\n")
	write("              set -e\n")
	write("              if [ \"$DRY_RUN\" = \"true\" ]; then\n")
	write("                echo \"[预演] 跳过线上版本核对\"\n")
	write("                exit 0\n")
	write("              fi\n")
	write("              # 以集群里实际运行的镜像为准：确认新 tag 真的接管了副本。\n")
	write("              LIVE=$(kubectl -n \"$NAMESPACE\" get deployment \"$WORKLOAD\" \\\n")
	write("                  -o jsonpath='{.spec.template.spec.containers[*].image}')\n")
	write("              READY=$(kubectl -n \"$NAMESPACE\" get deployment \"$WORKLOAD\" -o jsonpath='{.status.readyReplicas}')\n")
	write("              echo \"线上镜像: $LIVE   Ready=${READY:-0}\"\n")
	write("              case \"$LIVE\" in\n")
	write("                *\"$IMAGE\"*) echo \"版本已接管: $TAG\" ;;\n")
	write("                *) echo \"线上镜像与本次发布不一致，期望 $IMAGE\" ; exit 1 ;;\n")
	write("              esac\n")
	if healthURL != "" {
		write("              curl -fsS --max-time 10 \"$HEALTH_URL\" > /dev/null && echo \"探活通过\"\n")
	} else {
		write("              # 未配置健康检查地址，跳过探活（建议在服务目录补上）\n")
	}
	write("            '''\n")
	write("          }\n")
	write("        }\n")
	write("      }\n")
	write("    }\n")
	write("  }\n\n")

	write("  post {\n")
	write("    always {\n")
	write("      cleanWs()                        // 清理 workspace，避免 Pod 卷膨胀\n")
	write("    }\n")
	write("    failure {\n")
	write("      echo \"构建失败，控制台：${env.BUILD_URL}console\"\n")
	write("    }\n")
	write("  }\n")
	write("}\n")

	return b.String()
}

// vmPipeline 渲染虚拟机目标的流水线：静态 agent + ansible 下发。
func vmPipeline(in ScriptInput) string {
	defs := PipelineFor(deploy.TypeVM, in.SkipBuild)
	stageName := func(seq int) string {
		if def, err := stepDefinition(defs, seq); err == nil {
			return def.Name
		}
		return fmt.Sprintf("Stage %d", seq)
	}

	serviceKey := firstNonEmpty(strings.TrimSpace(in.ServiceKey), "service")
	serviceName := firstNonEmpty(strings.TrimSpace(in.ServiceName), serviceKey)
	version := firstNonEmpty(strings.TrimSpace(in.Version), "v0.0.0")
	env := firstNonEmpty(strings.TrimSpace(in.Env), "prd")
	branch := firstNonEmpty(strings.TrimSpace(in.Branch), "master")
	image := strings.TrimSpace(in.Image)
	if image == "" {
		image = (deploy.Target{}).Image(serviceKey, version)
	}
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

	writef("// 由发布平台按服务配置生成：%s（%s）· %s · %s\n", serviceKey, serviceName, env, targetLabel(deploy.TypeVM, "", "", group))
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
	envLine("TARGET_GROUP", group)
	envLine("PORT", fmt.Sprintf("%d", in.Port))
	if healthURL != "" {
		envLine("HEALTH_URL", healthURL)
	}
	write("  }\n\n")

	write("  stages {\n")

	// 阶段 1：校验。校验的对象随制品类型变化（镜像 / Java 包）。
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
		// 编译命令按语言给：虚拟机目标没有 Pod agent，编译就在 agent 主机上跑。
		writef("        sh %s\n", groovyString(strings.Join(in.toolchain().CompileCmds, " && ")))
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
	write("  }\n\n")

	write("  post {\n")
	write("    always {\n")
	write("      cleanWs()                                  // 清理工作区，避免 Agent 磁盘膨胀\n")
	write("    }\n")
	write("    failure {\n")
	write("      echo \"构建失败，控制台：${env.BUILD_URL}console\"\n")
	write("    }\n")
	write("  }\n")
	write("}\n")

	return b.String()
}

// platformScript 渲染「没绑 Jenkins 时，平台自己怎么跑这次发布」。
//
// 为什么不是 Jenkinsfile：服务没有绑定任何 CI 时，平台会在目标集群创建一个
// Kaniko 构建 Job（git initContainer 拉代码 → kaniko 构建并推送 → 平台滚动更新），
// 与 Jenkins 无关。此时给用户一段 pipeline {} 是骗人的——贴进 Jenkins 能跑，
// 但跟平台实际做的事没有任何关系。所以这里渲染平台真实的执行路径：
// 阶段名与 PipelineFor 完全一致，命令列的是平台背后真正发出的那些动作。
//
// 需要注意的一点：git 凭据不会出现在脚本里。它由平台从服务配置里解密后
// 只写进构建 Job 的 Secret，用完即删，因此这里用 <git-credential> 占位。
func platformScript(in ScriptInput, targetType string) string {
	defs := PipelineFor(targetType, in.SkipBuild)
	stageName := func(seq int) string {
		if def, err := stepDefinition(defs, seq); err == nil {
			return def.Name
		}
		return fmt.Sprintf("Stage %d", seq)
	}

	tc := in.toolchain()
	serviceKey := firstNonEmpty(strings.TrimSpace(in.ServiceKey), "service")
	version := firstNonEmpty(strings.TrimSpace(in.Version), "v0.0.0")
	env := firstNonEmpty(strings.TrimSpace(in.Env), "prd")
	branch := firstNonEmpty(strings.TrimSpace(in.Branch), "master")
	image := buildImage(in.Image, in.ImageRepo, serviceKey, version)
	namespace := firstNonEmpty(strings.TrimSpace(in.Namespace), "<namespace>")
	workload := firstNonEmpty(strings.TrimSpace(in.Deployment), "<workload>")
	container := firstNonEmpty(strings.TrimSpace(in.Container), "*")
	group := firstNonEmpty(strings.TrimSpace(in.AnsibleGroup), "{{hosts}}")
	healthURL := strings.TrimSpace(in.HealthURL)
	repoURL := firstNonEmpty(strings.TrimSpace(in.RepoURL), "<repo_url>")
	dockerfile := firstNonEmpty(strings.TrimSpace(in.DockerfilePath), "Dockerfile")
	artifactType := strings.TrimSpace(in.ArtifactType)
	if artifactType == "" {
		artifactType = deploy.ArtifactImage
	}
	artifact := strings.TrimSpace(in.Artifact)
	if artifact == "" && (artifactType == deploy.ArtifactJar || artifactType == deploy.ArtifactWar) {
		artifact = serviceKey + "-" + version + "." + artifactType
	}

	var b strings.Builder
	write := func(text string) { b.WriteString(text) }
	writef := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	writef("# 由发布平台按服务配置生成：%s · %s · %s · %s\n", serviceKey, env,
		targetLabel(targetType, namespace, workload, group), version)
	write("# 该服务未绑定 Jenkins，本次发布全部由平台内执行，与 Jenkins 无关。\n")
	writef("# 语言：%s —— %s\n", tc.Label, tc.BuildNote)
	write("# 需在服务端开启 PLATFORM_BUILD=kaniko；构建动作 = 在目标集群创建 Kaniko Job。\n\n")

	// 阶段 1：校验。
	writef("## 阶段 1 · %s\n", stageName(1))
	write("#   平台校验版本号、目标存在性与镜像地址合法性，不合法直接失败，不产生任何集群变更。\n")
	writef("version=%s      # 必须非空\n", version)
	if artifactType == deploy.ArtifactImage {
		writef("image=%s\n", image)
	} else {
		writef("artifact=%s\n", artifact)
	}
	writef("env=%s\n\n", env)

	// 阶段 2：构建。
	writef("## 阶段 2 · %s\n", stageName(2))
	if in.SkipBuild {
		write("##   跳过构建（复用已有制品）：只核对目标镜像 tag 已存在于仓库。\n")
		writef("docker manifest inspect %s > /dev/null\n\n", image)
	} else if targetType == deploy.TypeK8s {
		write("##   平台创建一个 Kaniko 构建 Job（命名空间 ci），不使用 Jenkins：\n")
		write("##     initContainer  clone   ：git clone --depth 1 --branch <branch> <repo> /workspace\n")
		writef("##     initContainer  compile ：%s，镜像 %s（与 Jenkinsfile 的构建阶段同一件事）\n",
			tc.Label, tc.Image)
		write("##     container      kaniko  ：按 Dockerfile 构建并推送镜像\n")
		writef("git clone --depth 1 --branch %s \\\n", branch)
		writef("    https://<git-credential>@%s /workspace\n", strings.TrimPrefix(strings.TrimPrefix(repoURL, "https://"), "http://"))
		for _, cmd := range tc.CompileCmds {
			writef("cd /workspace && %s\n", cmd)
		}
		writef("/kaniko/executor \\\n")
		writef("    --context=dir:///workspace \\\n")
		writef("    --dockerfile=%s \\\n", dockerfile)
		writef("    --destination=%s \\\n", image)
		write("    --cache=true --compressed-caching=false --image-download-retry=3\n")
		write("##   编译产物留在 workspace，Dockerfile 只 COPY 产物、不重复编译。\n")
		write("##   构建日志通过 K8s API 实时回传到发布详情页（SSE），Job 结束即删除。\n\n")
	} else {
		write("##   虚拟机目标：平台在发布服务所在主机执行 docker build，不使用 Jenkins。\n")
		writef("sh -c '%s'\n", strings.Join(tc.CompileCmds, " && "))
		writef("docker build -t %s .\n", image)
		writef("docker push %s\n\n", image)
	}

	if targetType == deploy.TypeK8s {
		// 阶段 3：改镜像。
		// kubectl set image 要求容器名是真实名字，* 只是 Jenkinsfile 里的通配写法，
		// 平台脚本里不能照抄，未知时用占位符。
		containerName := container
		if containerName == "*" {
			containerName = "<container>"
		}
		writef("## 阶段 3 · %s\n", stageName(3))
		write("##   首次发布时 workload 还不存在，平台会按目标配置先创建再改镜像。\n")
		if in.DryRun {
			writef("echo '[预演] kubectl -n %s set image deployment/%s %s=%s'\n\n", namespace, workload, containerName, image)
		} else {
			writef("kubectl -n %s set image deployment/%s %s=%s\n\n", namespace, workload, containerName, image)
		}

		// 阶段 4：等滚动。
		writef("## 阶段 4 · %s\n", stageName(4))
		writef("kubectl -n %s rollout status deployment/%s --timeout=300s\n\n", namespace, workload)

		// 阶段 5：健康检查。
		writef("## 阶段 5 · %s\n", stageName(5))
		writef("kubectl -n %s get deploy %s -o jsonpath='{.spec.template.spec.containers[*].image}'\n", namespace, workload)
		writef("kubectl -n %s rollout status deployment/%s --timeout=120s\n", namespace, workload)
		write("##   以集群里实际运行的镜像为准：确认新 tag 真的接管了副本。\n")
	} else {
		// 阶段 3：下发制品与配置。
		writef("## 阶段 3 · %s\n", stageName(3))
		if in.DryRun {
			writef("echo '[预演] 下发到主机分组 %s'\n\n", group)
		} else {
			writef("##   平台按主机分组 %s SSH 下发制品与配置。\n\n", group)
		}

		// 阶段 4：分批重启。
		writef("## 阶段 4 · %s\n", stageName(4))
		write("##   一台一台重启，保证发布过程中始终有实例在服务。\n")
		writef("systemctl restart %s    # 逐台执行\n\n", serviceKey)

		// 阶段 5：健康检查。
		writef("## 阶段 5 · %s\n", stageName(5))
		if healthURL == "" {
			write("##   未配置健康检查地址，跳过探活（建议在服务目录补上）。\n")
		} else {
			writef("curl -fsS --max-time 10 %s > /dev/null\n", healthURL)
		}
	}

	return b.String()
}

func targetLabel(targetType, namespace, workload, group string) string {
	if targetType == deploy.TypeK8s {
		return fmt.Sprintf("K8s %s/%s", namespace, workload)
	}
	return "虚拟机 " + group
}

// splitImageRef 把镜像地址拆成仓库 / 项目 / 名字 / tag。
//
// 只在渲染脚本时用来填 HARBOR_HOST、IMAGE_NAME 这些常量：
// 形如 host/project/name:tag，段数不足时缺的部分留空，由调用方兜底。
func splitImageRef(image string) (host, project, name, tag string) {
	ref := strings.TrimSpace(image)
	if ref == "" {
		return "", "", "", ""
	}
	// tag 只可能出现在最后一段的冒号后面（前面若有冒号是端口号）。
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		tag = ref[i+1:]
		ref = ref[:i]
	}
	parts := strings.Split(ref, "/")
	switch len(parts) {
	case 1:
		name = parts[0]
	case 2:
		// 两段式有两种意思：host/name（带域名或端口）与 project/name（Docker Hub 风格）。
		// 靠第一段长得像不像域名来分，否则 harbor.pcxx.internal/order-api 会被当成
		// 「项目 harbor.pcxx.internal 下的 order-api」。
		if looksLikeRegistry(parts[0]) {
			host, name = parts[0], parts[1]
		} else {
			project, name = parts[0], parts[1]
		}
	default:
		host = parts[0]
		project = parts[1]
		name = parts[len(parts)-1]
	}
	return host, project, name, tag
}

// looksLikeRegistry 判断一段字符串是不是镜像仓库地址（含域名点或端口）。
func looksLikeRegistry(segment string) bool {
	return strings.ContainsAny(segment, ".:") || segment == "localhost"
}

// buildArgsFor 返回这次构建要传给 kaniko 的 --build-arg。
//
// 默认补一个 BASE_IMAGE 指向内网 Harbor 的运行基础镜像：这套环境的构建机没有外网，
// Dockerfile 的 `FROM ${BASE_IMAGE:-...}` 一旦没被覆盖就会去拉公网镜像直到超时
// （实测 5 分钟毫无进展）。基础镜像随语言的工具链配置走，Java→ci-jre、Node→ci-nginx……
// 服务自己配了同名参数就尊重服务的配置。
// Dockerfile 若压根不用 ARG BASE_IMAGE，多传一个只会在日志里留一条 warning。
func buildArgsFor(tc Toolchain, harborHost string, configured map[string]string) map[string]string {
	out := make(map[string]string, len(configured)+1)
	for k, v := range configured {
		out[k] = v
	}
	if out["BASE_IMAGE"] != "" || harborHost == "" || strings.HasPrefix(harborHost, "<") {
		return out
	}
	if tc.BaseImage != "" {
		out["BASE_IMAGE"] = ciImage(tc.BaseImage, harborHost+"/demo")
	}
	return out
}

// ciImage 把工具链里配的镜像拼成脚本可用的引用。
//
// 规则：含 "/" 视为完整地址（可以指向别的仓库），否则按 Harbor 的项目前缀补齐。
// 这样「ci-maven:3.9-temurin-17」这类短名和「192.168.2.102/demo/ci-maven:17」这类
// 完整地址都能直接填，不需要为新旧两种写法各维护一套配置。
func ciImage(image, registry string) string {
	image = strings.TrimSpace(image)
	if image == "" || strings.Contains(image, "/") {
		return image
	}
	return strings.TrimSuffix(registry, "/") + "/" + image
}

// buildImage 决定本次要推送的完整镜像地址。
//
// 三层兜底，越靠前越权威：
//  1. 调用方给了完整 image（含 tag）：直接用；
//  2. 只给了镜像仓库（自动版本模式下前端拿不到最终 tag）：拼上本次版本；
//  3. 都没有：用 <harbor> 占位，让脚本显式暴露「仓库没配」。
//
// 第 3 条以前是硬编码 harbor.pcxx.internal，用户实际 Harbor 是 192.168.0.102，
// 复制出去就是往一个不存在的仓库推。宁可显示占位符，也不编一个看似真实的地址。
func buildImage(image, imageRepo, serviceKey, version string) string {
	if v := strings.TrimSpace(image); v != "" {
		return v
	}
	if repo := strings.TrimSpace(imageRepo); repo != "" {
		return strings.TrimSuffix(repo, "/") + ":" + version
	}
	return "<harbor>/demo/" + serviceKey + ":" + version
}

// sortedKeys 让 build-arg 的输出顺序稳定：同一份配置每次渲染得到同一份脚本，
// 否则 diff 里全是无意义的重排。
func sortedKeys(m map[string]string) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// parseBuildArgs 解析服务里存的构建参数（JSON 数组，形如 ["K=V","A=B"]）。
// 格式不合法时返回空 map：参数只是锦上添花，不该让脚本渲染整体失败。
func parseBuildArgs(raw string) map[string]string {
	out := map[string]string{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out
	}
	var items []string
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		// 兼容手写的逗号/换行分隔写法。
		items = strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == '\n' || r == ';'
		})
	}
	for _, item := range items {
		k, v, found := strings.Cut(strings.TrimSpace(item), "=")
		if !found {
			continue
		}
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		out[k] = strings.TrimSpace(v)
	}
	return out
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

<script setup lang="ts">
/**
 * 发布弹窗 —— 一个服务就是一条 Jenkins 流水线。
 *
 * 两种入口，两种形态：
 *   新建发布：选服务/环境/目标类型 + 本次参数（版本、命名空间、服务名称）
 *             + 「Pipeline 脚本」折叠（Jenkinsfile，按参数实时生成）
 *   立即发布：项目已经发布过，坐标与镜像都沿用上次，只让人确认
 *             版本 / 命名空间 / 服务名称，不展示任何其它配置
 */
import { computed, reactive, ref, watch } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage } from 'element-plus'
import { request } from '@/lib/api'
import type {
  DeployTarget, DeployTargetType, HostOverview, K8sCluster, K8sOptions,
  RegistryOptions, Release, Service,
} from '@/lib/types'

const props = defineProps<{
  modelValue: boolean
  /** 传了表示「立即发布」：以该发布单为模板，自动放行。 */
  releaseId?: string
  /** 预选服务（服务目录点发布时带过来）。 */
  serviceId?: string
  env?: string
}>()

const emit = defineEmits<{
  'update:modelValue': [value: boolean]
  deployed: [release: Release]
}>()

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})
const isRedeploy = computed(() => Boolean(props.releaseId))

const queryClient = useQueryClient()
const VERSION_RE = /^v?\d+\.\d+\.\d+([-+][\w.]+)?$/
const CMD_PLACEHOLDER = 'docker pull {{image}} && docker rm -f {{service}} || true && docker run -d --name {{service}} {{image}}'
const CMD_JAR = 'curl -fsSL -o /opt/{{service}}/{{service}}-{{version}}.jar "{{artifact}}" && sudo systemctl restart {{service}}'
const CMD_WAR = 'curl -fsSL -o /opt/tomcat/webapps/{{service}}.war "{{artifact}}" && sudo systemctl restart tomcat'
// 占位符说明用常量拼，避免模板里的双大括号被 Vue 当成插值解析。
const VAR_HINT = '占位符：' + ['{{image}}', '{{artifact}}', '{{service}}', '{{version}}', '{{env}}', '{{port}}'].join(' ')

const cmdPlaceholder = computed(() =>
  form.artifactType === 'jar' ? CMD_JAR : form.artifactType === 'war' ? CMD_WAR : CMD_PLACEHOLDER,
)
// 提示里要展示 {{artifact}} 字面量：用常量拼，避免在插值表达式里再出现双大括号。
const ARTIFACT_HINT = '制品地址可为 URL 或文件名，部署命令用 {{artifact}} 占位；版本号用于归档与审计'

const form = reactive({
  serviceId: '',
  env: 'prod',
  targetType: 'vm' as DeployTargetType,
  version: '',
  branch: 'master',
  dryRun: true,
  skipBuild: false,
  // K8s
  clusterId: '',
  namespace: '',
  deployment: '',
  container: '',
  // 虚拟机
  hostIds: [] as string[],
  deployCmd: '',
  restartCmd: '',
  healthUrl: '',
  // 镜像
  imageRepo: '',
  imageTag: '',
  registryId: '',
  imageTouched: false,
  // 虚拟机非镜像部署（jar / war 包）
  artifactType: 'image' as 'image' | 'jar' | 'war',
  artifact: '',
  // 灰度放量（百分比序列，逗号分隔输入，如 "10,50,100"）
  grayWeights: '',
  // 多级会签链（级名，逗号分隔输入，如 "运营审批,安全审批"）
  approvalChain: '',
})

const scriptOpen = ref(false)
const vmTargetOpen = ref(false)
const busy = ref(false)
const appliedTemplateId = ref('')
const envTouched = ref(false)

// ── 基础数据 ────────────────────────────────────────────────
const { data: services } = useQuery({
  queryKey: ['publish-services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
  enabled: computed(() => visible.value),
})

const { data: clusters } = useQuery({
  queryKey: ['publish-clusters'],
  queryFn: () => request<{ items: K8sCluster[] }>('/api/k8s/clusters'),
  enabled: computed(() => visible.value && form.targetType === 'k8s'),
  retry: false,
})

const { data: k8sOptions, isFetching: k8sLoading } = useQuery({
  queryKey: ['publish-k8s-options', () => form.clusterId],
  queryFn: () => request<K8sOptions>(`/api/k8s/clusters/${form.clusterId}/options`),
  enabled: computed(() => visible.value && Boolean(form.clusterId)),
  retry: false,
})

const { data: hostData } = useQuery({
  queryKey: ['publish-hosts'],
  queryFn: () => request<HostOverview>('/api/hosts'),
  enabled: computed(() => visible.value && form.targetType === 'vm'),
  retry: false,
})

const { data: registryOptions } = useQuery({
  queryKey: ['registry-options'],
  queryFn: () => request<RegistryOptions>('/api/registries/options'),
  enabled: computed(() => visible.value),
  retry: false,
})

const selectedService = computed(() =>
  services.value?.items.find((s) => s.id === form.serviceId) ?? null,
)
const envOptions = computed(() => {
  const envs = selectedService.value?.targets.map((t) => t.env) ?? []
  return envs.length ? envs : ['prod', 'staging', 'test']
})

// 该服务的历史发布：既用来给版本号做候选，也用来兜底继承目标。
const { data: history } = useQuery({
  queryKey: ['publish-history', () => form.serviceId, () => form.env],
  queryFn: () => request<{ items: Release[] }>(
    `/api/releases?serviceId=${encodeURIComponent(form.serviceId)}&env=${encodeURIComponent(form.env)}&limit=20`,
  ),
  enabled: computed(() => visible.value && Boolean(form.serviceId && form.env)),
  retry: false,
})

// ── 模板（上一次发布）───────────────────────────────────────
const { data: templateData, isFetching: templateLoading } = useQuery({
  queryKey: computed(() => ['publish-template', props.releaseId ?? '', form.serviceId, form.env]),
  queryFn: () => props.releaseId
    ? request<{ release: Release }>(`/api/releases/${props.releaseId}`)
    : request<{ release: Release }>(
      `/api/releases/latest?serviceId=${encodeURIComponent(form.serviceId)}&env=${encodeURIComponent(form.env)}`,
    ),
  enabled: computed(() => visible.value && Boolean(props.releaseId || (form.serviceId && form.env))),
  retry: false,
})
const template = computed(() => templateData.value?.release ?? null)

// ── K8s 坐标 ────────────────────────────────────────────────
const namespaces = computed(() =>
  (k8sOptions.value?.namespaces ?? []).map((n) => n.name)
    .filter((name) => !name.startsWith('kube-')),
)
const deployments = computed(() =>
  (k8sOptions.value?.deployments ?? []).filter((d) => !form.namespace || d.namespace === form.namespace),
)
const currentDeployment = computed(() =>
  deployments.value.find((d) => d.name === form.deployment) ?? null,
)

/** 拆分 host:5000/proj/app:v1.2.3 —— 端口里的冒号不算 tag 分隔符。 */
function splitImage(ref: string) {
  const value = (ref ?? '').trim()
  const slash = value.lastIndexOf('/')
  const idx = value.lastIndexOf(':')
  if (idx > slash) return { repo: value.slice(0, idx), tag: value.slice(idx + 1) }
  return { repo: value, tag: '' }
}

/** 完整镜像地址：repo + tag。tag 空则退回归档版本号。 */
const image = computed(() => {
  const repo = form.imageRepo.trim()
  const tag = form.imageTag.trim() || form.version.trim()
  if (!repo) return ''
  return `${repo.replace(/\/+$/, '')}:${tag || 'latest'}`
})

const versionOptions = computed(() => {
  const set = new Set<string>()
  if (template.value?.version) set.add(template.value.version)
  for (const item of history.value?.items ?? []) {
    if (item.version) set.add(item.version)
  }
  const tag = currentDeployment.value ? splitImage(currentDeployment.value.image).tag : ''
  if (tag && VERSION_RE.test(tag)) set.add(tag)
  return [...set].slice(0, 24)
})

/** 虚拟机首次发布（或上次没配命令）时，必须先把主机与命令补齐。 */
const needsVmTarget = computed(() =>
  !isRedeploy.value
  && form.targetType === 'vm'
  && (!template.value || template.value.targetType !== 'vm' || !form.deployCmd || vmTargetOpen.value),
)

// ── Pipeline 脚本 ───────────────────────────────────────────
// 脚本由后端按当前参数渲染：界面看到的 stage，就是平台上会跑的 5 个阶段。
const scriptParams = computed(() => ({
  serviceId: form.serviceId,
  env: form.env,
  targetType: form.targetType,
  version: form.version.trim(),
  branch: form.branch.trim(),
  image: image.value,
  namespace: form.namespace,
  deployment: form.deployment,
  container: form.container,
  artifactType: form.artifactType,
  artifact: form.artifact,
  skipBuild: form.skipBuild || isRedeploy.value ? 'true' : 'false',
  dryRun: form.dryRun ? 'true' : 'false',
}))

const { data: scriptData, isFetching: scriptLoading } = useQuery({
  queryKey: ['publish-script', scriptParams],
  queryFn: () => {
    const qs = new URLSearchParams()
    for (const [key, value] of Object.entries(scriptParams.value)) {
      if (value) qs.set(key, value)
    }
    return request<{ script: string }>(`/api/releases/pipeline-script?${qs.toString()}`)
  },
  enabled: computed(() => visible.value && !isRedeploy.value && Boolean(form.serviceId && form.env)),
  retry: false,
})

/** 平台按当前参数生成的默认脚本（只读，是「恢复默认」的目标）。 */
const generatedScript = computed(() => scriptData.value?.script ?? '')
/** 用户可编辑的脚本：优先继承模板里上次自定义的，否则用平台生成。 */
const scriptTouched = ref(false)
const customScript = ref('')
const defaultScript = computed(() => {
  const custom = template.value?.pipeline?.trim()
  return custom || generatedScript.value
})
watch(defaultScript, (value) => {
  if (!scriptTouched.value) customScript.value = value
})

function onScriptInput() {
  scriptTouched.value = true
}

function restoreScript() {
  customScript.value = generatedScript.value
  scriptTouched.value = true
  ElMessage.success('已恢复为平台生成的默认脚本')
}

async function copyScript() {
  if (!customScript.value) return
  try {
    await navigator.clipboard.writeText(customScript.value)
    ElMessage.success('Jenkinsfile 已复制')
  } catch {
    ElMessage.warning('浏览器拒绝写入剪贴板，请手动全选复制')
  }
}

// ── 联动 ────────────────────────────────────────────────────
function autoImageRepo(serviceKey: string, registryId: string) {
  if (!serviceKey || !registryId) return
  void request<{ imageRepo: string }>(
    `/api/registries/${registryId}/image-repo?service=${encodeURIComponent(serviceKey)}`,
  ).then((res) => {
    if (!form.imageTouched) form.imageRepo = res.imageRepo
  }).catch(() => {
    // 仓库不可达不该挡住填表：地址保持空，后端会用默认制品库兜底。
  })
}

/** 把上次发布的配置灌进来；只在模板变化时执行一次，避免覆盖用户的手改。 */
function applyTemplate(t: Release) {
  if (appliedTemplateId.value === t.id) return
  appliedTemplateId.value = t.id
  // 立即发布沿用模板的目标类型；新建发布让用户自由选择，不被历史锁定——
  // 否则服务上次发的是 K8s，弹窗一打开就停在 K8s，看不到「目标主机 / 部署命令」。
  if (isRedeploy.value) form.targetType = t.targetType
  // 新建发布一律从预演开始：真实执行必须是这一次显式选的。
  form.dryRun = isRedeploy.value ? t.dryRun : true
  // 立即发布复用镜像；新建发布默认完整走一次构建。
  form.skipBuild = isRedeploy.value
  form.branch = t.branch || 'master'
  form.container = t.target.container ?? ''
  if (t.registryId) form.registryId = t.registryId
  if (t.target.imageRepo) form.imageRepo = t.target.imageRepo
  else if (t.image) form.imageRepo = splitImage(t.image).repo
  form.imageTag = splitImage(t.image).tag
  form.imageTouched = false

  if (form.targetType === 'k8s') {
    form.clusterId = t.target.clusterId || form.clusterId
    form.namespace = t.target.namespace ?? ''
    form.deployment = t.target.deployment ?? ''
  } else {
    form.hostIds = [...(t.target.hostIds ?? [])]
    form.deployCmd = t.target.deployCmd ?? ''
    form.restartCmd = t.target.restartCmd ?? ''
    form.healthUrl = t.target.healthUrl ?? ''
    form.artifactType = (t.target.artifactType as 'image' | 'jar' | 'war')
      || (selectedService.value?.artifactType as 'image' | 'jar' | 'war')
      || 'image'
    form.artifact = t.target.artifact ?? ''
    form.version = t.version
    if (!form.imageTag) form.imageTag = t.version
  }
  if (!form.version) form.version = t.version
}

function reset() {
  appliedTemplateId.value = ''
  envTouched.value = false
  scriptOpen.value = false
  vmTargetOpen.value = false
  form.serviceId = props.serviceId ?? ''
  form.env = props.env ?? ''
  form.targetType = 'vm'
  form.version = ''
  form.branch = 'master'
  form.dryRun = true
  form.skipBuild = isRedeploy.value
  form.clusterId = ''
  form.namespace = ''
  form.deployment = ''
  form.container = ''
  form.hostIds = []
  form.deployCmd = ''
  form.restartCmd = ''
  form.healthUrl = ''
  form.imageRepo = ''
  form.imageTag = ''
  form.registryId = ''
  form.imageTouched = false
  form.artifactType = 'image'
  form.artifact = ''
  form.grayWeights = ''
  form.approvalChain = ''
  customScript.value = ''
  scriptTouched.value = false
}

// 打开弹窗：先把服务/环境定下来，其余等模板与选项到达后补。
watch(
  () => props.modelValue,
  (open) => {
    if (!open) return
    reset()
    const list = services.value?.items ?? []
    if (!form.serviceId) form.serviceId = list[0]?.id ?? ''
    const svc = list.find((s) => s.id === form.serviceId)
    if (!form.env) form.env = svc?.targets[0]?.env ?? 'prod'
  },
)

// 服务列表晚到（首次打开）时补选默认服务。
watch(services, (value) => {
  if (!visible.value || !value?.items.length) return
  if (!form.serviceId) {
    form.serviceId = props.serviceId ?? value.items[0].id
    const svc = value.items.find((s) => s.id === form.serviceId)
    if (!form.env) form.env = svc?.targets[0]?.env ?? 'prod'
    form.artifactType = (svc?.artifactType as 'image' | 'jar' | 'war') || 'image'
  }
})

// 模板到达后统一回填。
watch(template, (t) => {
  if (!visible.value || !t) return
  if (!form.serviceId) form.serviceId = t.serviceId
  if (!envTouched.value) form.env = t.env
  applyTemplate(t)
})

// 服务/环境切换：清掉继承字段，等新模板再填，避免拿上个服务的坐标发到别的环境。
function onServiceChange() {
  appliedTemplateId.value = ''
  const svc = selectedService.value
  if (svc && !svc.targets.some((t) => t.env === form.env)) {
    form.env = svc.targets[0]?.env ?? 'prod'
  }
  form.version = ''
  form.imageTag = ''
  form.hostIds = []
  form.deployCmd = ''
  form.restartCmd = ''
  form.healthUrl = ''
  form.namespace = ''
  form.deployment = ''
  // 部署方式跟随服务默认（镜像 / JAR / WAR），用户仍可在表单里改。
  form.artifactType = (svc?.artifactType as 'image' | 'jar' | 'war') || 'image'
  form.artifact = ''
  const key = svc?.key
  if (key && form.registryId) autoImageRepo(key, form.registryId)
}

function onEnvChange() {
  envTouched.value = true
  appliedTemplateId.value = ''
  form.version = ''
  form.imageTag = ''
}

watch(() => form.targetType, (type) => {
  if (type !== 'k8s') return
  // 首次切到 K8s 时给一个可用默认：唯一集群直接选上，命名空间取集群默认值。
  if (!form.clusterId) form.clusterId = clusters.value?.items[0]?.id ?? ''
})

watch(clusters, (value) => {
  if (form.targetType !== 'k8s' || form.clusterId) return
  form.clusterId = form.clusterId || value?.items[0]?.id || ''
})

watch(k8sOptions, (value) => {
  if (!value) return
  if (!form.namespace) form.namespace = value.defaultNamespace || value.namespaces[0]?.name || ''
})

// 这些联动只在「用户主动切换」时执行，不能用 watch：
// 回填模板时是代码在改同一批字段，watch 会在微任务里把刚填好的命名空间/服务名清掉。
function onClusterChange() {
  form.namespace = ''
  form.deployment = ''
}

function onNamespaceChange() {
  // 换命名空间后旧服务名多半不在这个空间里，清掉免得发到不存在的负载。
  if (form.deployment && !deployments.value.some((d) => d.name === form.deployment)) {
    form.deployment = ''
  }
}

function onRegistryChange() {
  const key = selectedService.value?.key
  if (key && form.registryId) {
    form.imageTouched = false
    autoImageRepo(key, form.registryId)
  }
}

// 选中服务名后，把「当前镜像」的 tag 与版本作为默认值。
watch(currentDeployment, (dep) => {
  if (!dep) return
  const tag = splitImage(dep.image).tag
  if (!tag) return
  if (!form.imageTag) form.imageTag = tag
  if (!form.version && VERSION_RE.test(tag)) form.version = tag
})

// 默认镜像仓库就位后，按服务名生成镜像地址。
watch([registryOptions, () => selectedService.value?.key], ([options, key]) => {
  if (!visible.value) return
  if (!form.registryId && options?.defaultId) form.registryId = options.defaultId
  if (!form.imageRepo && key && form.registryId) autoImageRepo(key, form.registryId)
})

// 版本号是这次发布的主参数：没手改镜像时，镜像 tag 跟随版本号。
// 例外是 K8s 的立即发布：镜像沿用上次（tag 可能是 latest），不能被归档版本号改掉。
watch(() => form.version, (version) => {
  if (form.imageTouched) return
  if (isRedeploy.value && form.targetType === 'k8s') return
  form.imageTag = version
})

// ── 提交 ────────────────────────────────────────────────────
function buildTarget(): DeployTarget {
  if (form.targetType === 'k8s') {
    return {
      type: 'k8s',
      clusterId: form.clusterId,
      namespace: form.namespace,
      deployment: form.deployment,
      container: form.container.trim() || undefined,
      imageRepo: form.imageRepo.trim() || undefined,
      registryId: form.registryId || undefined,
    }
  }
  const common = {
    type: 'vm' as const,
    hostIds: [...form.hostIds],
    deployCmd: form.deployCmd.trim(),
    restartCmd: form.restartCmd.trim(),
    healthUrl: form.healthUrl.trim(),
  }
  // 镜像部署走镜像仓库；jar / war 部署走制品包，不再要求镜像地址。
  if (form.artifactType === 'image') {
    return {
      ...common,
      imageRepo: form.imageRepo.trim() || undefined,
      registryId: form.registryId || undefined,
    }
  }
  return {
    ...common,
    artifactType: form.artifactType,
    artifact: form.artifact.trim() || undefined,
  }
}

async function submit() {
  if (!form.serviceId) {
    ElMessage.warning('请选择服务')
    return
  }
  if (form.targetType === 'k8s') {
    if (!form.clusterId) {
      ElMessage.warning('还没有可用的 K8s 集群，请先去「K8s 集群」模块纳管')
      return
    }
    if (!form.namespace) {
      ElMessage.warning('请选择命名空间')
      return
    }
    if (!form.deployment) {
      ElMessage.warning('请选择服务名称（Deployment）')
      return
    }
  }
  if (!VERSION_RE.test(form.version.trim())) {
    ElMessage.warning('版本号需形如 v1.4.2 或 1.4.2')
    return
  }
  if (form.targetType === 'vm' && !form.dryRun && (!form.hostIds.length || !form.deployCmd.trim())) {
    ElMessage.warning('真实执行到虚拟机需要至少一台主机和部署命令')
    vmTargetOpen.value = true
    return
  }

  busy.value = true
  const target = buildTarget()
  // 灰度序列：逗号分隔的百分比，清洗后传给后端；会签链：逗号分隔的级名。
  const grayWeights = form.grayWeights
    .split(/[,，\s]+/)
    .map((s) => parseInt(s, 10))
    .filter((n) => Number.isFinite(n) && n > 0 && n <= 100)
  const approvalChain = form.approvalChain
    .split(/[,，]/)
    .map((s) => s.trim())
    .filter(Boolean)
  try {
    const release = props.releaseId
      ? (await request<{ release: Release }>(`/api/releases/${props.releaseId}/redeploy`, {
        method: 'POST',
        body: {
          version: form.version.trim(),
          image: image.value || undefined,
          target,
          registryId: form.registryId || undefined,
          dryRun: form.dryRun,
          skipBuild: form.skipBuild,
          // 用户改过脚本才落库：没改则沿用模板（立即发布）或平台默认（新建）。
          pipeline: scriptTouched.value ? customScript.value : undefined,
        },
      })).release
      : (await request<{ release: Release }>('/api/releases', {
        method: 'POST',
        body: {
          serviceId: form.serviceId,
          env: form.env,
          version: form.version.trim(),
          branch: form.branch.trim() || 'master',
          image: image.value || undefined,
          target,
          dryRun: form.dryRun,
          skipBuild: form.skipBuild,
          pipeline: scriptTouched.value ? customScript.value : '',
          grayWeights,
          approvalChain,
        },
      })).release

    ElMessage.success('发布单已提交，等待审批')
    visible.value = false
    void queryClient.invalidateQueries({ queryKey: ['releases'] })
    emit('deployed', release)
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '提交失败')
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <el-dialog
    v-model="visible"
    :title="isRedeploy ? '立即发布' : '新建发布'"
    :width="isRedeploy ? '560px' : '800px'"
    destroy-on-close
    class="publish-dialog"
  >
    <div v-loading="templateLoading">
      <!-- 头部：新建时可选服务/环境/目标；立即发布只显示固定的那一个 -->
      <div class="head-row">
        <template v-if="!isRedeploy">
          <div class="svc-pick">
            <el-select v-model="form.serviceId" filterable placeholder="选择服务" class="svc-select" @change="onServiceChange">
              <el-option
                v-for="svc in services?.items ?? []"
                :key="svc.id"
                :label="`${svc.name}（${svc.key}）`"
                :value="svc.id"
              />
            </el-select>
            <el-select v-model="form.env" style="width: 110px" @change="onEnvChange">
              <el-option v-for="e in envOptions" :key="e" :label="e" :value="e" />
            </el-select>
          </div>
          <el-radio-group v-model="form.targetType" class="target-switch">
            <el-radio-button label="k8s">K8s 集群</el-radio-button>
            <el-radio-button label="vm">虚拟机</el-radio-button>
          </el-radio-group>
        </template>
        <template v-else>
          <div class="svc-fixed">
            <span class="svc-name">{{ selectedService?.name ?? template?.serviceName }}</span>
            <span class="mono svc-key">{{ selectedService?.key ?? template?.serviceKey }}</span>
            <el-tag size="small" effect="plain">{{ form.env }}</el-tag>
            <el-tag size="small" type="info" effect="plain">{{ form.targetType === 'k8s' ? 'K8s' : '虚拟机' }}</el-tag>
          </div>
        </template>
      </div>

      <!-- 本次参数：只放这次真正会变的 -->
      <div class="param-box">
        <div class="param-grid" :class="{ 'three-col': form.targetType === 'k8s' }">
          <div class="field">
            <span class="field-label">版本</span>
            <el-select
              v-model="form.version"
              filterable
              allow-create
              default-first-option
              placeholder="如 v1.4.2"
              style="width: 100%"
            >
              <el-option v-for="v in versionOptions" :key="v" :label="v" :value="v" />
            </el-select>
          </div>

          <div v-if="form.targetType !== 'k8s'" class="field">
            <span class="field-label">发布到</span>
            <div class="summary-text">
              <template v-if="needsVmTarget">
                <span class="muted">首次发布，需填写下方目标主机与部署命令</span>
              </template>
              <template v-else>
                {{ form.hostIds.length ? `${form.hostIds.length} 台主机` : (template?.target.ansibleGroup ? `主机组 ${template.target.ansibleGroup}` : '沿用上次目标') }}
                <span class="muted">· 命令已配置</span>
              </template>
            </div>
          </div>

          <template v-if="form.targetType === 'k8s'">
            <div class="field">
              <span class="field-label">命名空间</span>
              <el-select
                v-model="form.namespace"
                filterable
                allow-create
                :loading="k8sLoading"
                placeholder="选择命名空间"
                style="width: 100%"
                @change="onNamespaceChange"
              >
                <el-option v-for="ns in namespaces" :key="ns" :label="ns" :value="ns" />
              </el-select>
            </div>
            <div class="field">
              <span class="field-label">服务名称</span>
              <el-select
                v-model="form.deployment"
                filterable
                allow-create
                :disabled="!form.namespace"
                placeholder="选择 Deployment"
                style="width: 100%"
              >
                <el-option v-for="d in deployments" :key="d.name" :label="d.name" :value="d.name" />
              </el-select>
            </div>
          </template>
        </div>

        <!-- 部署方式：虚拟机可能是镜像，也可能是 Java 包 -->
        <div v-if="form.targetType !== 'k8s' && !isRedeploy" class="artifact-switch">
          <span class="image-label">部署方式</span>
          <el-radio-group v-model="form.artifactType" size="small">
            <el-radio-button label="image">镜像</el-radio-button>
            <el-radio-button label="jar">JAR 包</el-radio-button>
            <el-radio-button label="war">WAR 包</el-radio-button>
          </el-radio-group>
        </div>

        <!-- 镜像：新建时可换仓库/tag，立即发布沿用上次 -->
        <div v-if="form.targetType === 'k8s' || form.artifactType === 'image'" class="image-row">
          <span class="image-label">镜像</span>
          <template v-if="!isRedeploy">
            <el-input
              v-model="form.imageRepo"
              class="mono repo-input"
              placeholder="registry/项目/服务名"
              @input="form.imageTouched = true"
            />
            <span class="colon">:</span>
            <el-input
              v-model="form.imageTag"
              class="mono tag-input"
              placeholder="tag"
              @input="form.imageTouched = true"
            />
            <el-select
              v-model="form.registryId"
              clearable
              placeholder="仓库"
              class="reg-select"
              @change="onRegistryChange"
            >
              <el-option
                v-for="r in registryOptions?.items ?? []"
                :key="r.id"
                :label="r.name + (r.demo ? '（演示）' : '')"
                :value="r.id"
              />
            </el-select>
          </template>
          <span v-else class="mono image-ref">{{ image || '沿用上次镜像' }}</span>
        </div>

        <!-- 制品：Java 包部署（jar / war），不经过镜像 -->
        <div v-else class="image-row">
          <span class="image-label">{{ form.artifactType.toUpperCase() }}</span>
          <template v-if="!isRedeploy">
            <el-input
              v-model="form.artifact"
              class="mono repo-input"
              :placeholder="`制品下载地址，或文件名（默认 ${selectedService?.key ?? 'service'}-${form.version || 'x.y.z'}.${form.artifactType}）`"
            />
          </template>
          <span v-else class="mono image-ref">{{ form.artifact || `沿用上次 ${form.artifactType} 制品` }}</span>
        </div>

        <div class="image-hint">
          <template v-if="isRedeploy">
            <span class="tiny muted">{{ form.artifactType === 'image' ? '镜像沿用上次发布，如需更换请走「新建发布」' : '制品沿用上次发布，如需更换请走「新建发布」' }}</span>
          </template>
          <template v-else>
            <template v-if="form.targetType === 'k8s' && currentDeployment">
              当前运行：<span class="mono">{{ currentDeployment.image }}</span>
            </template>
            <span class="tiny muted">
              {{ form.artifactType === 'image'
                ? 'tag 留空时跟随版本号；版本号同时用于归档与审计'
                : ARTIFACT_HINT }}
            </span>
          </template>
          <el-checkbox v-if="!isRedeploy" v-model="form.skipBuild" size="small">
            {{ form.artifactType === 'image' ? '跳过构建，复用已有镜像' : '跳过构建，复用已有制品' }}
          </el-checkbox>
          <span v-if="!isRedeploy && !form.skipBuild" class="tiny muted" style="display:block;margin-top:4px">
            平台内构建：{{ form.targetType === 'k8s' ? 'K8s 集群内 Kaniko 构建 Pod' : '本机 docker build（虚拟机部署）' }}，无需外部 Jenkins
          </span>
        </div>

        <div v-if="!isRedeploy && form.targetType === 'k8s' && !clusters?.items?.length" class="param-hint">
          还没有可用的 K8s 集群：先去「K8s 集群」模块添加并测试连通性，再回来发布。
        </div>
        <div v-else-if="!isRedeploy && form.targetType === 'k8s' && (clusters?.items?.length ?? 0) > 1" class="param-hint">
          当前集群：
          <el-select v-model="form.clusterId" size="small" style="width: 180px; margin-left: 6px" @change="onClusterChange">
            <el-option v-for="c in clusters?.items ?? []" :key="c.id" :label="c.name" :value="c.id" />
          </el-select>
        </div>
      </div>

      <!-- 虚拟机：发布到哪台机器（首次发布必须补，之后沿用） -->
      <div v-if="form.targetType === 'vm' && needsVmTarget" class="param-box">
        <div class="box-title">
          发布目标
          <span class="tiny muted">首次发布需要选主机与命令，之后自动沿用</span>
        </div>
        <div class="field block">
          <span class="field-label">目标主机</span>
          <el-select v-model="form.hostIds" multiple filterable placeholder="选择纳管主机（可多选）" style="width: 100%">
            <el-option
              v-for="h in hostData?.items ?? []"
              :key="h.id"
              :label="`${h.name}（${h.ip}）`"
              :value="h.id"
            />
          </el-select>
        </div>
        <div class="field block">
          <span class="field-label">部署命令</span>
          <el-input v-model="form.deployCmd" type="textarea" :rows="2" :placeholder="cmdPlaceholder" />
          <div class="hint">{{ VAR_HINT }}</div>
        </div>
        <div class="param-grid">
          <div class="field">
            <span class="field-label">重启命令（可选）</span>
            <el-input v-model="form.restartCmd" placeholder="留空用 systemctl restart" />
          </div>
          <div class="field">
            <span class="field-label">健康地址（可选）</span>
            <el-input v-model="form.healthUrl" placeholder="http://127.0.0.1:8080/healthz" />
          </div>
        </div>
      </div>

      <!-- 灰度 + 会签：仅新建发布时可配 -->
      <div v-if="!isRedeploy" class="param-box">
        <div class="box-title">
          发布策略
          <span class="tiny muted">可选，留空用默认（全量发布 + 单级审批）</span>
        </div>
        <div class="field block">
          <span class="field-label">灰度放量（百分比序列）</span>
          <el-input
            v-model="form.grayWeights"
            placeholder="如 10,50,100 —— 先放 10% 再 50% 最后全量；留空一次性全量"
          />
          <div class="hint">仅对虚拟机目标生效（按比例分批重启主机）；K8s 由滚动更新天然灰度，此处忽略</div>
        </div>
        <div class="field block">
          <span class="field-label">多级会签（级名序列）</span>
          <el-input
            v-model="form.approvalChain"
            placeholder="如 运营审批,安全审批 —— 逐级审批通过后才发布；留空单级审批"
          />
          <div class="hint">每个级名代表一层审批，会按顺序逐级流转；审批人仍是「审批/管理员」角色</div>
        </div>
      </div>

      <!-- 新建发布：Pipeline 脚本 -->
      <div v-if="!isRedeploy" class="script-box">
        <button type="button" class="script-toggle" @click="scriptOpen = !scriptOpen">
          <el-icon><component :is="scriptOpen ? 'ArrowDown' : 'ArrowRight'" /></el-icon>
          <span>Pipeline 脚本</span>
          <span class="script-tag">Jenkinsfile · 可编辑</span>
          <span class="script-hint">骨架通用、参数随服务实时填充，可按需改写</span>
        </button>

        <div v-if="scriptOpen" class="script-body">
          <div class="script-head">
            <span class="mono">Jenkinsfile</span>
            <span class="script-actions">
              <el-input
                v-if="form.targetType === 'k8s'"
                v-model="form.container"
                size="small"
                placeholder="容器名（留空=全部）"
                style="width: 180px"
              />
              <el-button text size="small" @click="restoreScript">恢复默认</el-button>
              <el-button text size="small" :loading="scriptLoading" @click="copyScript">复制</el-button>
            </span>
          </div>
          <div class="hint script-note">
            骨架（agent / options / post）是通用生产惯例，environment 与 stages 里的值按当前服务、环境、
            目标实时填充；直接改动即可，编辑后的脚本会随这条发布单存档、下次发布沿用。
          </div>
          <textarea
            v-model="customScript"
            v-loading="scriptLoading"
            class="script-code"
            spellcheck="false"
            rows="18"
            placeholder="填写版本、命名空间、服务名称后生成脚本"
            @input="onScriptInput"
          />
        </div>
      </div>
    </div>

    <template #footer>
      <div class="footer">
        <div class="exec">
          <span class="exec-label">执行方式</span>
          <el-radio-group v-model="form.dryRun">
            <el-radio-button :label="true">预演</el-radio-button>
            <el-radio-button :label="false">真实执行</el-radio-button>
          </el-radio-group>
          <span class="hint">
            {{ form.dryRun ? '只打印动作，不连接目标环境' : '会真的更新 K8s 镜像或执行主机命令' }}
          </span>
        </div>
        <div class="footer-actions">
          <el-button @click="visible = false">取消</el-button>
          <el-button type="primary" :loading="busy" @click="submit">
            提交审批
          </el-button>
        </div>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
:global(.publish-dialog .el-dialog__body) {
  max-height: 66vh;
  overflow-y: auto;
  padding-right: 18px;
}

:global(.publish-dialog .el-dialog__footer) {
  border-top: 1px solid var(--line);
  padding-top: 12px;
}

.summary-text {
  min-height: 32px;
  display: flex;
  align-items: center;
  gap: 4px;
  font-size: 13px;
  color: var(--ink);
  padding: 0 2px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.head-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.svc-pick {
  display: flex;
  align-items: center;
  gap: 8px;
  flex: 1 1 320px;
}

.svc-select {
  flex: 1 1 auto;
  min-width: 180px;
}

.svc-fixed {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.svc-name {
  font-size: 15px;
  font-weight: 600;
}

.svc-key {
  font-size: 12px;
  color: var(--ink-3);
}

.target-switch :deep(.el-radio-button__inner) {
  padding: 8px 16px;
}

/* ── 参数卡 ─────────────────────────────────────────────── */

.param-box {
  margin-top: 14px;
  padding: 14px 16px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: #fbfcfe;
}

.box-title {
  display: flex;
  align-items: baseline;
  gap: 8px;
  font-size: 13px;
  font-weight: 600;
  margin-bottom: 10px;
}

.param-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px 16px;
  align-items: start;
  grid-auto-rows: min-content;
}

.param-grid.three-col {
  grid-template-columns: 0.9fr 1fr 1fr;
}

.field {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
  /* 弹窗内容超出视口时 body 会滚动，这里禁止纵向压缩：
     否则 label 与输入框会在 flex 收缩时叠在一起。 */
  flex: 0 0 auto;
}

.field > * {
  flex-shrink: 0;
}

.field.block {
  margin-top: 12px;
}

/* 部署命令下面紧跟的可选字段：与上面的占位符说明拉开一点，避免挤在一起。 */
.field.block + .param-grid {
  margin-top: 14px;
}

.field-label {
  font-size: 12px;
  font-weight: 550;
  color: var(--ink-2);
}

/* ── 镜像行 ─────────────────────────────────────────────── */

.artifact-switch {
  display: flex;
  align-items: center;
  gap: 12px;
  margin-top: 14px;
  padding-top: 12px;
  border-top: 1px dashed var(--line);
}

.artifact-switch :deep(.el-radio-button__inner) {
  padding: 5px 14px;
}

.image-row {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-top: 14px;
  padding-top: 12px;
  border-top: 1px dashed var(--line);
}

.image-label {
  font-size: 12px;
  font-weight: 550;
  color: var(--ink-2);
  flex: 0 0 auto;
}

.repo-input {
  flex: 1 1 auto;
  min-width: 0;
}

.tag-input {
  flex: 0 0 92px;
  width: 92px;
}

.reg-select {
  flex: 0 0 120px;
  width: 120px;
}

.colon {
  color: var(--ink-3);
  font-family: ui-monospace, 'SFMono-Regular', Menlo, Consolas, monospace;
}

.image-ref {
  font-size: 12px;
  color: var(--ink);
  word-break: break-all;
}

.image-hint {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  margin-top: 8px;
  font-size: 12px;
  color: var(--ink-2);
}

.param-hint {
  margin-top: 10px;
  font-size: 12px;
  color: var(--warn);
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
}

/* ── Pipeline 脚本 ──────────────────────────────────────── */

.script-box {
  margin-top: 12px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--surface);
}

.script-toggle {
  display: flex;
  align-items: center;
  gap: 6px;
  width: 100%;
  padding: 10px 14px;
  border: 0;
  background: transparent;
  font-size: 13px;
  font-weight: 550;
  color: var(--ink-2);
  cursor: pointer;
  text-align: left;
}

.script-toggle:hover {
  color: var(--brand);
}

.script-tag {
  padding: 1px 6px;
  border-radius: 4px;
  background: var(--brand-weak, #eef4ff);
  color: var(--brand);
  font-size: 11px;
  font-weight: 500;
}

.script-hint {
  margin-left: auto;
  font-size: 12px;
  font-weight: 400;
  color: var(--ink-3);
}

.script-body {
  padding: 0 14px 12px;
}

.script-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  margin-bottom: 6px;
  font-size: 12px;
  color: var(--ink-3);
}

.script-actions {
  display: flex;
  align-items: center;
  gap: 10px;
}

.script-note {
  margin: 0 0 8px;
}

.script-code {
  margin: 0;
  width: 100%;
  box-sizing: border-box;
  min-height: 320px;
  max-height: 52vh;
  overflow: auto;
  padding: 12px 14px;
  border: 0;
  border-radius: 8px;
  background: #1d2430;
  color: #d7e2f1;
  font-family: ui-monospace, 'SFMono-Regular', Menlo, Consolas, monospace;
  font-size: 12px;
  line-height: 1.65;
  white-space: pre;
  tab-size: 2;
  resize: vertical;
  outline: none;
}

.script-code:focus {
  box-shadow: 0 0 0 2px var(--brand, #3b82f6) inset;
}

/* ── 底部 ───────────────────────────────────────────────── */

.footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  flex-wrap: wrap;
}

.exec {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.exec-label {
  font-size: 12px;
  color: var(--ink-3);
}

.exec :deep(.el-radio-button__inner) {
  padding: 6px 12px;
}

.footer-actions {
  display: flex;
  gap: 8px;
}

.hint {
  font-size: 12px;
  color: var(--ink-3);
  line-height: 1.6;
}

.muted {
  color: var(--ink-3);
}
</style>

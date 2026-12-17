<script setup lang="ts">
/**
 * 发布弹窗 —— 一个服务就是一条 Jenkins 流水线。
 *
 * 两种入口，两种形态：
 *   新建发布：由入口按钮决定目标是 K8s 还是虚拟机，再填服务与本次参数。
 *             首次发布 K8s（集群里还没有同名工作负载）时展示可编辑的
 *             Deployment / StatefulSet YAML，平台按它创建工作负载。
 *   立即发布：项目已经发布过，坐标沿用上次，但镜像 / 制品可以修改，
 *             本质是一次「变更发布」。
 */
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type {
  DeployTarget, DeployTargetType, HostOverview, K8sCluster, K8sOptions,
  RegistryOptions, Release, Service,
} from '@/lib/types'
import { toastError } from '@/lib/toast'

const { t } = useI18n()

const props = defineProps<{
  modelValue: boolean
  /** 传了表示「立即发布」：以该发布单为模板，自动放行。 */
  releaseId?: string
  /** 预选服务（服务目录点发布时带过来）。 */
  serviceId?: string
  env?: string
  /**
   * 新建发布的目标类型。入口按钮已经区分「K8s 发布 / 虚拟机发布」，
   * 传了就不再展示切换控件，避免同一个弹窗里两套入口互相打架。
   */
  mode?: DeployTargetType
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
const fixedMode = computed(() => props.mode ?? null)
// 从服务目录点「发布」时带上 serviceId：标题直接写服务名，
// 避免用户以为打开了一个空白的新建发布。
const presetServiceName = computed(() =>
  (services.value?.items ?? []).find((item) => item.id === props.serviceId)?.name ?? '',
)

const dialogTitle = computed(() => {
  if (isRedeploy.value) return t('publish.redeploy')
  if (props.serviceId && presetServiceName.value) return t('publish.createForService', { name: presetServiceName.value })
  if (fixedMode.value === 'k8s') return t('publish.createK8s')
  if (fixedMode.value === 'vm') return t('publish.createVm')
  return t('publish.create')
})

const queryClient = useQueryClient()
const VERSION_RE = /^v?\d+\.\d+\.\d+([-+][\w.]+)?$/
const CMD_PLACEHOLDER = 'docker pull {{image}} && docker rm -f {{service}} || true && docker run -d --name {{service}} {{image}}'
const CMD_JAR = 'curl -fsSL -o /opt/{{service}}/{{service}}-{{version}}.jar "{{artifact}}" && sudo systemctl restart {{service}}'
const CMD_WAR = 'curl -fsSL -o /opt/tomcat/webapps/{{service}}.war "{{artifact}}" && sudo systemctl restart tomcat'

const cmdPlaceholder = computed(() =>
  form.artifactType === 'jar' ? CMD_JAR : form.artifactType === 'war' ? CMD_WAR : CMD_PLACEHOLDER,
)
// 提示里要展示 {{artifact}} 字面量：用常量拼，避免在插值表达式里再出现双大括号。
const artifactHint = computed(() =>
  t('publish.artifactHint', { key: selectedService.value?.key ?? 'service', version: form.version || 'x.y.z', type: form.artifactType }),
)
const varHint = computed(() =>
  t('publish.placeholderVars') + ['{{image}}', '{{artifact}}', '{{service}}', '{{version}}', '{{env}}', '{{port}}'].join(' '),
)

const form = reactive({
  serviceId: '',
  env: '',
  targetType: 'vm' as DeployTargetType,
  version: '',
  branch: 'master',
  // 语言：决定本次发布用哪一套「通用 Jenkinsfile」模板
  // （编译容器 / 编译命令 / 产物位置随语言变）。服务目录里存的 runtime 只是默认值，
  // 每次发布都可以按这次要发的仓库改。
  language: 'java',
  // 代码地址：配置后本次发布会自动构建镜像（类比 Jenkins 流水线的源码配置）。
  repoUrl: '',
  dryRun: true,
  skipBuild: false,
  // K8s
  clusterId: '',
  namespace: '',
  deployment: '',
  container: '',
  workloadKind: 'Deployment' as 'Deployment' | 'StatefulSet',
  // 首次发布、集群里还没有该工作负载时使用的工作负载 YAML。
  manifest: '',
  manifestTouched: false,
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

/**
 * 支持的语言：值与后端 toolchains 的 Language 一致。
 * 选中哪个，本次发布就用哪种语言的通用流水线模板（编译容器 / 命令 / 产物位置）。
 */
const DEFAULT_LANGUAGES = [
  { value: 'java', label: 'Java' },
  { value: 'node', label: 'Node.js' },
  { value: 'python', label: 'Python' },
  { value: 'go', label: 'Go' },
  { value: 'other', label: 'Other' },
]

const { data: toolchainOptionsData } = useQuery({
  queryKey: ['build-toolchain-options'],
  queryFn: () => request<{ items: { value: string; label: string }[] }>('/api/build-toolchains/options'),
  staleTime: 60_000,
  retry: false,
})

const LANGUAGES = computed(() => {
  const items = toolchainOptionsData.value?.items ?? []
  return items.length > 0 ? items : DEFAULT_LANGUAGES
})

/** 把服务目录里存的 runtime 归一化成下拉值（保留工具链里已有的自定义版本如 java8）。 */
function normalizeLanguage(raw: string): string {
  const s = (raw || '').trim().toLowerCase()
  if (s && LANGUAGES.value.some((item) => item.value.toLowerCase() === s)) return s
  if (['', 'java', 'maven', 'spring', 'springboot', 'jdk'].includes(s)) return 'java'
  if (['node', 'nodejs', 'npm', 'vue', 'react', 'frontend', 'web'].includes(s)) return 'node'
  if (['python', 'py', 'django', 'flask', 'fastapi'].includes(s)) return 'python'
  if (['go', 'golang'].includes(s)) return 'go'
  return 'other'
}

/** 用户是否亲手改过语言：改过就不再被服务默认值覆盖。 */
const languageTouched = ref(false)

/**
 * 各语言的默认监听端口，只用于「首次发布」生成默认 YAML 和 Service。
 * Java/Go/Python 是各自的服务端口，Node 的产物交给 nginx 走 80。
 * 用户手改过端口就以用户为准（YAML 一旦编辑过就不再联动）。
 */
const DEFAULT_PORT_BY_LANGUAGE: Record<string, number> = {
  java: 8080,
  node: 80,
  python: 8000,
  go: 8080,
  other: 8080,
}

/** 换服务时把语言回落成该服务的默认值（用户本次已手改则保留）。 */
function applyServiceLanguage(runtime: string | undefined) {
  if (languageTouched.value) return
  form.language = normalizeLanguage(runtime ?? '')
}

const scriptOpen = ref(false)
const busy = ref(false)
const appliedTemplateId = ref('')
const envTouched = ref(false)
// 回填模板时暂时关闭「版本 → 镜像 tag」联动：模板里的 tag 可能不是归档版本号
// （如 latest），不能被版本号静默覆盖。
const suppressVersionSync = ref(false)

// ── 基础数据 ────────────────────────────────────────────────
const { data: services } = useQuery({
  queryKey: ['publish-services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
  enabled: computed(() => visible.value),
})

const { data: clusters } = useQuery({
  queryKey: ['publish-clusters'],
  queryFn: () => request<{ items: K8sCluster[] }>('/api/k8s'),
  enabled: computed(() => visible.value && form.targetType === 'k8s'),
  retry: false,
})

const { data: k8sOptions, isFetching: k8sLoading } = useQuery({
  queryKey: ['publish-k8s-options', () => form.clusterId],
  queryFn: () => request<K8sOptions>(`/api/k8s/${form.clusterId}/options`),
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
/**
 * 用户在下拉框里直接敲了一个目录里没有的名字。
 * 提交时先 POST /api/services 建目录实体，再拿 id 建发布单。
 */
const isNewService = computed(() => {
  const typed = form.serviceId.trim()
  // 服务列表还没到时无法判断：宁可当成已有服务，也不要在提交时误建一条同名记录。
  if (!typed || !services.value) return false
  return !services.value.items.some((s) => s.id === typed)
})

// ── 远端分支 ────────────────────────────────────────────────
// 分支不让手填：按当前代码地址去 git 仓库读分支，用户只做选择。
// 新输入的服务还没落库，只带 repoUrl；已有服务额外带 serviceId 复用其 git 凭据。
const branchRepoUrl = computed(() => form.repoUrl.trim())
const branchServiceId = computed(() => (isNewService.value ? '' : form.serviceId))
const {
  data: branchData,
  isFetching: branchesLoading,
  isError: branchesFailed,
  error: branchError,
  refetch: refetchBranches,
} = useQuery({
  queryKey: ['publish-branches', () => branchRepoUrl.value, () => branchServiceId.value],
  queryFn: () => {
    const qs = new URLSearchParams({ repoUrl: branchRepoUrl.value })
    if (branchServiceId.value) qs.set('serviceId', branchServiceId.value)
    return request<{ items: string[] }>(`/api/services/branches?${qs.toString()}`)
  },
  enabled: computed(() => visible.value && !isRedeploy.value && Boolean(branchRepoUrl.value)),
  retry: false,
})
const branchOptions = computed(() => branchData.value?.items ?? [])
// 后端的报错已经把这层能做什么说清楚了（仓库私有 / 需要凭据等），直接展示比通用文案有用。
const branchErrorText = computed(() => {
  const message = branchError.value instanceof Error ? branchError.value.message : ''
  return message || t('publish.branchFetchFailed')
})

// 远端分支到达后，当前值不在列表里（服务默认分支已被删、或换了仓库）就落到第一个，
// 避免提交一个仓库里根本不存在的分支。
watch(branchOptions, (list) => {
  if (!list.length) return
  if (!form.branch || !list.includes(form.branch)) form.branch = list[0]
})

// 该服务的历史发布：既用来给版本号做候选，也用来兜底继承目标。
const { data: history } = useQuery({
  queryKey: ['publish-history', () => form.serviceId, () => form.env],
  queryFn: () => request<{ items: Release[] }>(
    `/api/releases?serviceId=${encodeURIComponent(form.serviceId)}&env=${encodeURIComponent(form.env)}&limit=20`,
  ),
  enabled: computed(() => visible.value && Boolean(form.serviceId && form.env) && !isNewService.value),
  retry: false,
})

// ── 模板（上一次发布）───────────────────────────────────────
const { data: templateData, isFetching: templateLoading } = useQuery({
  // 立即发布的模板只认 releaseId，不把服务/环境放进 key：
  // 回填过程中它们会变化，放进去会导致同一条发布单被重复请求两次。
  queryKey: computed(() => [
    'publish-template',
    props.releaseId ?? '',
    isRedeploy.value ? '' : form.serviceId,
    isRedeploy.value ? '' : form.env,
  ]),
  queryFn: () => props.releaseId
    ? request<{ release: Release }>(`/api/releases/${props.releaseId}`)
    : request<{ release: Release }>(
      `/api/releases/latest?serviceId=${encodeURIComponent(form.serviceId)}&env=${encodeURIComponent(form.env)}`,
    ),
  enabled: computed(() =>
    visible.value
    && (Boolean(props.releaseId) || (!isNewService.value && Boolean(form.serviceId && form.env))),
  ),
  retry: false,
})
const template = computed(() => templateData.value?.release ?? null)

// ── K8s 坐标 ────────────────────────────────────────────────
const namespaces = computed(() => {
  const set = new Set<string>()
  const preferred = k8sOptions.value?.defaultNamespace
  if (preferred) set.add(preferred)
  for (const n of k8sOptions.value?.namespaces ?? []) {
    if (!n.name.startsWith('kube-')) set.add(n.name)
  }
  // 集群信息还没回来、或接口暂时失败时下拉不能是空的：
  // default 是 kubectl 的默认命名空间，新建 K8s 发布至少要能选它。
  set.add('default')
  return [...set]
})
const deployments = computed(() =>
  (k8sOptions.value?.deployments ?? []).filter((d) => !form.namespace || d.namespace === form.namespace),
)
/**
 * 同名 Deployment 与 StatefulSet 可以共存，所以匹配时必须带上类型；
 * 旧后端不返回 kind 时按 Deployment 解释。
 */
const currentDeployment = computed(() =>
  deployments.value.find((d) =>
    d.name === form.deployment && (!d.kind || d.kind === form.workloadKind),
  ) ?? null,
)
/** 输入了集群里不存在的工作负载名称：发布时会按 YAML 自动创建。 */
const isNewDeployment = computed(() =>
  Boolean(form.deployment.trim()) && !currentDeployment.value,
)

/**
 * 首次发布的默认 YAML。镜像由本次发布覆盖，这里放当前输入的镜像即可；
 * 用户一旦编辑过 YAML，后续联动就不再覆盖它。
 */
const manifestTemplate = computed(() => {
  const name = form.deployment.trim() || 'service'
  const namespace = form.namespace.trim() || 'default'
  const kind = form.workloadKind
  // 端口跟语言走：Java/Go 的后端镜像在 8080 上听，Node 构建出来的 dist 交给
  // nginx 是 80。默认全写 80 会让 Java 服务一发布就探活失败，很难看出是 YAML 的锅。
  const port = DEFAULT_PORT_BY_LANGUAGE[form.language] ?? 8080
  // 直接读表单字段，不引用后面才声明的 image / serviceKeyForImage 计算属性：
  // 这个 computed 会被下面的 immediate watch 在 setup 阶段求值。
  const repo = form.imageRepo.trim()
  const tag = form.imageTag.trim() || form.version.trim() || 'v1.0.0'
  const imageRef = repo ? `${repo}:${tag}` : `registry.example.com/${name}:${tag}`
  const isSts = kind === 'StatefulSet'
  const lines = [
    'apiVersion: apps/v1',
    `kind: ${kind}`,
    'metadata:',
    `  name: ${name}`,
    `  namespace: ${namespace}`,
    '  labels:',
    `    app: ${name}`,
    'spec:',
    '  replicas: 1',
  ]
  if (isSts) lines.push(`  serviceName: ${name}`)
  lines.push(
    '  selector:',
    '    matchLabels:',
    `      app: ${name}`,
    '  template:',
    '    metadata:',
    '      labels:',
    `        app: ${name}`,
    '    spec:',
    '      containers:',
    `        - name: ${form.container.trim() || name}`,
    `          image: ${imageRef}`,
    '          ports:',
    `            - containerPort: ${port}`,
  )
  // 首次发布连 Service 一起生成：默认 ClusterIP，选择器与工作负载标签对齐，
  // 发布完成后不用再去 K8s 页面手动补一个 Service。
  lines.push(
    '---',
    'apiVersion: v1',
    'kind: Service',
    'metadata:',
    `  name: ${name}`,
    `  namespace: ${namespace}`,
    '  labels:',
    `    app: ${name}`,
    'spec:',
    '  type: ClusterIP',
    '  selector:',
    `    app: ${name}`,
    '  ports:',
    '    - name: http',
    `      port: ${port}`,
    `      targetPort: ${port}`,
  )
  return lines.join('\n') + '\n'
})

// 只要用户没动过 YAML，就跟着服务名 / 命名空间 / 类型 / 镜像实时重算。
watch(
  [manifestTemplate, () => isNewDeployment.value, () => form.targetType, () => isRedeploy.value],
  ([, isNew, targetType, redeploy]) => {
    if (redeploy || targetType !== 'k8s' || !isNew) return
    if (!form.manifestTouched) form.manifest = manifestTemplate.value
  },
  { immediate: true },
)

function onManifestInput() {
  form.manifestTouched = true
}

function restoreManifest() {
  form.manifest = manifestTemplate.value
  form.manifestTouched = false
}

/**
 * 与后端 normalizeServiceKey 保持一致：新服务还没落库时，
 * 也用同一个规则从名字推导镜像/制品用的 key。
 */
function deriveServiceKey(raw: string) {
  let out = ''
  let lastDash = true
  for (const ch of raw.trim().toLowerCase()) {
    if ((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')) {
      out += ch
      lastDash = false
    } else if (!lastDash) {
      out += '-'
      lastDash = true
    }
    if (out.length >= 60) break
  }
  return out.replace(/^-+|-+$/g, '')
}

/**
 * 新服务的标识：确认名字时生成一次并固定下来。
 * 镜像地址、Pipeline 预览和最终建服务都共用它，三处不能各推各的。
 */
const newServiceKey = ref('')

/** 镜像仓库 & 脚本用的服务标识：已有服务用目录 key，新输入的名字就地推导。 */
const serviceKeyForImage = computed(() =>
  selectedService.value?.key ?? (isNewService.value ? newServiceKey.value : ''),
)

/** 拆分 host:5000/proj/app:v1.2.3 —— 端口里的冒号不算 tag 分隔符。 */
function splitImage(ref: string) {
  const value = (ref ?? '').trim()
  const slash = value.lastIndexOf('/')
  const idx = value.lastIndexOf(':')
  if (idx > slash) return { repo: value.slice(0, idx), tag: value.slice(idx + 1) }
  return { repo: value, tag: '' }
}

/**
 * 新建发布默认走「源码 → 镜像」：版本号与镜像 tag 由平台按提交时间自动生成，
 * 用户不用再选版本。只有「立即发布」或勾了「跳过构建、复用已有镜像」时才需要
 * 明确指定版本 / tag。
 */
const autoVersion = computed(() => !isRedeploy.value && !form.skipBuild)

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

/**
 * 是否展示「发布目标」块（目标主机 + 部署命令）。
 * 只取决于「新建发布 + 虚拟机模式」：新建发布时用户需要能随时查看/编辑主机与命令，
 * 绝不因「命令框已填」「历史模板是 K8s」等副作用而把整块藏起来。
 */
const showVmTarget = computed(() => !isRedeploy.value && form.targetType === 'vm')

// ── Pipeline 脚本 ───────────────────────────────────────────
// 脚本由后端按当前参数渲染：界面看到的 stage，就是平台上会跑的 5 个阶段。
const scriptParams = computed(() => ({
  // 新服务尚未落库：带 key / 名称让后端直接渲染，不要求目录里已有实体。
  serviceId: isNewService.value ? '' : form.serviceId,
  serviceKey: isNewService.value ? newServiceKey.value : '',
  serviceName: isNewService.value ? form.serviceId.trim() : '',
  env: form.env,
  targetType: form.targetType,
  // 自动版本模式下版本号由后端在提单时生成，预览里交给模板的默认占位值。
  version: autoVersion.value ? '' : form.version.trim(),
  branch: form.branch.trim(),
  // 语言决定用哪套通用 Jenkinsfile：由发布弹窗里的选择直接决定，
  // 换语言脚本立刻重渲染，不需要先保存到服务配置。
  language: form.language,
  image: autoVersion.value ? '' : image.value,
  // 自动版本模式下 image 为空（tag 要等提单时才生成），但镜像仓库是确定的。
  // 只传仓库地址，由后端拼 :<version>，预览脚本里的 HARBOR_HOST / IMAGE_REPO
  // 才不会落到占位值。
  imageRepo: form.imageRepo.trim(),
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
  enabled: computed(() =>
    visible.value && !isRedeploy.value
    && Boolean(form.env && (isNewService.value ? newServiceKey.value : form.serviceId)),
  ),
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
  ElMessage.success(t('publish.restoreDefaultDone'))
}

async function copyScript() {
  if (!customScript.value) return
  try {
    await navigator.clipboard.writeText(customScript.value)
    ElMessage.success(t('publish.copied'))
  } catch {
    ElMessage.warning(t('publish.copyFailed'))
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
  suppressVersionSync.value = true
  void nextTick(() => { suppressVersionSync.value = false })
  // 立即发布沿用模板的目标类型；新建发布让用户自由选择，不被历史锁定——
  // 否则服务上次发的是 K8s，弹窗一打开就停在 K8s，看不到「目标主机 / 部署命令」。
  if (isRedeploy.value) form.targetType = t.targetType
  // 新建发布一律从预演开始：真实执行必须是这一次显式选的。
  form.dryRun = isRedeploy.value ? t.dryRun : true
  // 立即发布复用镜像；新建发布默认完整走一次构建。
  form.skipBuild = isRedeploy.value
  // 分支：立即发布沿用该发布单的分支；新建发布以服务构建配置为准，
  // 不被上一次发布的分支悄悄覆盖。
  if (isRedeploy.value) form.branch = t.branch || 'master'
  form.container = t.target.container ?? ''
  if (t.registryId) form.registryId = t.registryId
  if (t.target.imageRepo) form.imageRepo = t.target.imageRepo
  else if (t.image) form.imageRepo = splitImage(t.image).repo
  form.imageTag = splitImage(t.image).tag
  form.imageTouched = false

  // 只回填与「本次目标类型」一致的历史坐标。新建 K8s 发布时若上次是虚拟机，
  // 不能拿虚拟机模板把命名空间/服务名清空（那会让服务名下拉一直不可用）。
  if (form.targetType === 'k8s' && t.targetType === 'k8s') {
    // 历史模板里的集群可能早已删除：只有列表确认存在时才继承，
    // 否则保留当前选择 / 回落到第一个集群，避免拿失效 ID 去发布。
    const known = clusters.value?.items ?? []
    const templateCluster = t.target.clusterId ?? ''
    const usable = templateCluster && (known.length === 0 || known.some((c) => c.id === templateCluster))
    form.clusterId = usable ? templateCluster : (form.clusterId || known[0]?.id || '')
    form.namespace = usable ? (t.target.namespace ?? '') : ''
    form.deployment = t.target.deployment ?? ''
    form.workloadKind = (t.target.workloadKind as 'Deployment' | 'StatefulSet') || 'Deployment'
    // 立即发布只改镜像 / 版本，不回放首次创建时的 YAML。
    if (isRedeploy.value) {
      form.manifest = ''
      form.manifestTouched = false
    }
  } else if (form.targetType !== 'k8s' && t.targetType !== 'k8s') {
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
  // 版本号可能在上面的步骤里刚被赋值；模板镜像 tag 才是立即发布的默认值。
  const templateTag = splitImage(t.image).tag
  if (templateTag) form.imageTag = templateTag
  else if (!form.imageTag) form.imageTag = t.version
}

function reset() {
  appliedTemplateId.value = ''
  envTouched.value = false
  suppressVersionSync.value = false
  languageTouched.value = false
  scriptOpen.value = false
  form.serviceId = props.serviceId ?? ''
  form.env = props.env ?? ''
  form.targetType = fixedMode.value ?? 'vm'
  form.version = ''
  form.branch = 'master'
  form.language = 'java'
  form.repoUrl = ''
  form.dryRun = true
  form.skipBuild = isRedeploy.value
  form.clusterId = ''
  form.namespace = ''
  form.deployment = ''
  form.container = ''
  form.workloadKind = 'Deployment'
  form.manifest = ''
  form.manifestTouched = false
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
  newServiceKey.value = ''
  customScript.value = ''
  scriptTouched.value = false
}

// 打开弹窗：先把服务/环境定下来，其余等模板与选项到达后补。
watch(
  () => props.modelValue,
  (open) => {
    if (!open) return
    reset()
    // 集群列表可能已经在缓存里（不会再触发 clusters watcher），这里补一次默认值。
    if (form.targetType === 'k8s' && !form.clusterId) {
      form.clusterId = clusters.value?.items[0]?.id ?? ''
    }
    const list = services.value?.items ?? []
    // 立即发布必须等服务单模板来定位服务，绝不能先落到列表第一项：
    // 否则点 nginx 的「立即发布」，弹窗头会显示成 auth-service。
    if (!form.serviceId && !isRedeploy.value) form.serviceId = list[0]?.id ?? ''
    const svc = list.find((s) => s.id === form.serviceId)
    if (!form.env) form.env = svc?.targets[0]?.env ?? ''
    // 语言默认取服务目录里的运行时；用户在下拉里改过就不覆盖。
    applyServiceLanguage(svc?.runtime)
    // 带服务 ID 打开时补上源码配置，分支下拉才有仓库可查。
    if (svc && !form.repoUrl) {
      form.repoUrl = svc.repoUrl ?? ''
      form.branch = svc.defaultBranch || 'master'
    }
  },
)

// 服务列表晚到（首次打开）时补选默认服务。
watch(services, (value) => {
  if (!visible.value || !value?.items.length) return
  // 立即发布的服务由模板决定，这里不能再补默认值。
  if (!form.serviceId && !isRedeploy.value) {
    form.serviceId = props.serviceId ?? value.items[0].id
  }
  const svc = value.items.find((s) => s.id === form.serviceId)
  if (!svc) return
  if (!form.env) form.env = svc.targets[0]?.env ?? ''
  applyServiceLanguage(svc.runtime)
  // 列表晚于弹窗到达时补上源码配置；已有值不覆盖，避免冲掉用户手改。
  if (!form.repoUrl) {
    form.repoUrl = svc.repoUrl ?? ''
    form.branch = svc.defaultBranch || 'master'
    form.artifactType = (svc.artifactType as 'image' | 'jar' | 'war') || 'image'
  }
})

// 模板到达后统一回填。
watch(template, (t) => {
  if (!visible.value || !t) return
  // 模板是立即发布的唯一事实来源：服务、环境都跟着它，避免残留上一个服务的选中值。
  if (isRedeploy.value || !form.serviceId) form.serviceId = t.serviceId
  if (isRedeploy.value || !envTouched.value) form.env = t.env
  applyTemplate(t)
})

// 服务/环境切换：清掉继承字段，等新模板再填，避免拿上个服务的坐标发到别的环境。
function onServiceChange() {
  appliedTemplateId.value = ''
  // allow-create 会把用户输入的名字原样写进 v-model。
  // 如果它其实是已有服务的 key / 名称（而不是 id），换成真正的 id，
  // 否则历史发布、模板、脚本这些按 id 查询的接口都拿不到数据。
  const typed = form.serviceId.trim()
  const matched = (services.value?.items ?? []).find(
    (s) => s.id === typed || s.key === typed || s.name === typed,
  )
  if (matched && matched.id !== form.serviceId) form.serviceId = matched.id
  if (isNewService.value) {
    // ASCII 名字直接推导；纯中文等推不出 key 时给一个稳定的 svc-xxxx，
    // 保证脚本预览、镜像地址与最终服务标识完全一致。
    newServiceKey.value = deriveServiceKey(form.serviceId) || `svc-${Math.random().toString(36).slice(2, 10)}`
  } else {
    newServiceKey.value = ''
  }
  const svc = selectedService.value
  if (!svc) {
    // 新输入的服务不在目录里：环境取默认值，否则后端会以「环境不合法」拒绝建单。
    form.env = form.env || 'default'
  } else if (!svc.targets.some((t) => t.env === form.env)) {
    form.env = svc.targets[0]?.env ?? ''
  }
  form.version = ''
  form.imageTag = ''
  // 换服务 = 换了一套代码，语言必须跟着服务默认值走（之前的语言选择不再适用）。
  languageTouched.value = false
  applyServiceLanguage(svc?.runtime)
  // 代码地址 / 分支跟随服务配置；新服务由用户直接填写。
  form.repoUrl = svc?.repoUrl ?? ''
  form.branch = svc?.defaultBranch || 'master'
  form.hostIds = []
  form.deployCmd = ''
  form.restartCmd = ''
  form.healthUrl = ''
  form.namespace = ''
  form.deployment = ''
  // 换服务后把 K8s 的必填坐标恢复成可用默认值：
  // 之前只清空不回填，导致命名空间下拉变空、服务名为空、首次发布 YAML 也不出现。
  if (form.targetType === 'k8s') {
    if (!form.clusterId) form.clusterId = clusters.value?.items[0]?.id ?? ''
    if (!form.namespace) {
      form.namespace = k8sOptions.value?.defaultNamespace || namespaces.value[0] || ''
    }
    // 新服务没有历史可继承，直接把工作负载名默认成服务标识，
    // 这样 YAML 编辑器会按这个名字自动生成。
    if (isNewService.value && !form.deployment) {
      form.deployment = serviceKeyForImage.value
    }
  }
  // 部署方式跟随服务默认（镜像 / JAR / WAR），用户仍可在表单里改。
  form.artifactType = (svc?.artifactType as 'image' | 'jar' | 'war') || 'image'
  form.artifact = ''
  // 新输入的服务名也要有镜像地址：用推导出的 key 生成，避免沿用上一个服务的仓库路径。
  const key = serviceKeyForImage.value
  if (key && form.registryId) {
    form.imageTouched = false
    autoImageRepo(key, form.registryId)
  } else if (!key) {
    form.imageRepo = ''
  }
}

watch(() => form.targetType, (type) => {
  if (type !== 'k8s') return
  // 首次切到 K8s 时给一个可用默认：唯一集群直接选上，命名空间取集群默认值。
  if (!form.clusterId) form.clusterId = clusters.value?.items[0]?.id ?? ''
})

watch(clusters, (value) => {
  if (form.targetType !== 'k8s') return
  const items = value?.items ?? []
  if (!form.clusterId) {
    form.clusterId = items[0]?.id ?? ''
    return
  }
  // 模板里的集群已被删除时，这里兜底回落到第一个可用集群并清空命名空间，
  // 否则 /options 会一直 404，命名空间下拉看起来像「选不到 test」。
  if (items.length && !items.some((c) => c.id === form.clusterId)) {
    form.clusterId = items[0].id
    form.namespace = ''
  }
}, { immediate: true })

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
  if (!form.deployment) return
  const all = k8sOptions.value?.deployments ?? []
  const existsElsewhere = all.some((d) => d.name === form.deployment)
  const existsHere = deployments.value.some((d) => d.name === form.deployment)
  // 换命名空间后，旧空间里选中的已有工作负载要清掉，免得发到不存在的负载。
  // 但首次发布的工作负载名本来就不在任何空间里，切换命名空间正是选创建位置，
  // 这里如果一并清空，首次发布 YAML 会凭空消失。
  if (existsElsewhere && !existsHere) form.deployment = ''
}

/**
 * 从下拉里选中已有工作负载时，用集群里的实际类型回填。
 * 只在不歧义时自动切换；用户随后手动改类型不会被抢回去。
 */
function onDeploymentChange(value: string) {
  const matched = deployments.value.filter((d) => d.name === value)
  if (matched.length === 1) form.workloadKind = matched[0].kind ?? 'Deployment'
}

function onRegistryChange() {
  const key = serviceKeyForImage.value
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
watch([registryOptions, () => serviceKeyForImage.value], ([options, key]) => {
  if (!visible.value) return
  if (options?.defaultId && !form.registryId) {
    form.registryId = options.defaultId
  }
  if (!form.imageRepo && key && form.registryId) autoImageRepo(key, form.registryId)
})

// 版本号是这次发布的主参数：没手改镜像时，镜像 tag 跟随版本号。
// 立即发布同样适用——「变更」按钮的前提就是镜像能换。
watch(() => form.version, (version) => {
  if (form.imageTouched || suppressVersionSync.value) return
  form.imageTag = version
})

// ── 提交 ────────────────────────────────────────────────────
/**
 * Harbor 的镜像地址必须是 host/项目/镜像名。用户只写到项目这一级（host/项目）时
 * 自动补上服务名，否则推送阶段才会报 invalid repository name。
 */
function normalizeImageRepo(repo: string): string {
  if (!repo) return repo
  const registry = registryOptions.value?.items.find((i) => i.id === form.registryId)
  if (registry?.kind !== 'harbor') return repo
  const trimmed = repo.replace(/^https?:\/\//, '').replace(/\/+$/, '')
  if (trimmed.split('/').length !== 2) return repo
  const key = serviceKeyForImage.value
  return key ? `${trimmed}/${key}` : repo
}

function buildTarget(): DeployTarget {
  if (form.targetType === 'k8s') {
    // YAML 只在首次创建工作负载时提交；已有工作负载只改镜像，
    // 避免回放初始配置把手改过的副本数 / 探针覆盖掉。
    const manifest = !isRedeploy.value && isNewDeployment.value
      ? form.manifest.trim()
      : ''
    return {
      type: 'k8s',
      clusterId: form.clusterId,
      namespace: form.namespace,
      deployment: form.deployment,
      container: form.container.trim() || undefined,
      workloadKind: form.workloadKind,
      manifest: manifest || undefined,
      imageRepo: normalizeImageRepo(form.imageRepo.trim()) || undefined,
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
      imageRepo: normalizeImageRepo(form.imageRepo.trim()) || undefined,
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
    ElMessage.warning(t('publish.selectServiceRequired'))
    return
  }
  if (form.targetType === 'k8s') {
    if (!form.clusterId) {
      ElMessage.warning(t('publish.noClusterAvailable'))
      return
    }
    if (!form.namespace) {
      ElMessage.warning(t('publish.selectNamespaceRequired'))
      return
    }
    if (!form.deployment) {
      ElMessage.warning(t('publish.selectDeploymentRequired'))
      return
    }
  }
  // 源码构建的版本 / tag 由平台自动生成；只有复用已有镜像或立即发布才需要填写。
  if (!autoVersion.value && !VERSION_RE.test(form.version.trim())) {
    ElMessage.warning(t('publish.versionFormat'))
    return
  }
  if (form.targetType === 'vm' && !form.dryRun && (!form.hostIds.length || !form.deployCmd.trim())) {
    ElMessage.warning(t('publish.vmRequireHost'))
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
  // 本次新建 / 改名复用到的服务实体：用它判断代码地址是否已经落库，
  // 避免拿不到最新列表缓存时多发一次「值没变」的 build-config PATCH。
  let persisted: Service | null = null
  try {
    // 输入的是目录里没有的新名字：先建服务实体，后续历史/详情都能按 id 追溯。
    if (!props.releaseId && isNewService.value) {
      const typed = form.serviceId.trim()
      const known = (services.value?.items ?? []).find((s) => s.key === typed || s.name === typed)
      if (known) {
        form.serviceId = known.id
        persisted = known
      } else {
        try {
          const created = await request<{ service: Service }>('/api/services', {
            method: 'POST',
            body: {
              name: typed,
              key: newServiceKey.value || undefined,
              // 新服务把本次选的语言记为默认运行时，下次发布就能直接带出来。
              runtime: form.language,
              repoUrl: form.repoUrl.trim() || undefined,
              defaultBranch: form.branch.trim() || undefined,
            },
          })
          form.serviceId = created.service.id
          persisted = created.service
        } catch (e) {
          // 上一次提交可能已经把服务建出来了（比如随后建单失败再重试），
          // 此时唯一键冲突不代表本次不能继续：按标识/名字找回后直接建单。
          const latest = await request<{ items: Service[] }>('/api/services').catch(() => null)
          const existing = latest?.items.find((s) =>
            s.key === (newServiceKey.value || typed) || s.name === typed,
          )
          if (!existing) throw e
          form.serviceId = existing.id
          persisted = existing
        }
        void queryClient.invalidateQueries({ queryKey: ['publish-services'] })
      }
    }
    // 代码地址 / 分支是自动构建的入口：已有服务在表单里改过就落库，
    // 之后的每次发布都会按这份配置拉代码、构建镜像。
    if (!props.releaseId) {
      const repoUrl = form.repoUrl.trim()
      const branch = form.branch.trim() || 'master'
      const svc = (services.value?.items ?? []).find((s) => s.id === form.serviceId) ?? persisted
      const changed = svc
        ? repoUrl !== (svc.repoUrl ?? '') || branch !== (svc.defaultBranch || 'master')
        : repoUrl !== ''
      if (changed) {
        await request<{ service: Service }>(`/api/services/${form.serviceId}/build-config`, {
          method: 'PATCH',
          body: { repoUrl, defaultBranch: branch },
        })
        void queryClient.invalidateQueries({ queryKey: ['publish-services'] })
        void queryClient.invalidateQueries({ queryKey: ['services'] })
      }
    }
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
          // 留空让后端按提交时间生成版本号与镜像 tag。
          version: autoVersion.value ? '' : form.version.trim(),
          branch: form.branch.trim() || 'master',
          // 本次发布选的语言：落在这条发布单上，执行时按它取通用流水线模板，
          // 不受服务目录后续改动影响（发布单要能复现）。
          language: form.language,
          // 自动版本模式不指定完整镜像：后端用 target.imageRepo + 版本号拼出来，
          // 避免这里传一个 latest 之类的固定 tag 把自动 tag 覆盖掉。
          image: autoVersion.value ? undefined : (image.value || undefined),
          target,
          dryRun: form.dryRun,
          skipBuild: form.skipBuild,
          pipeline: scriptTouched.value ? customScript.value : '',
          grayWeights,
          approvalChain,
        },
      })).release

    ElMessage.success(t('publish.submitted'))
    visible.value = false
    void queryClient.invalidateQueries({ queryKey: ['releases'] })
    emit('deployed', release)
  } catch (e) {
    toastError(e, t('publish.submitFailed'))
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <el-dialog
    v-model="visible"
    :title="dialogTitle"
    :width="isRedeploy ? '780px' : '820px'"
    destroy-on-close
    class="publish-dialog"
  >
    <div v-loading="templateLoading">
      <!-- 头部：新建时可选服务/环境/目标；立即发布只显示固定的那一个 -->
      <div class="head-row">
        <template v-if="!isRedeploy">
          <div class="svc-pick">
            <el-select
              v-model="form.serviceId"
              filterable
              allow-create
              default-first-option
              :placeholder="t('publish.selectServiceOrInput')"
              class="svc-select"
              @change="onServiceChange"
            >
              <el-option
                v-for="svc in services?.items ?? []"
                :key="svc.id"
                :label="`${svc.name}（${svc.key}）`"
                :value="svc.id"
              />
            </el-select>
            <!-- 目标类型已由入口区分；环境维度暂不展示，内部取服务默认环境。 -->
          </div>
          <el-radio-group v-if="!fixedMode" v-model="form.targetType" class="target-switch">
            <el-radio-button label="k8s">{{ t('publish.k8sCluster') }}</el-radio-button>
            <el-radio-button label="vm">{{ t('publish.vm') }}</el-radio-button>
          </el-radio-group>
          <el-tag v-else size="small" effect="plain">
            {{ fixedMode === 'k8s' ? 'K8s' : t('publish.vm') }}
          </el-tag>
        </template>
        <template v-else>
          <div class="svc-fixed">
            <span class="svc-name">{{ template?.serviceName ?? selectedService?.name }}</span>
            <span class="mono svc-key">{{ template?.serviceKey ?? selectedService?.key }}</span>
            <el-tag size="small" type="info" effect="plain">{{ form.targetType === 'k8s' ? 'K8s' : t('publish.vm') }}</el-tag>
          </div>
        </template>
      </div>

      <div v-if="!isRedeploy && isNewService" class="param-hint new-svc-hint">
        {{ t('publish.newServiceHint', { name: form.serviceId.trim(), key: serviceKeyForImage || 'svc-…' }) }}
      </div>

      <!-- 源码配置：填写后发布即自动构建镜像（类比 Jenkins 流水线的源码地址）。 -->
      <div v-if="!isRedeploy" class="source-row">
        <div class="field source-lang">
          <span class="field-label">{{ t('publish.language') }}</span>
          <!-- 选哪种语言，本次发布就用哪种语言的通用 Jenkinsfile（编译容器 / 命令 / 产物位置随之变化）。 -->
          <el-select
            v-model="form.language"
            :placeholder="t('publish.languagePlaceholder')"
            style="width: 100%"
            @change="languageTouched = true"
          >
            <el-option v-for="l in LANGUAGES" :key="l.value" :label="l.label" :value="l.value" />
          </el-select>
        </div>
        <div class="field source-repo">
          <span class="field-label">{{ t('publish.repoUrl') }}</span>
          <el-input
            v-model="form.repoUrl"
            clearable
            :placeholder="t('publish.repoUrlPlaceholder')"
          />
        </div>
        <div class="field source-branch">
          <span class="field-label">{{ t('publish.branch') }}</span>
          <!-- 分支直接来自远端仓库：下拉里就是仓库现有的分支，默认不需要手填。 -->
          <el-select
            v-model="form.branch"
            filterable
            allow-create
            default-first-option
            :loading="branchesLoading"
            :placeholder="t('publish.branchPlaceholder')"
            :no-data-text="branchesLoading ? t('publish.branchLoading') : t('publish.branchEmpty')"
            style="width: 100%"
          >
            <el-option v-for="b in branchOptions" :key="b" :label="b" :value="b" />
          </el-select>
          <div v-if="branchesFailed" class="branch-hint">
            <span>{{ branchErrorText }}</span>
            <el-button text size="small" @click="refetchBranches()">{{ t('common.retry') }}</el-button>
          </div>
        </div>
      </div>
      <div v-if="!isRedeploy" class="param-hint lang-hint">
        {{ t('publish.languageHint') }}
      </div>
      <div v-if="!isRedeploy && !form.repoUrl" class="param-hint repo-hint">
        {{ isNewService ? t('publish.repoUrlHintNew') : t('publish.repoUrlHintMissing') }}
      </div>

      <!-- 本次参数：只放这次真正会变的 -->
      <div class="param-box">
        <div class="param-grid" :class="{ 'four-col': form.targetType === 'k8s' }">
          <!-- 源码构建发布不需要选版本：平台按提交时间生成版本号与镜像 tag。 -->
          <div v-if="!autoVersion" class="field">
            <span class="field-label">{{ t('publish.version') }}</span>
            <!-- 新服务没有历史版本可选：直接输入，避免 allow-create 下拉必须回车才提交。 -->
            <el-input
              v-if="isNewService"
              v-model="form.version"
              class="version-input"
              :placeholder="t('publish.versionPlaceholder')"
            />
            <el-select
              v-else
              v-model="form.version"
              filterable
              allow-create
              default-first-option
              :placeholder="t('publish.versionPlaceholder')"
              style="width: 100%"
            >
              <el-option v-for="v in versionOptions" :key="v" :label="v" :value="v" />
            </el-select>
          </div>

          <div v-if="form.targetType !== 'k8s'" class="field">
            <span class="field-label">{{ t('publish.deployTo') }}</span>
            <div class="summary-text">
              <template v-if="form.hostIds.length">
                {{ t('publish.hostsCount', { n: form.hostIds.length }) }}
              </template>
              <template v-else-if="template?.target.ansibleGroup">
                <span class="muted">{{ t('publish.hostGroup', { group: template.target.ansibleGroup }) }}</span>
              </template>
              <template v-else>
                <span class="muted">{{ t('publish.selectTargetHost') }}</span>
              </template>
            </div>
          </div>

          <template v-if="form.targetType === 'k8s'">
            <div class="field">
              <span class="field-label">{{ t('publish.workloadKind') }}</span>
              <el-select v-model="form.workloadKind" style="width: 100%">
                <el-option label="Deployment" value="Deployment" />
                <el-option label="StatefulSet" value="StatefulSet" />
              </el-select>
            </div>
            <div class="field">
              <span class="field-label">{{ t('publish.namespace') }}</span>
              <el-select
                v-model="form.namespace"
                filterable
                allow-create
                default-first-option
                :loading="k8sLoading"
                :placeholder="t('publish.selectNamespace')"
                style="width: 100%"
                @change="onNamespaceChange"
              >
                <el-option v-for="ns in namespaces" :key="ns" :label="ns" :value="ns" />
              </el-select>
            </div>
            <div class="field">
              <span class="field-label">{{ t('publish.serviceName') }}</span>
              <el-select
                v-model="form.deployment"
                filterable
                allow-create
                default-first-option
                :disabled="!form.namespace"
                :placeholder="t('publish.selectDeployment')"
                style="width: 100%"
                @change="onDeploymentChange"
              >
                <el-option v-for="d in deployments" :key="d.name" :label="d.name" :value="d.name" />
              </el-select>
              <div v-if="isNewDeployment" class="deploy-hint">
                {{ isRedeploy
                  ? t('publish.deploymentAutoCreateSimple', { kind: form.workloadKind, name: form.deployment.trim() })
                  : t('publish.deploymentAutoCreate', { kind: form.workloadKind, name: form.deployment.trim() }) }}
              </div>
            </div>
          </template>
        </div>

        <!-- 部署方式：虚拟机可能是镜像，也可能是 Java 包 -->
        <div v-if="form.targetType !== 'k8s' && !isRedeploy" class="artifact-switch">
          <span class="image-label">{{ t('publish.deployMethod') }}</span>
          <el-radio-group v-model="form.artifactType" size="small">
            <el-radio-button label="image">{{ t('publish.image') }}</el-radio-button>
            <el-radio-button label="jar">{{ t('publish.jar') }}</el-radio-button>
            <el-radio-button label="war">{{ t('publish.war') }}</el-radio-button>
          </el-radio-group>
        </div>

        <!-- 镜像：新建与立即发布都可改，立即发布只是预填上次的值 -->
        <div v-if="form.targetType === 'k8s' || form.artifactType === 'image'" class="image-row">
          <span class="image-label">{{ t('publish.image') }}</span>
          <el-input
            v-model="form.imageRepo"
            class="mono repo-input"
            :placeholder="t('publish.imageRepoPlaceholder')"
            @input="form.imageTouched = true"
          />
          <span class="colon">:</span>
          <!-- 源码构建时 tag 由平台自动生成，用户不需要（也不能）手填。 -->
          <span v-if="autoVersion" class="auto-tag mono">{{ t('publish.autoTag') }}</span>
          <el-input
            v-else
            v-model="form.imageTag"
            class="mono tag-input"
            placeholder="tag"
            @input="form.imageTouched = true"
          />
          <el-select
            v-model="form.registryId"
            clearable
            :placeholder="t('publish.registry')"
            class="reg-select"
            @change="onRegistryChange"
          >
            <el-option
              v-for="r in registryOptions?.items ?? []"
              :key="r.id"
              :label="r.name"
              :value="r.id"
            />
          </el-select>
        </div>

        <!-- 制品：Java 包部署（jar / war），不经过镜像 -->
        <div v-else class="image-row">
          <span class="image-label">{{ form.artifactType.toUpperCase() }}</span>
          <el-input
            v-model="form.artifact"
            class="mono repo-input"
            :placeholder="t('publish.artifactPlaceholder', { key: selectedService?.key ?? 'service', version: form.version || 'x.y.z', type: form.artifactType })"
          />
        </div>

        <div class="image-hint">
          <template v-if="isRedeploy">
            <span class="tiny muted">{{ form.artifactType === 'image' ? t('publish.redeployImageHint') : t('publish.redeployArtifactHint') }}</span>
          </template>
          <template v-else>
            <template v-if="form.targetType === 'k8s' && currentDeployment">
              {{ t('publish.currentRunning') }}<span class="mono">{{ currentDeployment.image }}</span>
            </template>
            <span class="tiny muted">
              {{ autoVersion
                ? t('publish.autoVersionHint')
                : form.artifactType === 'image'
                  ? t('publish.tagFollowVersion')
                  : artifactHint }}
            </span>
          </template>
          <el-checkbox v-if="!isRedeploy" v-model="form.skipBuild" size="small">
            {{ form.artifactType === 'image' ? t('publish.skipBuildImage') : t('publish.skipBuildArtifact') }}
          </el-checkbox>
          <span v-if="!isRedeploy && !form.skipBuild" class="tiny muted" style="display:block;margin-top:4px">
            {{ t('publish.buildInPlatform') }}{{ form.targetType === 'k8s' ? t('publish.buildKaniko') : t('publish.buildDocker') }}{{ t('publish.buildNoJenkins') }}
          </span>
        </div>

        <div v-if="!isRedeploy && form.targetType === 'k8s' && !clusters?.items?.length" class="param-hint">
          {{ t('publish.noClusterHint') }}
        </div>
        <div v-else-if="!isRedeploy && form.targetType === 'k8s' && (clusters?.items?.length ?? 0) > 1" class="param-hint">
          {{ t('publish.currentCluster') }}
          <el-select v-model="form.clusterId" size="small" style="width: 180px; margin-left: 6px" @change="onClusterChange">
            <el-option v-for="c in clusters?.items ?? []" :key="c.id" :label="c.name" :value="c.id" />
          </el-select>
        </div>
      </div>

      <!-- 首次发布：集群里还没有该工作负载时，用这份 YAML 创建 -->
      <div v-if="!isRedeploy && form.targetType === 'k8s' && isNewDeployment" class="param-box manifest-box">
        <div class="box-title">
          {{ t('publish.manifestTitle', { kind: form.workloadKind }) }}
          <span class="tiny muted">{{ t('publish.manifestHint') }}</span>
          <el-button text size="small" class="manifest-restore" @click="restoreManifest">
            {{ t('publish.restoreManifest') }}
          </el-button>
        </div>
        <textarea
          v-model="form.manifest"
          class="script-code manifest-code"
          spellcheck="false"
          rows="16"
          :placeholder="t('publish.manifestPlaceholder')"
          @input="onManifestInput"
        />
      </div>

      <!-- 虚拟机：发布到哪台机器（新建发布时始终可编辑，立即发布沿用上次） -->
      <div v-if="showVmTarget" class="param-box">
        <div class="box-title">
          {{ t('publish.releaseTarget') }}
          <span class="tiny muted">{{ t('publish.releaseTargetHint') }}</span>
        </div>
        <div class="field block">
          <span class="field-label">{{ t('publish.targetHosts') }}</span>
          <el-select v-model="form.hostIds" multiple filterable :placeholder="t('publish.selectHosts')" style="width: 100%">
            <el-option
              v-for="h in hostData?.items ?? []"
              :key="h.id"
              :label="`${h.name}（${h.ip}）`"
              :value="h.id"
            />
          </el-select>
        </div>
        <div class="field block">
          <span class="field-label">{{ t('publish.deployCmd') }}</span>
          <el-input v-model="form.deployCmd" type="textarea" :rows="2" :placeholder="cmdPlaceholder" />
          <div class="hint">{{ varHint }}</div>
        </div>
        <div class="param-grid">
          <div class="field">
            <span class="field-label">{{ t('publish.restartCmd') }}</span>
            <el-input v-model="form.restartCmd" :placeholder="t('publish.restartPlaceholder')" />
          </div>
          <div class="field">
            <span class="field-label">{{ t('publish.healthUrl') }}</span>
            <el-input v-model="form.healthUrl" placeholder="http://127.0.0.1:8080/healthz" />
          </div>
        </div>
      </div>

      <!-- 灰度 + 会签：仅新建发布时可配 -->
      <div v-if="!isRedeploy" class="param-box">
        <div class="box-title">
          {{ t('publish.releaseStrategy') }}
          <span class="tiny muted">{{ t('publish.releaseStrategyHint') }}</span>
        </div>
        <div class="field block">
          <span class="field-label">{{ t('publish.grayWeights') }}</span>
          <el-input
            v-model="form.grayWeights"
            :placeholder="t('publish.grayPlaceholder')"
          />
          <div class="hint">{{ t('publish.grayHint') }}</div>
        </div>
        <div class="field block">
          <span class="field-label">{{ t('publish.approvalChain') }}</span>
          <el-input
            v-model="form.approvalChain"
            :placeholder="t('publish.approvalPlaceholder')"
          />
          <div class="hint">{{ t('publish.approvalHint') }}</div>
        </div>
      </div>

      <!-- 新建发布：Pipeline 脚本 -->
      <div v-if="!isRedeploy" class="script-box">
        <button type="button" class="script-toggle" @click="scriptOpen = !scriptOpen">
          <el-icon><component :is="scriptOpen ? 'ArrowDown' : 'ArrowRight'" /></el-icon>
          <span>{{ t('publish.pipelineScript') }}</span>
          <span class="script-tag">{{ t('publish.scriptTag') }}</span>
          <span class="script-hint">{{ t('publish.scriptHint') }}</span>
        </button>

        <div v-if="scriptOpen" class="script-body">
          <div class="script-head">
            <span class="mono">{{ t('publish.scriptLabel') }}</span>
            <span class="script-actions">
              <el-input
                v-if="form.targetType === 'k8s'"
                v-model="form.container"
                size="small"
                :placeholder="t('publish.containerPlaceholder')"
                style="width: 180px"
              />
              <el-button text size="small" @click="restoreScript">{{ t('publish.restoreDefault') }}</el-button>
              <el-button text size="small" :loading="scriptLoading" @click="copyScript">{{ t('publish.copy') }}</el-button>
            </span>
          </div>
          <div class="hint script-note">
            {{ t('publish.scriptNote') }}
          </div>
          <textarea
            v-model="customScript"
            v-loading="scriptLoading"
            class="script-code"
            spellcheck="false"
            rows="18"
            :placeholder="t('publish.scriptPlaceholder')"
            @input="onScriptInput"
          />
        </div>
      </div>
    </div>

    <template #footer>
      <div class="footer">
        <div class="exec">
          <span class="exec-label">{{ t('publish.execMode') }}</span>
          <el-radio-group v-model="form.dryRun">
            <el-radio-button :label="true">{{ t('publish.dryRun') }}</el-radio-button>
            <el-radio-button :label="false">{{ t('publish.realRun') }}</el-radio-button>
          </el-radio-group>
          <span class="hint">
            {{ form.dryRun ? t('publish.dryRunHint') : t('publish.realRunHint') }}
          </span>
        </div>
        <div class="footer-actions">
          <el-button @click="visible = false">{{ t('publish.cancel') }}</el-button>
          <el-button type="primary" :loading="busy" @click="submit">
            {{ t('publish.submitApproval') }}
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
  background: var(--surface-2);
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

.param-grid.four-col {
  grid-template-columns: 0.8fr 0.8fr 1fr 1fr;
}

.manifest-box .box-title {
  align-items: center;
}

.manifest-restore {
  margin-left: auto;
}

.manifest-code {
  min-height: 260px;
  max-height: 46vh;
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

.auto-tag {
  flex: 0 0 92px;
  width: 92px;
  height: 32px;
  display: flex;
  align-items: center;
  justify-content: center;
  border: 1px dashed var(--line);
  border-radius: 6px;
  color: var(--ink-3);
  font-size: 12px;
  background: var(--bg-soft, #f7f8fa);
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

/* 新服务提示是「说明」而不是「警告」，用信息蓝。 */
.new-svc-hint {
  color: #2563eb;
  margin-top: -2px;
  margin-bottom: 10px;
}

/* 源码配置行：语言决定模板，代码地址占大头，分支短输入。 */
.source-row {
  display: grid;
  grid-template-columns: 150px minmax(0, 1fr) 180px;
  gap: 12px 16px;
  margin: 12px 0 0;
}

.source-row .field {
  gap: 6px;
}

.repo-hint {
  margin-top: 6px;
  margin-bottom: 0;
  color: var(--ink-3);
}

/* 语言说明是解释性的，不用告警色。 */
.lang-hint {
  margin-top: 8px;
  margin-bottom: 0;
  color: var(--ink-3);
  line-height: 1.5;
}

.branch-hint {
  display: flex;
  align-items: center;
  gap: 4px;
  font-size: 12px;
  color: var(--warn);
}

/* Deployment 不存在时的自动创建提示，跟在输入框下方。 */
.deploy-hint {
  margin-top: 4px;
  font-size: 12px;
  color: #2563eb;
  line-height: 1.5;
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

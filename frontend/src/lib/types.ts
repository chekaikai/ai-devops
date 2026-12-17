/** 与后端 View 结构一一对应的类型。字段名保持与 API 一致，避免中间层再做映射。 */

export type Role = 'viewer' | 'approver' | 'operator' | 'admin'

export interface User {
  id: string
  email: string
  name: string
  role: Role
}

export interface LoginResponse {
  accessToken: string
  user: User
}

export interface HostSSH {
  credentialInvalid?: boolean
  user: string
  hasPassword: boolean
  port: number
  credentialSource: 'host' | 'global'
}

export interface HostMetrics {
  cpuPct: number
  memPct: number
  diskPct: number
  load1: number
  netInMbps: number
  netOutMbps: number
  uptimeHours: number
  collectedAt: string
}

export interface Host {
  id: string
  name: string
  ip: string
  env: string
  group: string
  os: string
  cpuCores: number
  memMb: number
  agentVersion: string
  status: 'online' | 'offline' | 'degraded'
  ssh: HostSSH
  metrics?: HostMetrics | null
  metricsError?: string | null
  created_at?: string
  createdAt?: string
}

export interface HostSummary {
  total: number
  online: number
  offline: number
  degraded: number
  cpuPct: number
  memPct: number
  diskPct: number
}

export interface HostOverview {
  items: Host[]
  summary: HostSummary
  metricsMode: string
  metricsSource: string
  cached: boolean
}

/** 单个 TCP 端口的探测结果，对应后端 hosts.TCPResult。 */
export interface ProbePort {
  reachable: boolean
  port: number
  error?: string | null
}

/**
 * 「测试连通」结果，与后端 hosts.ProbeResult 一一对应。
 *
 * 注意：判定「连上了」不能只看端口——sshPort.reachable 只说明 22 端口开，
 * 还要 sshError 为空（说明凭据正确、hostname 命令真的执行成功了）。
 * 早期版本前端读的是顶层 reachable / latencyMs，后端已经不再返回这两个字段，
 * 于是恒定显示「主机连接不上」，属于双方字段契约不一致。
 */
export interface HostProbe {
  id: string
  name: string
  ip: string
  sshPort: ProbePort
  exporterPort: ProbePort
  /** SSH 回读到的远端主机名，是「确实连到了这台机器」的证据。 */
  remoteHostname?: string | null
  /** 非空表示 SSH 链路有明确错误（端口不可达 / 凭据错误 / 命令失败）。 */
  sshError?: string | null
  checkedAt: string
  /**
   * 探测到的真实规格（登录后读远端 /etc/os-release、nproc、/proc/meminfo）。
   * 后端会同步回写主机记录，所以探测一次就能纠正添加时手填的错值。
   */
  actualOs?: string
  actualCpuCores?: number
  actualMemMb?: number
}

export interface ServiceTarget {
  env: string
  ansibleGroup: string
  port: number
  replicas: number
}

export interface Service {
  id: string
  key: string
  name: string
  owner: string
  repoUrl: string
  jenkinsJob: string
  runtime: string
  deployMode: string
  /** 制品类型：image / jar / war */
  artifactType: string
  healthCheckUrl: string
  /** 平台内构建：默认拉取的代码分支 */
  defaultBranch?: string
  /** 平台内构建：仓库内 Dockerfile 相对路径，空串 = 根目录 Dockerfile */
  dockerfilePath: string
  /** 平台内构建参数（JSON 数组，形如 ["K=V","A=B"]） */
  buildArgs: string
  /** 是否已配置 git 访问凭据（凭据本身不回传） */
  hasGitCred: boolean
  /** 构建工具链的服务级覆盖：空串表示沿用「构建工具链」页面里的默认值 */
  buildImage: string
  /** 服务级编译命令覆盖（多行，每行一条）；空串表示沿用工具链默认命令 */
  buildCommands: string
  /** 服务级运行基础镜像覆盖（Dockerfile 的 BASE_IMAGE）；空串表示沿用工具链默认 */
  buildBaseImage: string
  targets: ServiceTarget[]
  /** 最近一次成功 K8s 发布的目标；没有 K8s 发布历史时为 undefined */
  k8sTarget?: {
    clusterId: string
    clusterName: string
    namespace: string
    deployment: string
    workloadKind?: string
    /** 最近一次发布配的镜像仓库（不含 tag），用于脚本预览拼出真实地址 */
    imageRepo?: string
  }
  /** 最近一次成功发布的目标类型：k8s / vm；没有发布历史时为空 */
  lastTargetType?: 'k8s' | 'vm'
}

export type ReleaseStatus =
  | 'pending_approval'
  | 'approved'
  | 'deploying'
  | 'rolling_back'
  | 'success'
  | 'failed'
  | 'rejected'
  | 'cancelled'

export type DeployTargetType = 'k8s' | 'vm'

export interface DeployTarget {
  type: DeployTargetType
  clusterId?: string
  namespace?: string
  deployment?: string
  container?: string
  /** 工作负载类型：Deployment / StatefulSet；空按 Deployment */
  workloadKind?: 'Deployment' | 'StatefulSet'
  /** 首次发布、工作负载不存在时用于创建它的 YAML */
  manifest?: string
  imageRepo?: string
  registryId?: string
  hostIds?: string[]
  ansibleGroup?: string
  deployCmd?: string
  restartCmd?: string
  healthUrl?: string
  /** 制品类型：image / jar / war，虚拟机非镜像部署时用 */
  artifactType?: string
  /** jar / war 部署时的制品下载地址或文件名 */
  artifact?: string
}

export interface K8sOptions {
  namespaces: { name: string; status: string; age: string }[]
  deployments: { name: string; namespace: string; image: string; replicas: number; kind?: 'Deployment' | 'StatefulSet' }[]
  defaultNamespace: string
}

export interface ReleaseStep {
  id: string
  seq: number
  name: string
  status: 'pending' | 'running' | 'success' | 'failed' | 'skipped'
  detail: string
  startedAt: string | null
  finishedAt: string | null
}

export interface Release {
  id: string
  serviceId: string
  serviceName: string
  serviceKey: string
  jenkinsJob: string
  env: string
  version: string
  branch: string
  commitSha: string
  status: ReleaseStatus
  requestedBy: string
  requestedByName: string
  approvedByName: string | null
  approvedAt: string | null
  rejectReason: string | null
  jenkinsBuildNo: number | null
  failureReason: string | null
  startedAt: string | null
  finishedAt: string | null
  createdAt: string
  updatedAt: string
  steps: ReleaseStep[]
  running: boolean
  targetType: DeployTargetType
  target: DeployTarget
  dryRun: boolean
  skipBuild: boolean
  registryId: string
  redeployFrom: string
  image: string
  /** 用户编辑过的 Jenkinsfile；空串表示平台默认生成 */
  pipeline?: string
  /** 多级会签链的级名；空数组表示单级审批 */
  approvalChain?: string[]
  /** 会签进度：第几级 / 共几级 */
  approvalSeq?: number
  approvalTotal?: number
  approvalLevel?: string
  /** 灰度放量序列（百分比）；空数组表示不灰度 */
  grayWeights?: number[]
  /** 回滚来源发布单 id；非空表示本单是回滚单 */
  rollbackFrom?: string
  /** 回滚目标版本 */
  rollbackToVersion?: string
}

export interface ReleaseStats {
  total: number
  success: number
  failed: number
  running: number
  pending: number
  successRate: number
}

export interface Approval {
  id: string
  releaseId: string
  status: 'pending' | 'approved' | 'rejected'
  serviceName: string
  serviceKey: string
  env: string
  version: string
  releaseStatus: string
  requestedById: string
  requestedByName: string
  decidedByName: string | null
  comment: string
  decidedAt: string | null
  createdAt: string
  /** 会签进度：第几级 / 共几级 */
  seq?: number
  total?: number
  levelName?: string
}

export interface ApprovalList {
  items: Approval[]
  pendingCount: number
}

export interface DeploymentBrief {
  id: string
  status: string
  operatorName: string
  createdAt: string
  finishedAt?: string
  output?: string
}

export interface ConfigItem {
  id: string
  serviceId: string
  serviceName: string
  serviceKey: string
  env: string
  name: string
  format: string
  version: number
  updatedBy: string
  updatedAt: string
  lineCount: number
  hasSecrets: boolean
  lastDeployment: DeploymentBrief | null
}

export interface ConfigDetail extends ConfigItem {
  content: string
  deployments: DeploymentBrief[]
}

export interface AuditEntry {
  id: string
  actorId: string
  actorName: string
  action: string
  targetType: string
  targetId: string
  detail: string
  ip: string
  createdAt: string
}

export interface OverviewResponse {
  hosts: HostSummary
  metricsMode: string
  metricsSource: string
  releases: ReleaseStats
  approvals: { pending: number }
  recentReleases: Release[]
}

export interface TerminalTicket {
  ticket: string
  path: string
  expiresInSec: number
  host: { id: string; name: string; ip: string }
}

// ── 外部集成（Jenkins / GitLab） ─────────────────────────────

export interface Integration {
  id: string
  kind: 'jenkins' | 'gitlab' | 'gitee'
  name: string
  baseUrl: string
  username: string
  hasSecret: boolean
  verifySsl: boolean
  enabled: boolean
  lastStatus: string
  lastCheckedAt: string | null
  lastError: string
  createdAt: string
}

export interface IntegrationTest {
  ok: boolean
  message: string
  identity: string
  version: string
  latencyMs: number
  checkedAt: string
}

export interface ServiceBindings {
  jenkinsIntegrationId: string
  gitlabIntegrationId: string
  gitlabProject: string
  defaultBranch: string
  jenkinsName: string
  gitlabName: string
}

export interface GitLabBranch {
  name: string
  default: boolean
  protected: boolean
  commit: { id: string; shortId: string; title: string; createdAt: string }
}

// ── 自定义监控 / 大屏 ───────────────────────────────────────

export interface Datasource {
  id: string
  name: string
  kind: string
  baseUrl: string
  authType: string
  username: string
  hasSecret: boolean
  isDefault: boolean
  enabled: boolean
  lastStatus: string
  lastCheckedAt: string | null
  lastError: string
  panelCount: number
  createdAt: string
}

export interface MonitorPanel {
  id: string
  datasourceId: string
  title: string
  query: string
  unit: string
  kind: string
  span: number
  sort: number
  warn: number
  crit: number
  datasource?: string
  series?: MetricSeries[]
  value?: number
  level?: string
  error?: string
}

export interface MetricSeries {
  labels: Record<string, string>
  value: number
  points: { ts: string; value: number }[]
}

export interface ComponentHealth {
  key: string
  label: string
  healthy: number
  warning: number
  critical: number
  unknown: number
  total: number
  score: number
}

export interface BigScreen {
  generatedAt: string
  kpi: {
    hosts: number
    onlineHosts: number
    offlineHosts: number
    degradedHosts: number
    services: number
    clusters: number
    healthyClusters: number
    datasources: number
    healthyDatasources: number
    runningRelease: number
    pendingApprove: number
    failedRelease: number
    successRelease: number
    openFindings: number
  }
  health: ComponentHealth[]
  hosts: {
    name: string; ip: string; env: string; status: string
    cpuPct: number; memPct: number; diskPct: number; hasData: boolean
  }[]
  panels: MonitorPanel[]
  datasources: Datasource[]
  metricsSource: string
}

// ── K8s ─────────────────────────────────────────────────────

export interface K8sCluster {
  id: string
  name: string
  description: string
  apiServer: string
  authType: string
  hasCredential: boolean
  skipTlsVerify: boolean
  defaultNamespace: string
  enabled: boolean
  lastStatus: string
  lastCheckedAt: string | null
  lastError: string
  createdAt: string
}

export interface K8sEvent {
  namespace: string
  kind: string
  name: string
  type: string
  reason: string
  message: string
  count: number
  lastSeen: string
}

export interface K8sSummary {
  nodes: { name: string; status: string; roles: string[]; version: string; cpu: string; memory: string; internalIp: string; age: string; unschedulable: boolean }[]
  namespaces: { name: string; status: string; age: string }[]
  deployments: { name: string; namespace: string; image: string; replicas: number; readyReplicas: number; availableReplicas: number; status: string; age: string }[]
  pods: { name: string; namespace: string; node: string; phase: string; ready: string; restarts: number; ip: string; age: string; reason: string; containers: string[] }[]
  events: K8sEvent[]
  warnings: string[]
  generatedAt: string
}

/** 资源浏览器：一种可浏览的 K8s 资源类型（内置资源或 CRD 自定义资源）。 */
export interface K8sResourceKind {
  key: string
  apiVersion: string
  group: string
  version: string
  segment: string
  kind: string
  namespaced: boolean
  category: string
  custom: boolean
}

export interface K8sResourceColumn {
  key: string
  label: string
}

/** 列表行：固定字段 + 类型专属 values（后端已压成字符串）。 */
export interface K8sResourceItem {
  name: string
  namespace: string
  status: string
  statusType: string
  age: string
  createdAt: string
  values: Record<string, string>
  labels?: Record<string, string>
  warning: boolean
}

export interface K8sResourceList {
  kind: K8sResourceKind
  columns: K8sResourceColumn[]
  items: K8sResourceItem[]
  warnings: string[]
}

// ── AIOps ───────────────────────────────────────────────────

export interface Finding {
  id: string
  fingerprint: string
  title: string
  severity: 'critical' | 'warning' | 'info'
  category: string
  target: string
  metric: string
  value: number
  threshold: number
  evidence: string
  analysis: string
  suggestion: string
  status: 'open' | 'acknowledged' | 'resolved'
  detectedAt: string
  updatedAt: string
}

export interface AiopsRun {
  categories?: string[]
  hostServices?: { host: string; ip: string; source: string; services: string[] }[]
  engine: string
  scanned: number
  newCount: number
  resolved: number
  durationMs: number
  warnings: string[]
  findings: Finding[]
  rules: Record<string, number>
  llmEnabled: boolean
  llmModel: string
  lastRunAt: string
}

/** 一轮巡检的留档记录，findings 仅在详情接口返回。 */
export interface AiopsRunRecord {
  id: string
  runAt: string
  engine: string
  categories: string[]
  scanned: number
  newCount: number
  resolved: number
  durationMs: number
  warnings: string[]
  llmEnabled: boolean
  llmModel: string
  findings?: Finding[]
}

export interface AiopsModel {
  id: string
  name: string
  baseUrl: string
  hasApiKey: boolean
  model: string
  timeoutMs: number
  isDefault: boolean
  enabled: boolean
  createdAt: string
  updatedAt: string
}

export interface AiopsMcpAgent {
  id: string
  name: string
  transport: 'sse' | 'http'
  url: string
  hasToken: boolean
  description: string
  enabled: boolean
  createdAt: string
  updatedAt: string
}

// ── 镜像仓库 ──────────────────────────────────────────────

export interface ImageRegistry {
  id: string
  name: string
  kind: 'docker' | 'harbor'
  url: string
  imageHost: string
  username: string
  project: string
  imagePrefix: string
  hasCredential: boolean
  insecureTls: boolean
  isDefault: boolean
  enabled: boolean
  lastStatus: string
  lastCheckedAt: string | null
  lastError: string
  createdAt: string
}

export interface RegistryOptions {
  items: { id: string; name: string; kind: string; host: string; imagePrefix: string }[]
  defaultId: string
  defaultName: string
}

export interface RegistryImage {
  name: string
  project: string
  artifactCount: number
  updatedAt: string
}

export interface RegistryTag {
  name: string
  digest: string
  size: number
  pushedAt: string
}

export interface RegistryTest {
  ok: boolean
  message: string
  version: string
  latencyMs: number
  checkedAt: string
}

// ── 用户与权限 ────────────────────────────────────────────
export interface UserAccount {
  id: string
  email: string
  name: string
  role: Role
  roleLabel: string
  createdAt: string
}

export interface UserList {
  items: UserAccount[]
}

// ── 全局设置 ──────────────────────────────────────────────

export interface SettingField {
  key: string
  label: string
  description: string
  kind: 'text' | 'password' | 'number' | 'select' | 'switch'
  options?: string[]
  value: string
  secret: boolean
  configured: boolean
}

export interface SettingGroup {
  key: string
  label: string
  fields: SettingField[]
}

export interface SettingsView {
  groups: SettingGroup[]
}


// ── Docker 环境 ─────────────────────────────────────────────

export interface DockerHost {
  id: string
  name: string
  ipAddress: string
  sshPort: number
  sshUser: string
  hasCredential: boolean
  dockerVersion: string
  description: string
  status: string
  lastCheckedAt: string | null
  lastError: string
  createdAt: string
}

export interface DockerTestResult {
  ok: boolean
  version: string
  message: string
  latencyMs: number
  checkedAt: string
}

export interface DockerSummary {
  serverVersion: string
  apiVersion: string
  os: string
  architecture: string
  kernel: string
  storageDriver: string
  rootDir: string
  containers: number
  containersRunning: number
  containersPaused: number
  containersStopped: number
  images: number
  cpus: number
  memoryBytes: number
}

export interface DockerContainer {
  id: string
  name: string
  image: string
  state: string
  status: string
  ports: string
  command: string
  createdAt: string
  runningFor: string
}

export interface DockerImage {
  id: string
  repository: string
  tag: string
  digest: string
  size: string
  createdAt: string
  createdSince: string
  dangling: boolean
}


// ── 智能助手 ───────────────────────────────────────────────

export interface AssistantStatus {
  configured: boolean
  model: string
  name: string
  source: string
  error?: string
  /** 全局开关：设置 → 智能助手「允许助手发起变更」。 */
  writeEnabled: boolean
  /** 当前账号是否有发布/回滚权限（管理员、运维）。 */
  canWrite: boolean
}

export interface AssistantModel {
  id: string
  name: string
  model: string
  isDefault: boolean
}

export interface AssistantToolTrace {
  name: string
  summary: string
}

/** 助手生成的待确认变更提案：确认前不会真正下发。 */
export interface AssistantActionProposal {
  token: string
  type: 'release' | 'quick_release' | 'rollback' | 'cancel' | 'retry'
  title: string
  service?: string
  env?: string
  version?: string
  releaseId?: string
  note?: string
  expiresAt: string
}

/** 确认执行后的发布单结果。 */
export interface AssistantActionResult {
  type: string
  releaseId: string
  serviceName: string
  env: string
  version: string
  status: string
  message: string
}

export interface AssistantReply {
  answer: string
  model: string
  source: string
  tools: AssistantToolTrace[]
  actions: AssistantActionProposal[]
}

export interface AssistantChatResponse {
  reply: AssistantReply
}

export interface AssistantActionResponse {
  result: AssistantActionResult
}

// ── 流水线（第二阶段 DAG 引擎）────────────────────────────────
// 字段与后端 model 包一一对应，不做二次映射。

export type PipelineStatus =
  | 'pending'
  | 'queued'
  | 'running'
  | 'success'
  | 'failed'
  | 'canceled'
  | 'timeout'
  | 'waiting_approval'
  | 'skipped'

export interface PipelineStepDef {
  position?: { x: number; y: number }
  key: string
  name: string
  plugin?: string
  input?: Record<string, unknown>
  needs?: string[]
  condition?: string
  retries?: number
  timeoutSec?: number
  continueOnError?: boolean
  approval?: boolean
}

export interface PipelineStageDef {
  key: string
  name: string
  steps: PipelineStepDef[]
}

export interface PipelineDefinition {
  version: number
  stages: PipelineStageDef[]
  timeoutSec?: number
  maxParallel?: number
  /** YAML 里声明的非密钥变量，随版本快照固定（优先级低于平台变量表） */
  variables?: Record<string, string>
}

export interface Pipeline {
  id: string
  name: string
  description: string
  enabled: boolean
  latestVersion: number
  createdAt: string
  updatedAt: string
  /** 定义来源：inline=平台内编辑，git=绑定代码仓库文件 */
  sourceType?: 'inline' | 'git' | string
  sourceServiceId?: string
  sourceBranch?: string
  sourcePath?: string
  sourceCommit?: string
}

export interface PipelineVersion {
  id: string
  version: number
  note: string
  createdBy: string
  createdAt: string
  configHash: string
}

export interface PipelineVariable {
  key: string
  value?: string
  secret: boolean
  hasValue?: boolean
  updatedAt?: string
}

/** 详情接口：头信息 + 最新配置 + 版本列表 + 掩码后的变量。 */
export interface PipelineDetail extends Pipeline {
  definition: PipelineDefinition
  /** 最新版本保存的 YAML 原文（旧版本/纯可视化创建时由后端按定义渲染） */
  yaml?: string
  versions: PipelineVersion[]
  variables: PipelineVariable[]
  /** 仅绑定仓库（sourceType=git）时返回：推送触发地址与共享密钥 */
  webhookPath?: string
  webhookToken?: string
}

/** 推送触发结果（/api/v1/webhooks/git/{id} 的响应）。 */
export interface PipelinePushResult {
  executionId?: string
  version?: number
  synced?: boolean
  ignored?: boolean
  duplicate?: boolean
}

/** 从 Git 仓库导入流水线的入参。 */
export interface PipelineImportInput {
  name?: string
  description?: string
  enabled?: boolean
  serviceId: string
  branch?: string
  path?: string
  note?: string
}

export interface PipelineExecutionSummary {
  id: string
  pipelineId: string
  pipelineName: string
  versionId: string
  version: number
  status: PipelineStatus
  trigger: string
  actor: string
  cancelRequested: boolean
  error: string
  createdAt: string
  startedAt: string
  finishedAt: string
}

export interface PipelineStageExecution {
  id: string
  executionId: string
  stageKey: string
  name: string
  seq: number
  status: PipelineStatus
  startedAt: string
  finishedAt: string
}

export interface PipelineStepExecution {
  id: string
  executionId: string
  stageKey: string
  stepKey: string
  name: string
  plugin: string
  status: PipelineStatus
  attempts: number
  continueOnError: boolean
  startedAt: string
  finishedAt: string
  error: string
  output?: Record<string, unknown>
}

export interface PipelineApproval {
  id: string
  executionId: string
  stepKey: string
  status: 'pending' | 'approved' | 'rejected' | string
  requestedAt: string
  decidedAt: string
  decidedBy: string
  comment: string
}

/** 审批中心里的流水线审批：带流水线与执行上下文。 */
export interface PipelineApprovalItem extends PipelineApproval {
  pipelineId: string
  pipelineName: string
  executionStatus: PipelineStatus
  stepName: string
}

export interface PipelineApprovalList {
  items: PipelineApprovalItem[]
  pendingCount: number
}

export interface PipelineArtifact {
  id: string
  executionId: string
  stepKey: string
  name: string
  kind: string
  ref: string
  digest: string
  size: number
  createdAt: string
}

export interface PipelineExecutionDetail extends PipelineExecutionSummary {
  variables?: Record<string, string>
  snapshot: PipelineDefinition
  stages: PipelineStageExecution[]
  steps: PipelineStepExecution[]
  approvals: PipelineApproval[]
  artifacts: PipelineArtifact[]
}

/** 执行事件：type 取值见后端 events 包，前端按类型分支渲染。 */
export interface PipelineEvent {
  id: number
  type: string
  executionId: string
  stepKey?: string
  status?: string
  message?: string
  data?: Record<string, unknown>
  createdAt: string
}

export interface PipelinePlugin {
  name: string
  version: string
  description: string
  category: string
}

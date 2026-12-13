<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import PodTerminal from '@/components/PodTerminal.vue'
import ResourceFormEditor from '@/components/k8s/ResourceFormEditor.vue'
import { formModeOf } from '@/lib/k8sFormKinds'
import { request } from '@/lib/api'
import type { K8sCluster, K8sEvent, K8sResourceColumn, K8sResourceItem, K8sResourceKind, K8sResourceList, K8sSummary } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import { toastError } from '@/lib/toast'

const { t, te } = useI18n()
const auth = useAuthStore()
const qc = useQueryClient()

const activeId = ref('')
const namespace = ref('')
const activeKey = ref('deployments')
const search = ref('')

// ── 集群列表 / 集群管理 ──────────────────────────────────────

const dialogVisible = ref(false)
const editingId = ref('')
const saving = ref(false)
const testingId = ref('')
const loadingConfig = ref(false)
const draftTesting = ref(false)
const draftResult = ref<{ ok: boolean; message: string } | null>(null)

const form = reactive({
  name: '', description: '', apiServer: '', authType: 'token' as 'token' | 'kubeconfig',
  token: '', kubeconfig: '', caCert: '', skipTlsVerify: false,
  defaultNamespace: 'default', enabled: true,
})

const { data: clustersData, isLoading: clustersLoading, refetch: refetchClusters } = useQuery({
  queryKey: ['k8s-clusters'],
  queryFn: () => request<{ items: K8sCluster[] }>('/api/k8s'),
})

watch(clustersData, (value) => {
  if (!activeId.value && value?.items?.length) activeId.value = value.items[0].id
}, { immediate: true })

const clusters = computed(() => clustersData.value?.items ?? [])
const activeCluster = computed(() => clusters.value.find((c) => c.id === activeId.value))

watch(activeId, () => {
  namespace.value = ''
  search.value = ''
})

function openCreate() {
  editingId.value = ''
  draftResult.value = null
  Object.assign(form, { name: '', description: '', apiServer: '', authType: 'token', token: '', kubeconfig: '', caCert: '', skipTlsVerify: false, defaultNamespace: 'default', enabled: true })
  dialogVisible.value = true
}

async function openEdit(row: K8sCluster) {
  editingId.value = row.id
  draftResult.value = null
  Object.assign(form, {
    name: row.name, description: row.description ?? '', apiServer: row.apiServer, authType: row.authType, token: '', kubeconfig: '',
    caCert: '', skipTlsVerify: row.skipTlsVerify, defaultNamespace: row.defaultNamespace, enabled: row.enabled,
  })
  dialogVisible.value = true
  // kubeconfig 是整份长文本，只有管理员/运维能读取回显；token 仍不回显。
  loadingConfig.value = true
  try {
    const res = await request<{ config: { kubeconfig: string; caCert: string } }>(`/api/k8s/${row.id}/config`)
    if (editingId.value !== row.id) return
    form.kubeconfig = res.config.kubeconfig ?? ''
    form.caCert = res.config.caCert ?? ''
  } catch (e) { toastError(e, t('k8s.loadConfigFailed')) }
  finally { loadingConfig.value = false }
}

// 草稿测试：直接用弹窗里还没保存的值试连，失败原因先看清楚再决定是否保存。
async function testDraftConnection() {
  if (form.authType === 'token' && (!form.apiServer.trim() || (!editingId.value && !form.token.trim()))) {
    ElMessage.warning(t('k8s.tokenRequired')); return
  }
  if (form.authType === 'kubeconfig' && !editingId.value && !form.kubeconfig.trim()) {
    ElMessage.warning(t('k8s.kubeconfigRequired')); return
  }
  draftTesting.value = true
  draftResult.value = null
  try {
    const res = await request<{ result: { ok: boolean; message: string; version: string; latencyMs: number } }>('/api/k8s/test', {
      method: 'POST',
      body: { ...form, clusterId: editingId.value },
    })
    draftResult.value = {
      ok: res.result.ok,
      message: res.result.ok
        ? `${res.result.message} · ${res.result.version} · ${res.result.latencyMs}ms`
        : res.result.message,
    }
  } catch (e) { toastError(e, t('k8s.testFailed')) }
  finally { draftTesting.value = false }
}

async function saveCluster() {
  if (!form.name.trim()) { ElMessage.warning(t('k8s.nameRequired')); return }
  if (form.authType === 'token' && (!form.apiServer.trim() || (!editingId.value && !form.token.trim()))) {
    ElMessage.warning(t('k8s.tokenRequired')); return
  }
  if (form.authType === 'kubeconfig' && !editingId.value && !form.kubeconfig.trim()) {
    ElMessage.warning(t('k8s.kubeconfigRequired')); return
  }
  saving.value = true
  try {
    await request(editingId.value ? `/api/k8s/${editingId.value}` : '/api/k8s', {
      method: editingId.value ? 'PATCH' : 'POST', body: { ...form },
    })
    ElMessage.success(t('k8s.saved'))
    dialogVisible.value = false
    qc.invalidateQueries({ queryKey: ['k8s-clusters'] })
    refetchClusters()
  } catch (e) { toastError(e, t('k8s.saveFailed')) }
  finally { saving.value = false }
}

async function testCluster(row: K8sCluster) {
  testingId.value = row.id
  try {
    const res = await request<{ result: { ok: boolean; message: string; version: string; latencyMs: number } }>(`/api/k8s/${row.id}/test`, { method: 'POST' })
    res.result.ok ? ElMessage.success(`${res.result.message} · ${res.result.version}`) : ElMessage.warning(res.result.message)
    refetchClusters()
  } catch (e) { toastError(e, t('k8s.testFailed')) }
  finally { testingId.value = '' }
}

async function removeCluster(row: K8sCluster) {
  try { await ElMessageBox.confirm(t('k8s.deleteConfirm', { name: row.name }), t('k8s.deleteTitle'), { type: 'warning' }) } catch { return }
  try {
    await request(`/api/k8s/${row.id}`, { method: 'DELETE' })
    if (activeId.value === row.id) activeId.value = ''
    ElMessage.success(t('k8s.deleted'))
    refetchClusters()
  } catch (e) { toastError(e, t('k8s.deleteFailed')) }
}

// ── 主标签页：集群管理 / 工作负载 / 网络 / 存储 / 配置 / 集群资源 ────

type TabKey = 'clusters' | 'workloads' | 'network' | 'storage' | 'config' | 'cluster' | 'more'

interface TabDefinition {
  key: TabKey
  icon: string
  kinds: string[]
}

// 每个标签页对应一组资源类型；具体可用项以集群实际返回的 kinds 为准，
// 这样 CRD 缺失、RBAC 受限时不会出现点了没反应的空白页。
const TAB_DEFINITIONS: TabDefinition[] = [
  { key: 'workloads', icon: 'Box', kinds: ['pods', 'deployments', 'statefulsets', 'daemonsets', 'jobs', 'cronjobs', 'replicasets', 'replicationcontrollers'] },
  { key: 'network', icon: 'Connection', kinds: ['services', 'ingresses', 'endpoints', 'endpointslices', 'networkpolicies', 'ingressclasses'] },
  { key: 'storage', icon: 'Coin', kinds: ['persistentvolumeclaims', 'persistentvolumes', 'storageclasses'] },
  { key: 'config', icon: 'Document', kinds: ['configmaps', 'secrets', 'serviceaccounts', 'horizontalpodautoscalers', 'poddisruptionbudgets', 'priorityclasses', 'limitranges', 'resourcequotas'] },
  { key: 'cluster', icon: 'Monitor', kinds: ['nodes', 'namespaces', 'events'] },
]

const TAB_LABEL_KEYS: Record<TabKey, string> = {
  clusters: 'k8s.tabClusters',
  workloads: 'k8s.tabWorkloads',
  network: 'k8s.tabNetwork',
  storage: 'k8s.tabStorage',
  config: 'k8s.tabConfig',
  cluster: 'k8s.tabCluster',
  more: 'k8s.tabMore',
}

const activeTab = ref<TabKey>('clusters')
const clusterKeyword = ref('')

const filteredClusters = computed(() => {
  const kw = clusterKeyword.value.trim().toLowerCase()
  if (!kw) return clusters.value
  return clusters.value.filter((c) => [c.name, c.apiServer, c.description, c.defaultNamespace]
    .some((v) => (v ?? '').toLowerCase().includes(kw)))
})

const kindsByKey = computed(() => new Map(kinds.value.map((k) => [k.key, k])))

const tabGroups = computed(() => TAB_DEFINITIONS
  .map((def) => ({
    ...def,
    kinds: def.kinds
      .map((key) => kindsByKey.value.get(key))
      .filter((k): k is K8sResourceKind => Boolean(k)),
  }))
  )

const moreKinds = computed(() => {
  const used = new Set(TAB_DEFINITIONS.flatMap((def) => def.kinds))
  return kinds.value.filter((k) => !used.has(k.key))
})

const activeGroup = computed(() => tabGroups.value.find((g) => g.key === activeTab.value) ?? null)
const tabKinds = computed(() => (activeTab.value === 'more' ? moreKinds.value : activeGroup.value?.kinds ?? []))

function tabLabel(key: TabKey): string {
  return t(TAB_LABEL_KEYS[key])
}

function switchTab(key: TabKey) {
  activeTab.value = key
  search.value = ''
  if (key === 'clusters') return
  const list = key === 'more' ? moreKinds.value : tabGroups.value.find((g) => g.key === key)?.kinds ?? []
  if (list.length && !list.some((k) => k.key === activeKey.value)) {
    activeKey.value = list[0].key
  }
}

function selectKindInTab(key: string) {
  activeKey.value = key
  search.value = ''
}

function selectCluster(row: K8sCluster) {
  if (activeId.value !== row.id) activeId.value = row.id
}

function clusterStatusLabel(status?: string): string {
  if (status === 'ok') return t('k8s.statusOk')
  if (status === 'failed') return t('k8s.statusFailed')
  return t('k8s.statusUnknown')
}

// ── 集群容量：节点总量 + 运行态统计 ─────────────────────────

const { data: summaryData, isFetching: summaryFetching, error: summaryError, refetch: refetchSummary } = useQuery({
  queryKey: ['k8s-summary', activeId],
  queryFn: () => request<{ summary: K8sSummary }>(`/api/k8s/${activeId.value}/summary`),
  enabled: computed(() => Boolean(activeId.value)),
  staleTime: 30_000,
})

const summary = computed(() => summaryData.value?.summary ?? null)

// 概要请求失败（集群不可达、凭据解不开）时，容量面板要显示原因而不是一片 0。
const summaryErrorText = computed(() => {
  const err = summaryError.value
  if (!err) return ''
  return `${t('k8s.summaryFailed')}：${err instanceof Error ? err.message : String(err)}`
})

/** "4" => 4 核，"4000m" => 4 核。 */
function parseCPU(value?: string): number {
  const text = (value ?? '').trim()
  if (!text) return 0
  if (text.endsWith('m')) return (Number(text.slice(0, -1)) || 0) / 1000
  return Number(text) || 0
}

/** Kubernetes 的内存容量是 "<数字>Ki" 这类带单位的字符串。 */
function parseMemory(value?: string): number {
  const text = (value ?? '').trim()
  if (!text) return 0
  const units: Record<string, number> = {
    Ki: 1024, Mi: 1024 ** 2, Gi: 1024 ** 3, Ti: 1024 ** 4,
    K: 1000, M: 1000 ** 2, G: 1000 ** 3, T: 1000 ** 4,
  }
  const match = /^([\d.]+)\s*([A-Za-z]*)$/.exec(text)
  if (!match) return 0
  return (Number(match[1]) || 0) * (units[match[2]] ?? 1)
}

function formatMemory(bytes: number): string {
  if (!bytes) return '—'
  const gib = bytes / 1024 ** 3
  if (gib >= 1024) return `${(gib / 1024).toFixed(2)} TiB`
  return gib >= 1 ? `${gib.toFixed(1)} GiB` : `${(bytes / 1024 ** 2).toFixed(0)} MiB`
}

const capacity = computed(() => {
  const nodes = summary.value?.nodes ?? []
  let cpu = 0
  let memory = 0
  let ready = 0
  for (const node of nodes) {
    cpu += parseCPU(node.cpu)
    memory += parseMemory(node.memory)
    if (node.status === 'Ready') ready++
  }
  const pods = summary.value?.pods ?? []
  const running = pods.filter((p) => p.phase === 'Running').length
  const deployments = summary.value?.deployments ?? []
  const deploymentsReady = deployments.filter((d) => d.replicas > 0 && d.readyReplicas >= d.replicas).length
  return {
    cpu: Math.round(cpu * 10) / 10,
    memory,
    memoryText: formatMemory(memory),
    nodes: nodes.length,
    nodesReady: ready,
    nodesPercent: nodes.length ? Math.round((ready / nodes.length) * 100) : 0,
    pods: pods.length,
    podsRunning: running,
    podsPercent: pods.length ? Math.round((running / pods.length) * 100) : 0,
    deployments: deployments.length,
    deploymentsReady,
    namespaces: summary.value?.namespaces?.length ?? 0,
  }
})

function refreshView() {
  refetchClusters()
  if (!activeId.value) return
  refetchSummary()
  if (activeTab.value !== 'clusters') refetchList()
}

// ── 资源类型 / 命名空间 / 列表 ───────────────────────────────

const { data: kindsData, isFetching: kindsFetching, error: kindsError, refetch: refetchKinds } = useQuery({
  queryKey: ['k8s-kinds', activeId],
  queryFn: () => request<{ kinds: K8sResourceKind[]; warnings: string[] }>(`/api/k8s/${activeId.value}/resources/kinds`),
  enabled: computed(() => Boolean(activeId.value)),
  staleTime: 60_000,
})

const { data: optionsData } = useQuery({
  queryKey: ['k8s-options', activeId],
  queryFn: () => request<{ namespaces: { name: string }[]; defaultNamespace: string }>(`/api/k8s/${activeId.value}/options`),
  enabled: computed(() => Boolean(activeId.value)),
  staleTime: 60_000,
})

const kinds = computed(() => kindsData.value?.kinds ?? [])
const kindsWarnings = computed(() => kindsData.value?.warnings ?? [])
const kindsErrorMessage = computed(() => {
  const err = kindsError.value
  if (!err) return ''
  return err instanceof Error ? err.message : String(err)
})
const namespaces = computed(() => optionsData.value?.namespaces?.map((n) => n.name) ?? [])
const defaultNamespace = computed(() => optionsData.value?.defaultNamespace || 'default')
const activeKind = computed(() => kinds.value.find((k) => k.key === activeKey.value) ?? null)
const categoryOrder = ['workload', 'network', 'config', 'storage', 'access', 'cluster', 'more', 'custom']

const groupedKinds = computed(() => categoryOrder
  .map((key) => ({ key, kinds: kinds.value.filter((k) => k.category === key) }))
  )

// 左侧资源类型栏：整体可收起，分组也可折叠，选择记在本地。
const railCollapsed = ref(false)
try { railCollapsed.value = localStorage.getItem('k8s.railCollapsed') === '1' } catch { /* 存储不可用时忽略 */ }
// 「更多资源」默认折起，保持常用资源一屏可见。
const foldedGroups = ref<string[]>(['more'])

function toggleRail() {
  railCollapsed.value = !railCollapsed.value
  try { localStorage.setItem('k8s.railCollapsed', railCollapsed.value ? '1' : '0') } catch { /* ignore */ }
}

function toggleGroup(key: string) {
  foldedGroups.value = foldedGroups.value.includes(key)
    ? foldedGroups.value.filter((k) => k !== key)
    : [...foldedGroups.value, key]
}

function isFolded(key: string) {
  return foldedGroups.value.includes(key)
}

// 切换集群后，自定义资源类型可能不存在：回落到 Deployment，避免一直 404。
watch(kinds, (list) => {
  if (!list.length) return
  if (!list.some((k) => k.key === activeKey.value)) activeKey.value = 'deployments'
})

const { data: listData, isFetching: listFetching, error: listError, refetch: refetchList } = useQuery({
  queryKey: ['k8s-resources', activeId, activeKey, namespace],
  queryFn: () => {
    const params = new URLSearchParams()
    if (namespace.value) params.set('namespace', namespace.value)
    return request<{ list: K8sResourceList }>(
      `/api/k8s/${activeId.value}/resources/${encodeURIComponent(activeKey.value)}?${params}`,
    )
  },
  enabled: computed(() => Boolean(activeId.value) && Boolean(activeKind.value)),
  // 副本调整后 Pod 需要几秒到几十秒才就绪，5 秒轮询让「就绪」状态实时跟上。
  refetchInterval: 5_000,
})

const list = computed<K8sResourceList | null>(() => listData.value?.list ?? null)
const listErrorMessage = computed(() => {
  const err = listError.value
  if (!err) return ''
  return err instanceof Error ? err.message : String(err)
})
const dynamicColumns = computed(() => list.value?.columns ?? [])
const showNamespaceColumn = computed(() => Boolean(activeKind.value?.namespaced) && !namespace.value)

const filteredItems = computed(() => {
  const items = list.value?.items ?? []
  const kw = search.value.trim().toLowerCase()
  if (!kw) return items
  return items.filter((it) => [it.name, it.namespace, it.status, ...Object.values(it.values)]
    .some((v) => (v ?? '').toLowerCase().includes(kw)))
})

const refreshedAt = computed(() => {
  const items = list.value?.items ?? []
  return items.length ? new Date().toLocaleTimeString() : ''
})

function selectKind(key: string) {
  activeKey.value = key
  search.value = ''
}

function kindLabel(kind: K8sResourceKind) {
  const key = `k8s.res.${kind.key}`
  return te(key) ? t(key) : kind.kind
}

// 每个分组一套标题色，互不重复，方便扫视定位模块。
const groupPalette: Record<string, { color: string; bg: string }> = {
  workload: { color: '#2563eb', bg: '#e8efff' },
  network: { color: '#0e7490', bg: '#e0f5fa' },
  config: { color: '#7c3aed', bg: '#f2eafe' },
  storage: { color: '#ea580c', bg: '#ffefe4' },
  access: { color: '#db2777', bg: '#fde8f2' },
  cluster: { color: '#059669', bg: '#e3f7ee' },
  more: { color: '#64748b', bg: '#eef2f6' },
  custom: { color: '#b45309', bg: '#fdf0dd' },
}

function groupStyle(category: string) {
  const palette = groupPalette[category] ?? groupPalette.workload
  return { '--group': palette.color, '--group-bg': palette.bg }
}

function categoryLabel(category: string) {
  const map: Record<string, string> = {
    workload: 'k8s.categoryWorkload', network: 'k8s.categoryNetwork', config: 'k8s.categoryConfig',
    storage: 'k8s.categoryStorage', access: 'k8s.categoryAccess', cluster: 'k8s.categoryCluster',
    more: 'k8s.categoryMore', custom: 'k8s.categoryCustom',
  }
  const key = map[category]
  return key && te(key) ? t(key) : category
}

function columnLabel(col: K8sResourceColumn) {
  const key = `k8s.cols.${col.key}`
  return te(key) ? t(key) : col.label
}

function tagType(type?: string) {
  return ['success', 'warning', 'danger', 'info'].includes(type ?? '') ? type as 'success' | 'warning' | 'danger' | 'info' : 'info'
}

/** 就绪列（ready，如 1/1）：全部就绪绿色，部分就绪橙色，0 个就绪红色。 */
function readyClass(row: K8sResourceItem, col: K8sResourceColumn): string {
  if (col.key !== 'ready') return ''
  const m = /^(\d+)\s*\/\s*(\d+)$/.exec(String(row.values[col.key] ?? ''))
  if (!m) return ''
  const ready = Number(m[1])
  const total = Number(m[2])
  if (total === 0) return ''
  if (ready === total) return 'ready-ok'
  return ready === 0 ? 'ready-bad' : 'ready-warn'
}

const SCALE_KEYS = ['deployments', 'statefulsets', 'replicasets', 'replicationcontrollers']
const RESTART_KEYS = ['deployments', 'statefulsets', 'daemonsets']
const canScaleKind = computed(() => SCALE_KEYS.includes(activeKey.value))
const canRestartKind = computed(() => RESTART_KEYS.includes(activeKey.value))
const isPodKind = computed(() => activeKey.value === 'pods')

// ── 行操作 ───────────────────────────────────────────────────

function handleCommand(command: string, row: K8sResourceItem) {
  switch (command) {
    case 'edit': openDetail(row, 'form'); break
    case 'yaml': openDetail(row, 'yaml', true); break
    case 'scale': scaleResource(row); break
    case 'restart': restartResource(row); break
    case 'logs': openLogs(row); break
    case 'exec': openTerminal(row); break
    case 'delete': deleteResource(row); break
  }
}

async function scaleResource(row: K8sResourceItem) {
  const current = Number(row.values.replicas ?? row.values.ready?.split('/')?.[1] ?? 1) || 1
  try {
    const { value } = await ElMessageBox.prompt(
      t('k8s.scalePrompt', { ns: row.namespace, name: row.name }),
      t('k8s.scaleTitle'),
      { inputValue: String(current), inputPattern: /^\d{1,3}$/, inputErrorMessage: t('k8s.scaleInputError') },
    )
    const replicas = Number(value)
    if (replicas > 200) { ElMessage.warning(t('k8s.scaleTooMany')); return }
    await request(`/api/k8s/${activeId.value}/resources/${encodeURIComponent(activeKey.value)}/${encodeURIComponent(row.name)}/scale`, {
      method: 'POST', body: { namespace: row.namespace, replicas },
    })
    ElMessage.success(t('k8s.scaleDone', { n: replicas }))
    refetchList()
  } catch (e) {
    if (e instanceof Error && e.message) ElMessage.error(e.message)
  }
}

async function restartResource(row: K8sResourceItem) {
  try {
    await ElMessageBox.confirm(t('k8s.restartConfirm', { ns: row.namespace, name: row.name }), t('k8s.restartTitle'), { type: 'warning' })
  } catch { return }
  try {
    await request(`/api/k8s/${activeId.value}/resources/${encodeURIComponent(activeKey.value)}/${encodeURIComponent(row.name)}/restart`, {
      method: 'POST', body: { namespace: row.namespace },
    })
    ElMessage.success(t('k8s.restartDone'))
    refetchList()
  } catch (e) { toastError(e, t('k8s.opFailed')) }
}

async function deleteResource(row: K8sResourceItem) {
  const kind = activeKind.value?.kind || ''
  try {
    await ElMessageBox.confirm(
      t('k8s.deleteResourceConfirm', { kind, name: row.namespace ? `${row.namespace}/${row.name}` : row.name }),
      t('k8s.deleteResourceTitle'),
      { type: 'warning', confirmButtonText: t('k8s.delete'), cancelButtonText: t('k8s.cancel') },
    )
  } catch { return }
  try {
    const params = new URLSearchParams()
    if (row.namespace) params.set('namespace', row.namespace)
    await request(`/api/k8s/${activeId.value}/resources/${encodeURIComponent(activeKey.value)}/${encodeURIComponent(row.name)}?${params}`, { method: 'DELETE' })
    ElMessage.success(t('k8s.resourceDeleted'))
    if (drawerItem.value?.name === row.name) drawerVisible.value = false
    refetchList()
  } catch (e) { toastError(e, t('k8s.opFailed')) }
}

// ── 详情抽屉 ─────────────────────────────────────────────────

const drawerVisible = ref(false)
const drawerTab = ref<'overview' | 'form' | 'yaml' | 'events'>('overview')
const drawerItem = ref<K8sResourceItem | null>(null)
const drawerObject = ref<Record<string, any> | null>(null)
const objectLoading = ref(false)
const yamlText = ref('')
const yamlDraft = ref('')
const yamlLoading = ref(false)
const yamlSaving = ref(false)
const yamlEditing = ref(false)
const drawerEvents = ref<K8sEvent[]>([])
const eventsLoading = ref(false)

const drawerMeta = computed<Record<string, any>>(() => (drawerObject.value?.metadata as Record<string, any>) ?? {})
const labelEntries = computed(() => Object.entries((drawerMeta.value.labels ?? {}) as Record<string, string>))
const annotationEntries = computed(() => Object.entries((drawerMeta.value.annotations ?? {}) as Record<string, string>)
  .map(([key, value]) => ({ key, value: String(value) })))

function onRowClick(row: K8sResourceItem) {
  openDetail(row)
}

function openDetail(row: K8sResourceItem, tab: 'overview' | 'form' | 'yaml' | 'events' = 'overview', autoEditYaml = false) {
  // 没有图形化表单的资源类型（CRD、events 等）回退到概览。
  if (tab === 'form' && !formTabVisible.value) tab = 'overview'
  drawerItem.value = row
  drawerTab.value = tab
  drawerObject.value = null
  yamlText.value = ''
  yamlDraft.value = ''
  yamlEditing.value = false
  drawerEvents.value = []
  drawerVisible.value = true
  // 表单模式自己会拉对象，避免重复请求。
  if (tab === 'form') void ensureFormLoaded()
  else loadObject()
  if (tab === 'yaml') {
    void loadYaml().then(() => {
      if (autoEditYaml && auth.canWrite && yamlText.value) startYamlEdit()
    })
  }
  if (tab === 'events') loadEvents()
}

/** 抽屉头部的「编辑」：直接切到图形化表单。 */
/** 抽屉头部的「图形化编辑」：workload 走容器表单，其余可写类型走通用表单。 */
function editWorkload() {
  drawerTab.value = 'form'
  void ensureFormLoaded()
}

/** 切到表单页时按形态加载：workload 填充容器表单，generic 只需实时对象。 */
async function ensureFormLoaded() {
  if (formMode.value === 'workload') await prepareWorkloadForm()
  else await ensureDrawerObject()
}

/** 通用表单需要实时对象作为初始值；已有就不重复拉。 */
async function ensureDrawerObject() {
  if (!drawerItem.value || drawerObject.value) return
  await loadObject()
}

/** 抽屉头部的「编辑 YAML」：切到 YAML 编辑器并直接进入编辑态。 */
async function editYaml() {
  drawerTab.value = 'yaml'
  if (!yamlText.value) await loadYaml()
  if (auth.canWrite && yamlText.value) startYamlEdit()
}

function onDrawerTab(name: string | number) {
  if (name === 'form') void ensureFormLoaded()
  if (name === 'yaml' && !yamlText.value) loadYaml()
  if (name === 'events' && !drawerEvents.value.length) loadEvents()
}

function objectParams(row: K8sResourceItem) {
  const params = new URLSearchParams()
  if (row.namespace) params.set('namespace', row.namespace)
  return params.toString()
}

async function loadObject() {
  if (!drawerItem.value || !activeId.value) return
  objectLoading.value = true
  try {
    const res = await request<{ object: Record<string, any> }>(
      `/api/k8s/${activeId.value}/resources/${encodeURIComponent(activeKey.value)}/${encodeURIComponent(drawerItem.value.name)}?${objectParams(drawerItem.value)}`,
    )
    drawerObject.value = res.object
  } catch (e) {
    toastError(e, t('k8s.objectLoadFailed'))
  } finally { objectLoading.value = false }
}

async function loadYaml() {
  if (!drawerItem.value || !activeId.value) return
  yamlLoading.value = true
  try {
    const res = await request<{ yaml: string }>(
      `/api/k8s/${activeId.value}/resources/${encodeURIComponent(activeKey.value)}/${encodeURIComponent(drawerItem.value.name)}/yaml?${objectParams(drawerItem.value)}`,
    )
    yamlText.value = res.yaml
    yamlDraft.value = res.yaml
  } catch (e) {
    yamlText.value = e instanceof Error ? e.message : t('k8s.yamlFailed')
  } finally { yamlLoading.value = false }
}

async function loadEvents() {
  if (!drawerItem.value || !activeId.value) return
  eventsLoading.value = true
  try {
    const res = await request<{ events: K8sEvent[] }>(
      `/api/k8s/${activeId.value}/resources/${encodeURIComponent(activeKey.value)}/${encodeURIComponent(drawerItem.value.name)}/events?${objectParams(drawerItem.value)}`,
    )
    drawerEvents.value = res.events ?? []
  } catch {
    drawerEvents.value = []
  } finally { eventsLoading.value = false }
}

function startYamlEdit() {
  yamlDraft.value = yamlText.value
  yamlEditing.value = true
}

function cancelYamlEdit() {
  yamlDraft.value = yamlText.value
  yamlEditing.value = false
}

async function saveYaml() {
  if (!drawerItem.value || !activeId.value) return
  yamlSaving.value = true
  try {
    await request(`/api/k8s/${activeId.value}/resources/${encodeURIComponent(activeKey.value)}/${encodeURIComponent(drawerItem.value.name)}?${objectParams(drawerItem.value)}`, {
      method: 'PUT', body: { yaml: yamlDraft.value },
    })
    ElMessage.success(t('k8s.yamlSaved'))
    yamlEditing.value = false
    await loadYaml()
    loadObject()
    refetchList()
  } catch (e) {
    toastError(e, t('k8s.opFailed'))
  } finally { yamlSaving.value = false }
}

// ── 图形化编辑工作负载 ──────────────────────────────────────
// 只暴露最常用的字段（副本数 / 镜像 / 端口 / 环境变量 / 资源配额 / 启动命令），
// 其余配置由服务端从实时对象保留；复杂改动仍走 YAML 标签页。

interface WorkloadEnvRow { name: string; value: string; valueFrom?: Record<string, any> }
interface WorkloadPortRow { name: string; containerPort: number; protocol: string }
interface WorkloadContainerForm {
  name: string
  image: string
  imagePullPolicy: string
  ports: WorkloadPortRow[]
  env: WorkloadEnvRow[]
  reqCpu: string
  reqMem: string
  limCpu: string
  limMem: string
  command: string
  args: string
}

const EDITABLE_WORKLOAD_KINDS = new Set([
  'pods', 'deployments', 'statefulsets', 'daemonsets', 'replicasets',
  'replicationcontrollers', 'jobs', 'cronjobs',
])
const workloadEditable = computed(() => EDITABLE_WORKLOAD_KINDS.has(activeKey.value))
/** 当前资源类型的图形化编辑形态：workload 用本页表单，generic 用通用表单组件。 */
const formMode = computed(() => formModeOf(activeKey.value))
const formTabVisible = computed(() => formMode.value !== 'none')
/** 能真正改字段的类型才给「编辑」按钮；readonly 类型（events/endpoints）只能看。 */
const formEditable = computed(() => formMode.value === 'workload' || formMode.value === 'generic')
const supportsReplicasEdit = computed(() =>
  ['deployments', 'statefulsets', 'replicasets', 'replicationcontrollers'].includes(activeKey.value))
const isCronJob = computed(() => activeKey.value === 'cronjobs')

const workloadLoading = ref(false)
const workloadSaving = ref(false)
const workloadForm = reactive({
  replicas: 1,
  schedule: '',
  suspend: false,
  containers: [] as WorkloadContainerForm[],
})

/** 带 Pod 模板的字段路径：CronJob 多两层，Pod 直接就是 spec。 */
function podSpecOf(obj: Record<string, any> | null): Record<string, any> | null {
  if (!obj) return null
  if (activeKey.value === 'pods') return obj.spec ?? null
  if (activeKey.value === 'cronjobs') return obj.spec?.jobTemplate?.spec?.template?.spec ?? null
  return obj.spec?.template?.spec ?? null
}

function envRefText(valueFrom: Record<string, any>): string {
  const ref = valueFrom.secretKeyRef ?? valueFrom.configMapKeyRef ?? valueFrom.fieldRef ?? valueFrom.resourceFieldRef
  if (!ref) return t('k8s.editEnvRef')
  const src = valueFrom.secretKeyRef ? 'secret' : valueFrom.configMapKeyRef ? 'configMap' : 'ref'
  return `${src}:${ref.name ?? ''}${ref.key ? '/' + ref.key : ''}`
}

function fillWorkloadForm() {
  const obj = drawerObject.value
  const spec = podSpecOf(obj)
  if (!obj || !spec) return
  workloadForm.replicas = Number(obj.spec?.replicas ?? 1)
  workloadForm.schedule = String(obj.spec?.schedule ?? '')
  workloadForm.suspend = Boolean(obj.spec?.suspend ?? false)
  workloadForm.containers = ((spec.containers as any[]) ?? []).map((c: any) => ({
    name: String(c.name ?? ''),
    image: String(c.image ?? ''),
    imagePullPolicy: String(c.imagePullPolicy ?? ''),
    ports: ((c.ports as any[]) ?? []).map((p: any) => ({
      name: String(p.name ?? ''),
      containerPort: Number(p.containerPort ?? 0),
      protocol: String(p.protocol ?? 'TCP'),
    })),
    env: ((c.env as any[]) ?? []).map((e: any) => (e.valueFrom
      ? { name: String(e.name ?? ''), value: '', valueFrom: e.valueFrom as Record<string, any> }
      : { name: String(e.name ?? ''), value: String(e.value ?? '') })),
    reqCpu: String(c.resources?.requests?.cpu ?? ''),
    reqMem: String(c.resources?.requests?.memory ?? ''),
    limCpu: String(c.resources?.limits?.cpu ?? ''),
    limMem: String(c.resources?.limits?.memory ?? ''),
    command: ((c.command as string[]) ?? []).join('\n'),
    args: ((c.args as string[]) ?? []).join('\n'),
  }))
}

async function prepareWorkloadForm() {
  if (!drawerItem.value) return
  if (!drawerObject.value) {
    workloadLoading.value = true
    try { await loadObject() } finally { workloadLoading.value = false }
  }
  fillWorkloadForm()
}

function splitLines(text: string): string[] {
  return text.split('\n').map((s) => s.trim()).filter(Boolean)
}

async function saveWorkloadForm() {
  if (!drawerItem.value || !activeId.value) return
  workloadSaving.value = true
  try {
    const body: Record<string, any> = {
      containers: workloadForm.containers.map((c) => ({
        name: c.name,
        image: c.image.trim(),
        imagePullPolicy: c.imagePullPolicy,
        ports: c.ports
          .filter((p) => p.containerPort > 0)
          .map((p) => ({ name: p.name.trim(), containerPort: p.containerPort, protocol: p.protocol || 'TCP' })),
        // 引用类（ConfigMap/Secret）原样回传，服务端会保留 valueFrom。
        env: c.env
          .filter((e) => e.name.trim())
          .map((e) => (e.valueFrom
            ? { name: e.name.trim(), valueFrom: e.valueFrom }
            : { name: e.name.trim(), value: e.value })),
        resources: {
          requests: { cpu: c.reqCpu.trim(), memory: c.reqMem.trim() },
          limits: { cpu: c.limCpu.trim(), memory: c.limMem.trim() },
        },
        command: splitLines(c.command),
        args: splitLines(c.args),
      })),
    }
    if (supportsReplicasEdit.value) body.replicas = workloadForm.replicas
    if (isCronJob.value) {
      body.schedule = workloadForm.schedule
      body.suspend = workloadForm.suspend
    }
    await request(`/api/k8s/${activeId.value}/resources/${encodeURIComponent(activeKey.value)}/${encodeURIComponent(drawerItem.value.name)}/workload?${objectParams(drawerItem.value)}`, {
      method: 'PUT', body,
    })
    ElMessage.success(t('k8s.editSaved'))
    await loadObject()
    fillWorkloadForm()
    refetchList()
  } catch (e) {
    toastError(e, t('k8s.editSaveFailed'))
  } finally { workloadSaving.value = false }
}

// ── 通用资源图形化编辑 ──────────────────────────────────────
// 除工作负载外的资源（Service / Ingress / ConfigMap / Secret / PVC / Node …）
// 由 ResourceFormEditor 渲染按类型区分的表单，提交的是「改动字段的局部对象」，
// 服务端合并到实时对象后再 PUT，未在表单里出现的字段原样保留。

const resourceFormSaving = ref(false)

async function saveResourceForm(patch: Record<string, any>) {
  if (!drawerItem.value || !activeId.value) return
  resourceFormSaving.value = true
  try {
    await request(
      `/api/k8s/${activeId.value}/resources/${encodeURIComponent(activeKey.value)}/${encodeURIComponent(drawerItem.value.name)}/form?${objectParams(drawerItem.value)}`,
      { method: 'PUT', body: patch },
    )
    ElMessage.success(t('k8s.editSaved'))
    await loadObject()
    refetchList()
  } catch (e) {
    toastError(e, t('k8s.editSaveFailed'))
  } finally {
    resourceFormSaving.value = false
  }
}

// ── 新建资源 ─────────────────────────────────────────────────

const createVisible = ref(false)
const creating = ref(false)
const createForm = reactive({ kindKey: '', namespace: '', yaml: '' })
const createMode = ref<'form' | 'yaml'>('form')

interface KVRow { key: string; value: string }

const resourceForm = reactive({
  name: '',
  image: '',
  containerName: 'app',
  replicas: 1,
  containerPort: 80,
  schedule: '*/5 * * * *',
  serviceType: 'ClusterIP',
  servicePort: 80,
  targetPort: 80,
  selectorApp: '',
  host: '',
  path: '/',
  pathType: 'Prefix',
  backendService: '',
  backendPort: 80,
  secretType: 'Opaque',
  data: [{ key: '', value: '' }] as KVRow[],
  storageSize: '1Gi',
  accessMode: 'ReadWriteOnce',
  storageClass: '',
  hpaTarget: '',
  hpaMin: 1,
  hpaMax: 5,
  cpuPercent: 80,
  pdbMin: 1,
  pdbSelector: '',
  priorityValue: 1000,
  priorityDefault: false,
})

const WORKLOAD_KINDS = [
  'pods', 'deployments', 'statefulsets', 'daemonsets', 'replicasets',
  'replicationcontrollers', 'jobs', 'cronjobs',
]

// 目前提供图形化表单的资源类型；其余类型自动回落到 YAML 创建。
const FORM_KINDS = new Set([
  ...WORKLOAD_KINDS,
  'services', 'ingresses', 'configmaps', 'secrets', 'namespaces', 'serviceaccounts',
  'persistentvolumeclaims', 'horizontalpodautoscalers', 'poddisruptionbudgets', 'priorityclasses',
])

const createKind = computed(() => kinds.value.find((k) => k.key === createForm.kindKey) ?? null)
const formSupported = computed(() => Boolean(createKind.value && FORM_KINDS.has(createKind.value.key)))

const formGroup = computed(() => {
  const key = createKind.value?.key ?? ''
  if (WORKLOAD_KINDS.includes(key)) return 'workload'
  if (['services', 'ingresses', 'configmaps', 'secrets', 'persistentvolumeclaims',
    'horizontalpodautoscalers', 'poddisruptionbudgets', 'priorityclasses'].includes(key)) return key
  if (key === 'namespaces' || key === 'serviceaccounts') return 'simple'
  return ''
})

const supportsReplicas = computed(() =>
  ['deployments', 'statefulsets', 'replicasets', 'replicationcontrollers'].includes(createKind.value?.key ?? ''))

function resetResourceForm() {
  Object.assign(resourceForm, {
    name: '', image: '', containerName: 'app', replicas: 1, containerPort: 80,
    schedule: '*/5 * * * *', serviceType: 'ClusterIP', servicePort: 80, targetPort: 80,
    selectorApp: '', host: '', path: '/', pathType: 'Prefix', backendService: '', backendPort: 80,
    secretType: 'Opaque', data: [{ key: '', value: '' }],
    storageSize: '1Gi', accessMode: 'ReadWriteOnce', storageClass: '',
    hpaTarget: '', hpaMin: 1, hpaMax: 5, cpuPercent: 80,
    pdbMin: 1, pdbSelector: '', priorityValue: 1000, priorityDefault: false,
  })
}

function resourceTemplate() {
  const kind = createKind.value
  if (!kind) return ''
  const lines = [
    `apiVersion: ${kind.apiVersion}`,
    `kind: ${kind.kind}`,
    'metadata:',
    `  name: ${kind.kind.toLowerCase()}-example`,
  ]
  if (kind.namespaced) lines.push(`  namespace: ${createForm.namespace || defaultNamespace.value}`)
  lines.push('  labels:', '    app.kubernetes.io/managed-by: ops-platform')
  return lines.join('\n') + '\n'
}

function openCreateResource() {
  createForm.kindKey = activeKey.value
  createForm.namespace = namespace.value || defaultNamespace.value
  resetResourceForm()
  createForm.yaml = resourceTemplate()
  createMode.value = formSupported.value ? 'form' : 'yaml'
  createVisible.value = true
}

watch(() => createForm.kindKey, () => {
  resetResourceForm()
  createForm.yaml = resourceTemplate()
  if (!formSupported.value) createMode.value = 'yaml'
})

// 命名空间下拉框是创建目标的权威来源：同步写回 YAML，避免两处不一致。
watch(() => createForm.namespace, (ns) => {
  if (!createVisible.value || !createKind.value?.namespaced || !ns || !createForm.yaml) return
  const line = `  namespace: ${ns}`
  createForm.yaml = /^ {2}namespace: .*$/m.test(createForm.yaml)
    ? createForm.yaml.replace(/^ {2}namespace: .*$/m, line)
    : createForm.yaml.replace(/^(metadata:\n)/m, `$1${line}\n`)
})

function dataMap() {
  const out: Record<string, string> = {}
  for (const row of resourceForm.data) {
    const key = row.key.trim()
    if (key) out[key] = row.value
  }
  return out
}

// 把图形化表单转成资源对象；返回 null 表示校验未通过（已提示）。
function buildResourceManifest(): Record<string, any> | null {
  const kind = createKind.value
  if (!kind) { ElMessage.warning(t('k8s.resourceTypeRequired')); return null }
  const name = resourceForm.name.trim()
  if (!name) { ElMessage.warning(t('k8s.nameRequired')); return null }

  const meta: Record<string, any> = { name }
  if (kind.namespaced) meta.namespace = createForm.namespace || defaultNamespace.value
  const labels = { app: name }
  const key = kind.key

  if (WORKLOAD_KINDS.includes(key)) {
    const image = resourceForm.image.trim()
    if (!image) { ElMessage.warning(t('k8s.formImageRequired')); return null }
    const container: Record<string, any> = {
      name: resourceForm.containerName.trim() || 'app',
      image,
    }
    const port = Number(resourceForm.containerPort)
    if (Number.isFinite(port) && port > 0) {
      container.ports = [{ containerPort: port }]
    }
    const podSpec: Record<string, any> = { containers: [container] }
    if (key === 'jobs' || key === 'cronjobs') podSpec.restartPolicy = 'Never'
    const template = { metadata: { labels }, spec: podSpec }
    const replicas = Math.max(0, Number(resourceForm.replicas) || 0)

    switch (key) {
      case 'pods':
        return { apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta, spec: podSpec }
      case 'daemonsets':
        return {
          apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta,
          spec: { selector: { matchLabels: labels }, template },
        }
      case 'jobs':
        return { apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta, spec: { template } }
      case 'cronjobs':
        return {
          apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta,
          spec: { schedule: resourceForm.schedule.trim() || '*/5 * * * *', jobTemplate: { spec: { template } } },
        }
      case 'statefulsets':
        return {
          apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta,
          spec: { serviceName: name, replicas, selector: { matchLabels: labels }, template },
        }
      case 'replicationcontrollers':
        // RC 的 selector 是普通 map，不是 LabelSelector。
        return {
          apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta,
          spec: { replicas, selector: labels, template },
        }
      default:
        return {
          apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta,
          spec: { replicas, selector: { matchLabels: labels }, template },
        }
    }
  }

  switch (key) {
    case 'services': {
      const port = Math.max(1, Number(resourceForm.servicePort) || 80)
      return {
        apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta,
        spec: {
          type: resourceForm.serviceType,
          selector: { app: resourceForm.selectorApp.trim() || name },
          ports: [{ port, targetPort: Math.max(1, Number(resourceForm.targetPort) || port), protocol: 'TCP' }],
        },
      }
    }
    case 'ingresses': {
      const backend = resourceForm.backendService.trim() || name
      const rule: Record<string, any> = {
        http: {
          paths: [{
            path: resourceForm.path.trim() || '/',
            pathType: resourceForm.pathType,
            backend: {
              service: { name: backend, port: { number: Math.max(1, Number(resourceForm.backendPort) || 80) } },
            },
          }],
        },
      }
      if (resourceForm.host.trim()) rule.host = resourceForm.host.trim()
      return { apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta, spec: { rules: [rule] } }
    }
    case 'configmaps':
      return { apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta, data: dataMap() }
    case 'secrets':
      return {
        apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta,
        type: resourceForm.secretType, stringData: dataMap(),
      }
    case 'namespaces':
    case 'serviceaccounts':
      return { apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta }
    case 'persistentvolumeclaims': {
      const spec: Record<string, any> = {
        accessModes: [resourceForm.accessMode],
        resources: { requests: { storage: resourceForm.storageSize.trim() || '1Gi' } },
      }
      if (resourceForm.storageClass.trim()) spec.storageClassName = resourceForm.storageClass.trim()
      return { apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta, spec }
    }
    case 'horizontalpodautoscalers': {
      const target = resourceForm.hpaTarget.trim()
      if (!target) { ElMessage.warning(t('k8s.formHpaTargetRequired')); return null }
      return {
        apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta,
        spec: {
          scaleTargetRef: { apiVersion: 'apps/v1', kind: 'Deployment', name: target },
          minReplicas: Math.max(1, Number(resourceForm.hpaMin) || 1),
          maxReplicas: Math.max(1, Number(resourceForm.hpaMax) || 1),
          metrics: [{
            type: 'Resource',
            resource: {
              name: 'cpu',
              target: { type: 'Utilization', averageUtilization: Math.max(1, Number(resourceForm.cpuPercent) || 80) },
            },
          }],
        },
      }
    }
    case 'poddisruptionbudgets':
      return {
        apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta,
        spec: {
          minAvailable: Math.max(0, Number(resourceForm.pdbMin) || 0),
          selector: { matchLabels: { app: resourceForm.pdbSelector.trim() || name } },
        },
      }
    case 'priorityclasses':
      return {
        apiVersion: kind.apiVersion, kind: kind.kind, metadata: meta,
        value: Number(resourceForm.priorityValue) || 0,
        globalDefault: resourceForm.priorityDefault,
      }
    default:
      return null
  }
}

async function submitCreate() {
  const kind = createKind.value
  if (!kind) { ElMessage.warning(t('k8s.resourceTypeRequired')); return }

  let yaml = ''
  if (createMode.value === 'form') {
    const manifest = buildResourceManifest()
    if (!manifest) return
    // JSON 是合法的 YAML，后端会统一按 YAML 解析。
    yaml = JSON.stringify(manifest)
  } else {
    if (!createForm.yaml.trim()) { ElMessage.warning(t('k8s.yamlRequired')); return }
    yaml = createForm.yaml
  }

  creating.value = true
  try {
    const params = new URLSearchParams()
    if (kind.namespaced && createForm.namespace) params.set('namespace', createForm.namespace)
    await request(`/api/k8s/${activeId.value}/resources/${encodeURIComponent(createForm.kindKey)}?${params}`, {
      method: 'POST', body: { yaml },
    })
    ElMessage.success(t('k8s.created'))
    createVisible.value = false
    activeKey.value = createForm.kindKey
    // 新建 Namespace / CRD 后，下拉框和左侧资源类型也要跟着刷新。
    qc.invalidateQueries({ queryKey: ['k8s-resources'] })
    qc.invalidateQueries({ queryKey: ['k8s-options'] })
    qc.invalidateQueries({ queryKey: ['k8s-kinds'] })
  } catch (e) {
    toastError(e, t('k8s.opFailed'))
  } finally { creating.value = false }
}

// ── Pod 日志 / 终端 ─────────────────────────────────────────

const logsVisible = ref(false)
const logsLoading = ref(false)
const logsTarget = ref<K8sResourceItem | null>(null)
const logContainer = ref('')
const logTail = ref(300)
const logText = ref('')

function podContainers(row: K8sResourceItem): string[] {
  return (row.values.containers ?? '').split(',').map((c) => c.trim()).filter(Boolean)
}

const logsContainers = computed(() => (logsTarget.value ? podContainers(logsTarget.value) : []))

async function openLogs(row: K8sResourceItem) {
  logsTarget.value = row
  logContainer.value = podContainers(row)[0] ?? ''
  logTail.value = 300
  logText.value = ''
  logsVisible.value = true
  await loadLogs()
}

async function loadLogs() {
  if (!logsTarget.value || !activeId.value) return
  logsLoading.value = true
  try {
    const params = new URLSearchParams({ namespace: logsTarget.value.namespace, tailLines: String(logTail.value) })
    if (logContainer.value) params.set('container', logContainer.value)
    const res = await request<{ logs: string }>(
      `/api/k8s/${activeId.value}/pods/${encodeURIComponent(logsTarget.value.name)}/logs?${params}`,
    )
    logText.value = res.logs?.trimEnd() || t('k8s.logEmpty')
  } catch (e) {
    logText.value = e instanceof Error ? e.message : t('k8s.logFailed')
  } finally { logsLoading.value = false }
}

const terminalVisible = ref(false)
const terminalPod = ref<{ name: string; namespace: string; containers: string[] } | null>(null)
const terminalContainer = ref('')

function openTerminal(row: K8sResourceItem) {
  const containers = podContainers(row)
  terminalContainer.value = containers[0] ?? ''
  terminalPod.value = { name: row.name, namespace: row.namespace, containers }
  terminalVisible.value = true
}

async function copyText(text: string, successKey: string) {
  if (!text) return
  try {
    await navigator.clipboard.writeText(text)
    ElMessage.success(t(successKey))
  } catch {
    ElMessage.warning(t('terminal.clipboardDenied'))
  }
}
</script>

<template>
  <div class="page k8s-page">
    <section class="hero">
      <div class="hero-main">
        <span class="hero-icon"><el-icon><Monitor /></el-icon></span>
        <div>
          <h1 class="hero-title">{{ t('k8s.title') }}</h1>
          <p class="hero-desc">{{ t('k8s.desc') }}</p>
        </div>
      </div>
      <div class="hero-actions">
        <span class="tiny muted">{{ t('k8s.managedCount', { n: clusters.length }) }}</span>
        <el-button :loading="clustersLoading" @click="refreshView">
          <el-icon><Refresh /></el-icon>{{ t('k8s.refresh') }}
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate">
          <el-icon><Plus /></el-icon>{{ t('k8s.addCluster') }}
        </el-button>
      </div>
    </section>

    <div class="tabs-bar">
      <button
        type="button"
        class="tab-btn"
        :class="{ active: activeTab === 'clusters' }"
        @click="switchTab('clusters')"
      >
        <el-icon><Grid /></el-icon>
        <span>{{ tabLabel('clusters') }}</span>
        <span v-if="clusters.length" class="tab-count">{{ clusters.length }}</span>
      </button>
      <button
        v-for="group in tabGroups"
        :key="group.key"
        type="button"
        class="tab-btn"
        :class="{ active: activeTab === group.key }"
        @click="switchTab(group.key)"
      >
        <el-icon><component :is="group.icon" /></el-icon>
        <span>{{ tabLabel(group.key) }}</span>
      </button>
      <button
        v-if="moreKinds.length"
        type="button"
        class="tab-btn"
        :class="{ active: activeTab === 'more' }"
        @click="switchTab('more')"
      >
        <el-icon><MoreFilled /></el-icon>
        <span>{{ tabLabel('more') }}</span>
      </button>
    </div>

    <!-- 集群管理：左侧卡片列表 + 右侧容量面板 -->
    <section v-if="activeTab === 'clusters'" class="cluster-layout">
      <div class="cluster-cards" v-loading="clustersLoading">
        <div class="cluster-search">
          <el-input v-model="clusterKeyword" clearable :placeholder="t('k8s.clusterKeyword')">
            <template #prefix><el-icon><Search /></el-icon></template>
          </el-input>
        </div>

        <article
          v-for="c in filteredClusters"
          :key="c.id"
          class="cluster-card"
          :class="{ selected: c.id === activeId, offline: c.lastStatus !== 'ok' }"
          @click="selectCluster(c)"
        >
          <header class="cluster-card-head">
            <span class="dot" :class="c.lastStatus === 'ok' ? 'dot-ok' : c.lastStatus === 'failed' ? 'dot-bad' : 'dot-idle'"></span>
            <strong class="cluster-name" :title="c.name">{{ c.name }}</strong>
            <el-tag
              size="small"
              effect="plain"
              :type="c.lastStatus === 'ok' ? 'success' : c.lastStatus === 'failed' ? 'danger' : 'info'"
            >{{ clusterStatusLabel(c.lastStatus) }}</el-tag>
          </header>
          <div class="cluster-api mono" :title="c.apiServer || t('k8s.kubeconfigAddr')">{{ c.apiServer || t('k8s.kubeconfigAddr') }}</div>
          <p class="cluster-desc">{{ c.description || t('k8s.noDescription') }}</p>
          <div v-if="c.lastError" class="tiny err-text">{{ c.lastError }}</div>
          <footer class="cluster-card-foot">
            <span class="tiny muted mono">{{ c.defaultNamespace }} · {{ c.authType }}</span>
            <div class="cluster-ops" @click.stop>
              <el-button link size="small" :loading="testingId === c.id" @click="testCluster(c)">{{ t('k8s.test') }}</el-button>
              <el-button link size="small" @click="openEdit(c)">{{ t('k8s.edit') }}</el-button>
              <el-button v-if="auth.canWrite" link size="small" type="danger" @click="removeCluster(c)">{{ t('k8s.delete') }}</el-button>
            </div>
          </footer>
        </article>

        <el-empty v-if="!clusters.length" :description="t('k8s.emptyClusters')" :image-size="76">
          <el-button v-if="auth.canWrite" type="primary" @click="openCreate">{{ t('k8s.addFirstCluster') }}</el-button>
        </el-empty>
        <div v-else-if="!filteredClusters.length" class="empty tiny">{{ t('k8s.noMatch') }}</div>
      </div>

      <aside class="cluster-panel" v-loading="summaryFetching">
        <template v-if="activeCluster">
          <div class="panel-head">
            <div class="panel-head-copy">
              <span class="tiny muted">{{ t('k8s.selectedCluster') }}</span>
              <strong class="panel-cluster-name">{{ activeCluster.name }}</strong>
            </div>
            <el-tag
              effect="plain"
              :type="activeCluster.lastStatus === 'ok' ? 'success' : activeCluster.lastStatus === 'failed' ? 'danger' : 'info'"
            >{{ clusterStatusLabel(activeCluster.lastStatus) }}</el-tag>
          </div>

          <el-alert v-if="summaryErrorText" type="error" :closable="false" show-icon class="panel-alert" :title="summaryErrorText" />

          <div class="capacity-title">{{ t('k8s.capacity') }}</div>
          <div class="capacity-cards">
            <div class="capacity-card">
              <span class="capacity-label">{{ t('k8s.cpuCapacity') }}</span>
              <strong class="capacity-value">{{ capacity.cpu }}<i>{{ t('k8s.cores') }}</i></strong>
            </div>
            <div class="capacity-card">
              <span class="capacity-label">{{ t('k8s.memoryCapacity') }}</span>
              <strong class="capacity-value">{{ capacity.memoryText }}</strong>
            </div>
          </div>

          <div class="capacity-meter">
            <div class="meter-head">
              <span>{{ t('k8s.nodesReady') }}</span>
              <span class="mono">{{ capacity.nodesReady }} / {{ capacity.nodes }}</span>
            </div>
            <div class="meter"><i class="ok" :style="{ width: capacity.nodesPercent + '%' }"></i></div>
          </div>
          <div class="capacity-meter">
            <div class="meter-head">
              <span>{{ t('k8s.podsRunning') }}</span>
              <span class="mono">{{ capacity.podsRunning }} / {{ capacity.pods }}</span>
            </div>
            <div class="meter"><i class="brand" :style="{ width: capacity.podsPercent + '%' }"></i></div>
          </div>

          <div class="stat-mini-grid">
            <div class="stat-mini">
              <span>{{ t('k8s.workloadsReady') }}</span>
              <strong>{{ capacity.deploymentsReady }}<i>/{{ capacity.deployments }}</i></strong>
            </div>
            <div class="stat-mini">
              <span>{{ t('k8s.namespacesCount') }}</span>
              <strong>{{ capacity.namespaces }}</strong>
            </div>
          </div>

          <el-alert
            v-if="summary?.warnings?.length"
            type="warning"
            :closable="false"
            show-icon
            class="panel-alert"
          >
            <template #title>{{ t('k8s.warnLimited') }}{{ t('k8s.warnCount', { n: summary?.warnings?.length ?? 0 }) }}</template>
            <template #default>
              <div v-for="(w, i) in summary?.warnings ?? []" :key="i" class="tiny">{{ w }}</div>
            </template>
          </el-alert>

          <dl class="panel-meta">
            <div><dt>API Server</dt><dd class="mono" :title="activeCluster.apiServer">{{ activeCluster.apiServer || t('k8s.kubeconfigAddr') }}</dd></div>
            <div><dt>{{ t('k8s.defaultNamespace') }}</dt><dd>{{ activeCluster.defaultNamespace }}</dd></div>
            <div><dt>{{ t('k8s.clusterDescription') }}</dt><dd>{{ activeCluster.description || t('k8s.noDescription') }}</dd></div>
            <div><dt>{{ t('k8s.authType') }}</dt><dd>{{ activeCluster.authType }}</dd></div>
          </dl>
        </template>
        <el-empty v-else :description="t('k8s.noClusterSelected')" :image-size="70" />
      </aside>
    </section>

    <!-- 资源标签页：工作负载 / 网络 / 存储 / 配置 / 集群资源 -->
    <section v-else-if="activeCluster" class="panel resource-shell">
      <div class="resource-toolbar">
        <el-select v-model="activeId" class="cluster-select">
          <el-option v-for="c in clusters" :key="c.id" :label="c.name" :value="c.id" />
        </el-select>
        <el-select
          v-if="activeKind?.namespaced"
          v-model="namespace"
          clearable
          filterable
          :placeholder="t('k8s.allNamespaces')"
          class="ns-select"
        >
          <el-option v-for="ns in namespaces" :key="ns" :label="ns" :value="ns" />
        </el-select>
        <el-input v-model="search" clearable :placeholder="t('k8s.resourceSearch')" class="resource-search">
          <template #prefix><el-icon><Search /></el-icon></template>
        </el-input>
        <div class="toolbar-right">
          <span v-if="refreshedAt" class="tiny muted">{{ t('k8s.updatedAt') }} {{ refreshedAt }}</span>
          <el-button :loading="listFetching" @click="refetchList()"><el-icon><Refresh /></el-icon></el-button>
          <el-button v-if="auth.canWrite" type="primary" :disabled="!activeKind" @click="openCreateResource">
            <el-icon><Plus /></el-icon>{{ t('k8s.createResource') }}
          </el-button>
        </div>
      </div>

      <div v-if="tabKinds.length > 1" class="subtabs">
        <button
          v-for="k in tabKinds"
          :key="k.key"
          type="button"
          class="subtab-btn"
          :class="{ active: activeKey === k.key }"
          @click="selectKindInTab(k.key)"
        >
          {{ kindLabel(k) }}
          <span v-if="activeKey === k.key" class="subtab-count">{{ filteredItems.length }}</span>
        </button>
      </div>

      <div v-if="!tabKinds.length" class="resource-body">
        <el-alert v-if="kindsErrorMessage" type="error" :title="kindsErrorMessage" :closable="false" show-icon class="resource-alert" />
        <el-empty :description="t('k8s.kindsUnavailable')" :image-size="80">
          <el-button :loading="kindsFetching" @click="refetchKinds()">{{ t('k8s.refresh') }}</el-button>
        </el-empty>
      </div>

      <div v-else class="resource-body">
        <el-alert v-if="kindsErrorMessage" type="error" :title="kindsErrorMessage" :closable="false" show-icon class="resource-alert" />
        <el-alert v-if="kindsWarnings.length" type="warning" :closable="false" show-icon class="resource-alert">
          <template #title>{{ t('k8s.resourceWarnings') }}</template>
          <template #default>
            <div v-for="(w, i) in kindsWarnings" :key="i" class="tiny">{{ w }}</div>
          </template>
        </el-alert>
        <el-alert v-if="listErrorMessage" type="error" :title="listErrorMessage" :closable="false" show-icon class="resource-alert" />

          <el-table
            :data="filteredItems"
            size="small"
            v-loading="listFetching"
            class="resource-table"
            @row-click="onRowClick"
          >
            <el-table-column :label="t('k8s.colName')" min-width="180" show-overflow-tooltip>
              <template #default="{ row }">
                <button class="name-link" @click.stop="openDetail(row)">{{ row.name }}</button>
              </template>
            </el-table-column>
            <el-table-column v-if="showNamespaceColumn" prop="namespace" :label="t('k8s.colNamespace')" width="150" show-overflow-tooltip />
            <el-table-column :label="t('k8s.colStatus')" width="150">
              <template #default="{ row }">
                <el-tag size="small" :type="tagType(row.statusType)" effect="plain">{{ row.status }}</el-tag>
              </template>
            </el-table-column>
            <el-table-column
              v-for="col in dynamicColumns"
              :key="col.key"
              :label="columnLabel(col)"
              min-width="120"
              show-overflow-tooltip
            >
              <template #default="{ row }">
                <span class="mono tiny" :class="readyClass(row, col)">{{ row.values[col.key] || '—' }}</span>
              </template>
            </el-table-column>
            <el-table-column prop="age" :label="t('k8s.age')" width="88" />
            <el-table-column :label="t('k8s.colActions')" width="176" fixed="right" class-name="action-cell">
              <template #default="{ row }">
                <div class="row-actions" @click.stop>
                  <el-button size="small" class="op-btn btn-detail" @click="openDetail(row)">{{ t('k8s.details') }}</el-button>
                  <el-button
                    v-if="formEditable && auth.canWrite"
                    size="small"
                    class="op-btn btn-edit"
                    @click="openDetail(row, 'form')"
                  >{{ t('k8s.editWorkload') }}</el-button>
                  <el-dropdown trigger="click" @command="(cmd: string) => handleCommand(cmd, row)">
                    <el-button size="small" class="op-btn btn-more">
                      <el-icon><MoreFilled /></el-icon>
                    </el-button>
                    <template #dropdown>
                      <el-dropdown-menu>
                        <el-dropdown-item command="yaml"><el-icon><Document /></el-icon>{{ t('k8s.editYaml') }}</el-dropdown-item>
                        <el-dropdown-item v-if="canScaleKind" command="scale"><el-icon><Operation /></el-icon>{{ t('k8s.scale') }}</el-dropdown-item>
                        <el-dropdown-item v-if="canRestartKind" command="restart"><el-icon><RefreshRight /></el-icon>{{ t('k8s.restart') }}</el-dropdown-item>
                        <el-dropdown-item v-if="isPodKind" command="logs"><el-icon><Tickets /></el-icon>{{ t('k8s.logs') }}</el-dropdown-item>
                        <el-dropdown-item v-if="isPodKind && auth.canWrite" command="exec"><el-icon><Monitor /></el-icon>{{ t('k8s.exec') }}</el-dropdown-item>
                        <el-dropdown-item v-if="auth.canWrite" command="delete" divided>
                          <span class="danger-text"><el-icon><Delete /></el-icon>{{ t('k8s.delete') }}</span>
                        </el-dropdown-item>
                      </el-dropdown-menu>
                    </template>
                  </el-dropdown>
                </div>
              </template>
            </el-table-column>
            <template #empty><div class="empty tiny">{{ t('k8s.resourceEmpty') }}</div></template>
          </el-table>
      </div>
    </section>

    <el-empty v-else :description="t('k8s.noClusterSelected')" :image-size="80" />

    <!-- 详情抽屉 -->
    <el-drawer v-model="drawerVisible" size="820px" :with-header="true" destroy-on-close>
      <template #header>
        <div class="drawer-head">
          <div class="drawer-id">
            <div class="drawer-title">{{ drawerItem?.name }}</div>
            <div class="tiny muted">{{ activeKind?.kind }} · {{ drawerItem?.namespace || t('k8s.allNamespaces') }}</div>
          </div>
          <el-tag :type="tagType(drawerItem?.statusType)" effect="plain">{{ drawerItem?.status }}</el-tag>
          <div v-if="formTabVisible" class="drawer-head-actions">
            <el-button size="small" type="primary" plain @click="editWorkload">
              <el-icon><EditPen /></el-icon>{{ t('k8s.editTab') }}
            </el-button>
            <el-button size="small" @click="editYaml">{{ t('k8s.editYaml') }}</el-button>
          </div>
        </div>
      </template>

      <el-tabs v-model="drawerTab" class="detail-tabs" @tab-change="onDrawerTab">
        <el-tab-pane :label="t('k8s.overviewTab')" name="overview">
          <div class="overview" v-loading="objectLoading">
            <el-descriptions :column="2" border size="small">
              <el-descriptions-item :label="t('k8s.colName')">{{ drawerItem?.name }}</el-descriptions-item>
              <el-descriptions-item :label="t('k8s.colNamespace')">{{ drawerItem?.namespace || '—' }}</el-descriptions-item>
              <el-descriptions-item :label="t('k8s.colStatus')">{{ drawerItem?.status }}</el-descriptions-item>
              <el-descriptions-item :label="t('k8s.age')">{{ drawerItem?.age }}</el-descriptions-item>
              <el-descriptions-item :label="t('k8s.apiVersion')">{{ activeKind?.apiVersion }}</el-descriptions-item>
              <el-descriptions-item :label="t('k8s.colType')">{{ activeKind?.kind }}</el-descriptions-item>
              <el-descriptions-item v-for="col in dynamicColumns" :key="col.key" :label="columnLabel(col)">
                {{ drawerItem?.values[col.key] || '—' }}
              </el-descriptions-item>
            </el-descriptions>

            <div class="meta-block">
              <div class="meta-title">{{ t('k8s.labels') }}</div>
              <div v-if="labelEntries.length" class="chip-row">
                <el-tag v-for="[k, v] in labelEntries" :key="k" size="small" effect="plain" class="chip">{{ k }}={{ v }}</el-tag>
              </div>
              <div v-else class="tiny muted">{{ t('k8s.none') }}</div>
            </div>

            <div class="meta-block">
              <div class="meta-title">{{ t('k8s.annotations') }}</div>
              <el-table v-if="annotationEntries.length" :data="annotationEntries" size="small" max-height="300">
                <el-table-column prop="key" label="Key" min-width="220" show-overflow-tooltip />
                <el-table-column prop="value" label="Value" min-width="300" show-overflow-tooltip />
              </el-table>
              <div v-else class="tiny muted">{{ t('k8s.none') }}</div>
            </div>
          </div>
        </el-tab-pane>

        <el-tab-pane v-if="formTabVisible" :label="t('k8s.editTab')" name="form">
          <div v-if="workloadEditable" v-loading="workloadLoading" class="workload-editor">
            <div class="workload-toolbar">
              <span class="tiny muted">{{ t('k8s.editHint') }}</span>
              <div class="yaml-actions">
                <el-button size="small" :disabled="workloadSaving" @click="prepareWorkloadForm">{{ t('k8s.editReset') }}</el-button>
                <el-button
                  v-if="auth.canWrite"
                  size="small"
                  type="primary"
                  :loading="workloadSaving"
                  @click="saveWorkloadForm"
                >{{ t('k8s.editSave') }}</el-button>
              </div>
            </div>

            <div class="edit-grid">
              <div v-if="supportsReplicasEdit" class="edit-field">
                <span class="edit-label">{{ t('k8s.editReplicas') }}</span>
                <el-input-number v-model="workloadForm.replicas" :min="0" :max="1000" size="small" controls-position="right" style="width: 100%" />
              </div>
              <div v-if="isCronJob" class="edit-field">
                <span class="edit-label">{{ t('k8s.editSchedule') }}</span>
                <el-input v-model="workloadForm.schedule" size="small" class="mono" placeholder="*/5 * * * *" />
              </div>
              <div v-if="isCronJob" class="edit-field">
                <span class="edit-label">{{ t('k8s.editSuspend') }}</span>
                <el-switch v-model="workloadForm.suspend" />
              </div>
            </div>

            <div v-for="container in workloadForm.containers" :key="container.name" class="container-card">
              <div class="container-head">
                <span class="mono">{{ container.name }}</span>
                <el-tag size="small" effect="plain">{{ activeKind?.kind }}</el-tag>
              </div>

              <div class="edit-field">
                <span class="edit-label">{{ t('k8s.editImage') }}</span>
                <el-input v-model="container.image" size="small" class="mono" />
              </div>
              <div class="edit-field">
                <span class="edit-label">{{ t('k8s.editPullPolicy') }}</span>
                <el-select
                  v-model="container.imagePullPolicy"
                  size="small"
                  clearable
                  :placeholder="t('k8s.editPullPolicyDefault')"
                  style="width: 100%"
                >
                  <el-option label="IfNotPresent" value="IfNotPresent" />
                  <el-option label="Always" value="Always" />
                  <el-option label="Never" value="Never" />
                </el-select>
              </div>

              <div class="sub-title">{{ t('k8s.editPorts') }}</div>
              <el-table :data="container.ports" size="small" class="edit-table">
                <el-table-column :label="t('k8s.editPortName')" width="150">
                  <template #default="{ row }"><el-input v-model="row.name" size="small" /></template>
                </el-table-column>
                <el-table-column :label="t('k8s.editPort')" width="170">
                  <template #default="{ row }">
                    <el-input-number v-model="row.containerPort" :min="1" :max="65535" size="small" controls-position="right" style="width: 100%" />
                  </template>
                </el-table-column>
                <el-table-column :label="t('k8s.editProtocol')" width="120">
                  <template #default="{ row }">
                    <el-select v-model="row.protocol" size="small">
                      <el-option label="TCP" value="TCP" />
                      <el-option label="UDP" value="UDP" />
                      <el-option label="SCTP" value="SCTP" />
                    </el-select>
                  </template>
                </el-table-column>
                <el-table-column width="70">
                  <template #default="{ $index }">
                    <el-button text type="danger" size="small" @click="container.ports.splice($index, 1)">{{ t('k8s.editRemove') }}</el-button>
                  </template>
                </el-table-column>
              </el-table>
              <el-button size="small" text type="primary" @click="container.ports.push({ name: '', containerPort: 80, protocol: 'TCP' })">+ {{ t('k8s.editAddPort') }}</el-button>

              <div class="sub-title">{{ t('k8s.editEnv') }}</div>
              <el-table :data="container.env" size="small" class="edit-table">
                <el-table-column :label="t('k8s.editEnvName')" width="200">
                  <template #default="{ row }">
                    <el-input v-model="row.name" size="small" class="mono" :disabled="Boolean(row.valueFrom)" />
                  </template>
                </el-table-column>
                <el-table-column :label="t('k8s.editEnvValue')" min-width="220">
                  <template #default="{ row }">
                    <el-tag v-if="row.valueFrom" size="small" type="info" effect="plain">{{ envRefText(row.valueFrom) }}</el-tag>
                    <el-input v-else v-model="row.value" size="small" class="mono" />
                  </template>
                </el-table-column>
                <el-table-column width="70">
                  <template #default="{ $index, row }">
                    <el-button v-if="!row.valueFrom" text type="danger" size="small" @click="container.env.splice($index, 1)">{{ t('k8s.editRemove') }}</el-button>
                  </template>
                </el-table-column>
              </el-table>
              <el-button size="small" text type="primary" @click="container.env.push({ name: '', value: '' })">+ {{ t('k8s.editAddEnv') }}</el-button>

              <div class="sub-title">{{ t('k8s.editResources') }}</div>
              <div class="res-grid">
                <div class="edit-field">
                  <span class="edit-label">requests.cpu</span>
                  <el-input v-model="container.reqCpu" size="small" class="mono" placeholder="100m" />
                </div>
                <div class="edit-field">
                  <span class="edit-label">requests.memory</span>
                  <el-input v-model="container.reqMem" size="small" class="mono" placeholder="128Mi" />
                </div>
                <div class="edit-field">
                  <span class="edit-label">limits.cpu</span>
                  <el-input v-model="container.limCpu" size="small" class="mono" placeholder="1000m" />
                </div>
                <div class="edit-field">
                  <span class="edit-label">limits.memory</span>
                  <el-input v-model="container.limMem" size="small" class="mono" placeholder="512Mi" />
                </div>
              </div>

              <div class="sub-title">{{ t('k8s.editCommand') }}</div>
              <el-input v-model="container.command" type="textarea" :rows="2" size="small" class="mono" :placeholder="t('k8s.editLinesHint')" />
              <div class="sub-title">{{ t('k8s.editArgs') }}</div>
              <el-input v-model="container.args" type="textarea" :rows="2" size="small" class="mono" :placeholder="t('k8s.editLinesHint')" />
            </div>
          </div>

          <ResourceFormEditor
            v-else-if="formMode === 'generic'"
            :kind="activeKind"
            :object="drawerObject"
            :saving="resourceFormSaving"
            :can-write="auth.canWrite"
            @save="saveResourceForm"
          />

          <div v-else class="tiny muted" style="padding: 16px">
            {{ t('k8s.formReadonlyHint') }}
          </div>
        </el-tab-pane>

        <el-tab-pane :label="t('k8s.yamlTab')" name="yaml">
          <div class="yaml-pane">
            <div class="yaml-toolbar">
              <span class="tiny muted">{{ yamlEditing ? t('k8s.yamlEditHint') : t('k8s.yamlReadonlyHint') }}</span>
              <div class="yaml-actions">
                <el-button size="small" :loading="yamlLoading" @click="loadYaml">{{ t('k8s.refresh') }}</el-button>
                <el-button size="small" :disabled="yamlLoading || yamlEditing" @click="copyText(yamlText, 'k8s.yamlCopied')">{{ t('k8s.copy') }}</el-button>
                <template v-if="auth.canWrite">
                  <el-button v-if="!yamlEditing" size="small" type="primary" :disabled="yamlLoading" @click="startYamlEdit">{{ t('k8s.yamlEdit') }}</el-button>
                  <template v-else>
                    <el-button size="small" @click="cancelYamlEdit">{{ t('k8s.cancel') }}</el-button>
                    <el-button size="small" type="primary" :loading="yamlSaving" @click="saveYaml">{{ t('k8s.yamlSave') }}</el-button>
                  </template>
                </template>
              </div>
            </div>
            <el-input
              v-if="yamlEditing"
              v-model="yamlDraft"
              type="textarea"
              :rows="30"
              class="yaml-editor mono"
              spellcheck="false"
            />
            <pre v-else v-loading="yamlLoading" class="yaml-view mono">{{ yamlText || t('k8s.yamlLoading') }}</pre>
          </div>
        </el-tab-pane>

        <el-tab-pane :label="t('k8s.eventsTab')" name="events">
          <el-table :data="drawerEvents" size="small" v-loading="eventsLoading" height="520">
            <el-table-column :label="t('k8s.colType')" width="96">
              <template #default="{ row }">
                <el-tag size="small" :type="row.type === 'Warning' ? 'warning' : 'info'" effect="plain">{{ row.type || 'Normal' }}</el-tag>
              </template>
            </el-table-column>
            <el-table-column prop="reason" :label="t('k8s.colReason')" width="150" show-overflow-tooltip />
            <el-table-column prop="message" :label="t('k8s.colMessage')" min-width="280" show-overflow-tooltip />
            <el-table-column prop="count" :label="t('k8s.cols.count')" width="80" />
            <el-table-column prop="lastSeen" :label="t('k8s.colTime')" width="180" show-overflow-tooltip />
            <template #empty><div class="empty tiny">{{ t('k8s.emptyEvents') }}</div></template>
          </el-table>
        </el-tab-pane>
      </el-tabs>

      <template #footer>
        <div class="drawer-footer">
          <el-button v-if="canScaleKind" size="small" @click="drawerItem && scaleResource(drawerItem)">
            <el-icon><Operation /></el-icon>{{ t('k8s.scale') }}
          </el-button>
          <el-button v-if="canRestartKind" size="small" @click="drawerItem && restartResource(drawerItem)">
            <el-icon><RefreshRight /></el-icon>{{ t('k8s.restart') }}
          </el-button>
          <el-button v-if="isPodKind" size="small" @click="drawerItem && openLogs(drawerItem)">
            <el-icon><Tickets /></el-icon>{{ t('k8s.logs') }}
          </el-button>
          <el-button v-if="isPodKind && auth.canWrite" size="small" @click="drawerItem && openTerminal(drawerItem)">
            <el-icon><Monitor /></el-icon>{{ t('k8s.exec') }}
          </el-button>
          <span class="spacer"></span>
          <el-button v-if="auth.canWrite && drawerItem" size="small" type="danger" plain @click="deleteResource(drawerItem)">
            <el-icon><Delete /></el-icon>{{ t('k8s.delete') }}
          </el-button>
        </div>
      </template>
    </el-drawer>

    <!-- 新建资源：图形化 / YAML 两种方式 -->
    <el-dialog v-model="createVisible" :title="t('k8s.createResourceTitle')" width="860px" top="5vh" destroy-on-close>
      <div class="create-grid">
        <div class="create-field">
          <span class="field-label">{{ t('k8s.resourceKind') }}</span>
          <el-select v-model="createForm.kindKey" filterable style="width: 100%">
            <el-option-group v-for="group in groupedKinds" :key="group.key" :label="categoryLabel(group.key)">
              <el-option v-for="k in group.kinds" :key="k.key" :label="kindLabel(k)" :value="k.key" />
            </el-option-group>
          </el-select>
        </div>
        <div v-if="createKind?.namespaced" class="create-field">
          <span class="field-label">{{ t('k8s.colNamespace') }}</span>
          <el-select v-model="createForm.namespace" filterable style="width: 100%">
            <el-option v-for="ns in namespaces" :key="ns" :label="ns" :value="ns" />
          </el-select>
        </div>
        <div class="create-field create-mode-field">
          <span class="field-label">{{ t('k8s.createMode') }}</span>
          <el-radio-group v-model="createMode" size="small">
            <el-radio-button value="form" :disabled="!formSupported">{{ t('k8s.createModeForm') }}</el-radio-button>
            <el-radio-button value="yaml">{{ t('k8s.createModeYaml') }}</el-radio-button>
          </el-radio-group>
        </div>
      </div>

      <template v-if="createMode === 'form'">
        <div class="tiny muted create-hint">{{ t('k8s.formHint') }}</div>
        <el-form label-position="top" class="create-form">
          <div class="form-grid">
            <el-form-item :label="t('k8s.colName')">
              <el-input v-model="resourceForm.name" :placeholder="createKind ? createKind.kind.toLowerCase() + '-demo' : 'my-app'" />
            </el-form-item>
            <el-form-item v-if="formGroup === 'workload'" :label="t('k8s.formImage')">
              <el-input v-model="resourceForm.image" placeholder="nginx:1.27" />
            </el-form-item>
          </div>

          <template v-if="formGroup === 'workload'">
            <div class="form-grid">
              <el-form-item :label="t('k8s.formContainerName')">
                <el-input v-model="resourceForm.containerName" placeholder="app" />
              </el-form-item>
              <el-form-item :label="t('k8s.formContainerPort')">
                <el-input-number v-model="resourceForm.containerPort" :min="0" :max="65535" controls-position="right" />
              </el-form-item>
              <el-form-item v-if="supportsReplicas" :label="t('k8s.formReplicas')">
                <el-input-number v-model="resourceForm.replicas" :min="0" :max="200" controls-position="right" />
              </el-form-item>
              <el-form-item v-if="createKind?.key === 'cronjobs'" :label="t('k8s.formSchedule')">
                <el-input v-model="resourceForm.schedule" placeholder="*/5 * * * *" />
              </el-form-item>
            </div>
          </template>

          <template v-if="formGroup === 'services'">
            <div class="form-grid">
              <el-form-item :label="t('k8s.formServiceType')">
                <el-select v-model="resourceForm.serviceType" style="width: 100%">
                  <el-option label="ClusterIP" value="ClusterIP" />
                  <el-option label="NodePort" value="NodePort" />
                  <el-option label="LoadBalancer" value="LoadBalancer" />
                </el-select>
              </el-form-item>
              <el-form-item :label="t('k8s.formSelectorApp')">
                <el-input v-model="resourceForm.selectorApp" :placeholder="resourceForm.name || 'app'" />
              </el-form-item>
              <el-form-item :label="t('k8s.formServicePort')">
                <el-input-number v-model="resourceForm.servicePort" :min="1" :max="65535" controls-position="right" />
              </el-form-item>
              <el-form-item :label="t('k8s.formTargetPort')">
                <el-input-number v-model="resourceForm.targetPort" :min="1" :max="65535" controls-position="right" />
              </el-form-item>
            </div>
          </template>

          <template v-if="formGroup === 'ingresses'">
            <div class="form-grid">
              <el-form-item :label="t('k8s.formHost')">
                <el-input v-model="resourceForm.host" placeholder="app.example.com" />
              </el-form-item>
              <el-form-item :label="t('k8s.formPath')">
                <el-input v-model="resourceForm.path" placeholder="/" />
              </el-form-item>
              <el-form-item :label="t('k8s.formPathType')">
                <el-select v-model="resourceForm.pathType" style="width: 100%">
                  <el-option label="Prefix" value="Prefix" />
                  <el-option label="Exact" value="Exact" />
                  <el-option label="ImplementationSpecific" value="ImplementationSpecific" />
                </el-select>
              </el-form-item>
              <el-form-item :label="t('k8s.formBackendService')">
                <el-input v-model="resourceForm.backendService" :placeholder="resourceForm.name || 'web'" />
              </el-form-item>
              <el-form-item :label="t('k8s.formBackendPort')">
                <el-input-number v-model="resourceForm.backendPort" :min="1" :max="65535" controls-position="right" />
              </el-form-item>
            </div>
          </template>

          <template v-if="formGroup === 'configmaps' || formGroup === 'secrets'">
            <div v-if="formGroup === 'secrets'" class="form-grid">
              <el-form-item :label="t('k8s.formSecretType')">
                <el-select v-model="resourceForm.secretType" style="width: 100%">
                  <el-option label="Opaque" value="Opaque" />
                  <el-option label="kubernetes.io/tls" value="kubernetes.io/tls" />
                  <el-option label="kubernetes.io/dockerconfigjson" value="kubernetes.io/dockerconfigjson" />
                  <el-option label="kubernetes.io/basic-auth" value="kubernetes.io/basic-auth" />
                </el-select>
              </el-form-item>
            </div>
            <el-form-item :label="formGroup === 'secrets' ? t('k8s.formSecretData') : t('k8s.formData')">
              <div class="kv-list">
                <div v-for="(row, idx) in resourceForm.data" :key="idx" class="kv-row">
                  <el-input v-model="row.key" :placeholder="t('k8s.formKey')" />
                  <el-input v-model="row.value" :placeholder="t('k8s.formValue')" />
                  <el-button text type="danger" :title="t('k8s.formRemove')" @click="resourceForm.data.splice(idx, 1)">
                    <el-icon><Delete /></el-icon>
                  </el-button>
                </div>
                <el-button text type="primary" size="small" @click="resourceForm.data.push({ key: '', value: '' })">
                  + {{ t('k8s.formAddData') }}
                </el-button>
              </div>
            </el-form-item>
          </template>

          <template v-if="formGroup === 'persistentvolumeclaims'">
            <div class="form-grid">
              <el-form-item :label="t('k8s.formStorageSize')">
                <el-input v-model="resourceForm.storageSize" placeholder="1Gi" />
              </el-form-item>
              <el-form-item :label="t('k8s.formAccessMode')">
                <el-select v-model="resourceForm.accessMode" style="width: 100%">
                  <el-option label="ReadWriteOnce" value="ReadWriteOnce" />
                  <el-option label="ReadOnlyMany" value="ReadOnlyMany" />
                  <el-option label="ReadWriteMany" value="ReadWriteMany" />
                </el-select>
              </el-form-item>
              <el-form-item :label="t('k8s.formStorageClass')">
                <el-input v-model="resourceForm.storageClass" placeholder="standard" />
              </el-form-item>
            </div>
          </template>

          <template v-if="formGroup === 'horizontalpodautoscalers'">
            <div class="form-grid">
              <el-form-item :label="t('k8s.formHpaTarget')">
                <el-input v-model="resourceForm.hpaTarget" placeholder="my-deployment" />
              </el-form-item>
              <el-form-item :label="t('k8s.formCpuPercent')">
                <el-input-number v-model="resourceForm.cpuPercent" :min="1" :max="100" controls-position="right" />
              </el-form-item>
              <el-form-item :label="t('k8s.formMinReplicas')">
                <el-input-number v-model="resourceForm.hpaMin" :min="1" :max="200" controls-position="right" />
              </el-form-item>
              <el-form-item :label="t('k8s.formMaxReplicas')">
                <el-input-number v-model="resourceForm.hpaMax" :min="1" :max="200" controls-position="right" />
              </el-form-item>
            </div>
          </template>

          <template v-if="formGroup === 'poddisruptionbudgets'">
            <div class="form-grid">
              <el-form-item :label="t('k8s.formPdbMin')">
                <el-input-number v-model="resourceForm.pdbMin" :min="0" :max="200" controls-position="right" />
              </el-form-item>
              <el-form-item :label="t('k8s.formPdbSelector')">
                <el-input v-model="resourceForm.pdbSelector" :placeholder="resourceForm.name || 'app'" />
              </el-form-item>
            </div>
          </template>

          <template v-if="formGroup === 'priorityclasses'">
            <div class="form-grid">
              <el-form-item :label="t('k8s.formPriorityValue')">
                <el-input-number v-model="resourceForm.priorityValue" :min="0" :max="1000000000" controls-position="right" />
              </el-form-item>
              <el-form-item :label="t('k8s.formGlobalDefault')">
                <el-switch v-model="resourceForm.priorityDefault" />
              </el-form-item>
            </div>
          </template>
        </el-form>
      </template>

      <template v-else>
        <el-alert
          v-if="createKind && !formSupported"
          type="info"
          :closable="false"
          show-icon
          :title="t('k8s.formUnsupported')"
          class="resource-alert"
        />
        <div class="tiny muted create-hint">{{ t('k8s.createHint') }}</div>
        <el-input v-model="createForm.yaml" type="textarea" :rows="22" class="mono yaml-editor" spellcheck="false" />
      </template>

      <template #footer>
        <el-button @click="createVisible = false">{{ t('k8s.cancel') }}</el-button>
        <el-button type="primary" :loading="creating" @click="submitCreate">{{ t('k8s.save') }}</el-button>
      </template>
    </el-dialog>

    <!-- 集群录入 / 编辑 -->
    <el-dialog v-model="dialogVisible" :title="editingId ? t('k8s.editCluster') : t('k8s.addClusterTitle')" width="600px" destroy-on-close>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item :label="t('k8s.clusterName')"><el-input v-model="form.name" placeholder="prod-shanghai" /></el-form-item>
          <el-form-item :label="t('k8s.authType')">
            <el-select v-model="form.authType" style="width: 100%">
              <el-option :label="t('k8s.tokenAuth')" value="token" />
              <el-option :label="t('k8s.kubeconfigAuth')" value="kubeconfig" />
            </el-select>
          </el-form-item>
        </div>
        <el-form-item :label="t('k8s.clusterDescription')">
          <el-input v-model="form.description" :placeholder="t('k8s.clusterDescriptionPlaceholder')" maxlength="200" />
        </el-form-item>
        <el-form-item v-if="form.authType === 'token'" :label="t('k8s.apiServer')">
          <el-input v-model="form.apiServer" placeholder="https://10.0.0.1:6443" />
        </el-form-item>
        <el-form-item v-if="form.authType === 'token'" :label="t('k8s.serviceAccountToken')">
          <el-input v-model="form.token" type="textarea" :rows="3" :placeholder="editingId ? t('k8s.leaveEmpty') : t('k8s.tokenRbacHint')" />
        </el-form-item>
        <el-form-item v-else :label="t('k8s.kubeconfigContent')">
          <el-input v-model="form.kubeconfig" type="textarea" :rows="7" class="mono" :placeholder="editingId ? t('k8s.leaveEmpty') : 'apiVersion: v1\nclusters: ...\nusers: ...'" />
          <div class="tiny muted">{{ t('k8s.kubeconfigOnlyToken') }}</div>
        </el-form-item>
        <div class="form-grid">
          <el-form-item :label="t('k8s.defaultNamespace')"><el-input v-model="form.defaultNamespace" placeholder="default" /></el-form-item>
          <el-form-item :label="t('k8s.skipTls')"><el-switch v-model="form.skipTlsVerify" /></el-form-item>
        </div>
        <el-form-item :label="t('k8s.enable')"><el-switch v-model="form.enabled" /></el-form-item>
        <el-alert
          v-if="draftResult"
          :type="draftResult.ok ? 'success' : 'error'"
          :title="draftResult.message"
          :closable="false"
          show-icon
          class="draft-result"
        />
      </el-form>
      <template #footer>
        <div class="dialog-foot">
          <el-button :loading="draftTesting" @click="testDraftConnection">{{ t('k8s.testConnection') }}</el-button>
          <div class="dialog-actions">
            <el-button @click="dialogVisible = false">{{ t('k8s.cancel') }}</el-button>
            <el-button type="primary" :loading="saving" @click="saveCluster">{{ t('k8s.save') }}</el-button>
          </div>
        </div>
      </template>
    </el-dialog>

    <!-- Pod 日志 -->
    <el-dialog v-model="logsVisible" :title="t('k8s.logTitle', { name: logsTarget?.name })" width="980px" top="4vh" destroy-on-close>
      <div class="log-toolbar">
        <el-select v-if="logsContainers.length > 1" v-model="logContainer" size="small" class="log-select" @change="loadLogs">
          <el-option v-for="c in logsContainers" :key="c" :label="c" :value="c" />
        </el-select>
        <el-select v-model="logTail" size="small" class="tail-select" @change="loadLogs">
          <el-option :label="t('k8s.tailLines', { n: 100 })" :value="100" />
          <el-option :label="t('k8s.tailLines', { n: 300 })" :value="300" />
          <el-option :label="t('k8s.tailLines', { n: 500 })" :value="500" />
          <el-option :label="t('k8s.tailLines', { n: 1000 })" :value="1000" />
          <el-option :label="t('k8s.tailLines', { n: 2000 })" :value="2000" />
        </el-select>
        <span class="tiny muted log-meta mono">{{ logsTarget?.namespace }} / {{ logsTarget?.name }}</span>
        <div class="log-toolbar-right">
          <el-button size="small" :loading="logsLoading" @click="loadLogs"><el-icon><Refresh /></el-icon>{{ t('k8s.refresh') }}</el-button>
        </div>
      </div>
      <pre v-loading="logsLoading" class="log-view pod-log-view">{{ logText || t('k8s.logEmpty') }}</pre>
      <template #footer>
        <div class="dialog-foot">
          <span class="tiny muted">{{ t('k8s.logHint') }}</span>
          <div class="dialog-actions">
            <el-button size="small" type="primary" :disabled="!logText" @click="copyText(logText, 'k8s.logCopied')">{{ t('k8s.copy') }}</el-button>
            <el-button size="small" @click="logsVisible = false">{{ t('k8s.close') }}</el-button>
          </div>
        </div>
      </template>
    </el-dialog>

    <!-- Pod 终端 -->
    <PodTerminal
      v-model="terminalVisible"
      :cluster-id="activeId"
      :pod="terminalPod"
      :container="terminalContainer"
    />
  </div>
</template>

<style scoped>
.browser-shell {
  display: flex;
  flex-direction: column;
  height: calc(100vh - 170px);
  min-height: 620px;
  overflow: hidden;
}

@media (max-width: 1180px) {
  .browser-shell { height: auto; min-height: 0; }
}

/* ── 顶部工具条 ───────────────────────────────────────────── */
.browser-toolbar {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 12px 16px;
  border-bottom: 1px solid var(--line);
}

.cluster-select { width: 210px; }
.ns-select { width: 170px; }
.resource-search { width: 260px; }
.toolbar-right { margin-left: auto; display: flex; align-items: center; gap: 8px; }

.cluster-option { display: inline-flex; align-items: center; gap: 2px; }

/* ── 主体：资源类型 + 列表 ────────────────────────────────── */
.browser-body {
  flex: 1;
  min-height: 0;
  display: grid;
  grid-template-columns: 232px minmax(0, 1fr);
  transition: grid-template-columns 0.18s ease;
}

.browser-body.rail-collapsed { grid-template-columns: minmax(0, 1fr); }

@media (max-width: 1180px) {
  .browser-body,
  .browser-body.rail-collapsed { grid-template-columns: 1fr; }
  .kind-rail { max-height: 260px; border-right: none; border-bottom: 1px solid var(--line); }
}

.kind-rail {
  /* 资源条目统一黄色主题（用加深的金黄做文字，保证可读性）。 */
  --cat: #f59e0b;
  --cat-ink: #a16207;
  border-right: 1px solid var(--line);
  overflow-y: auto;
  padding: 10px 8px 16px;
  background: linear-gradient(180deg, rgba(245, 158, 11, 0.07) 0, var(--surface) 140px, var(--surface) 100%);
}

.rail-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 2px 4px 8px 9px;
  margin-bottom: 8px;
  border-bottom: 1px solid var(--line);
}

.rail-title {
  font-size: 11px;
  font-weight: 700;
  color: var(--ink-3);
  letter-spacing: 0.06em;
  text-transform: uppercase;
}

.rail-toggle { color: #a16207; }
.rail-open { margin-right: 2px; color: #a16207; }

.kind-group { margin-bottom: 8px; }

.kind-group-title {
  display: flex;
  align-items: center;
  gap: 7px;
  width: 100%;
  padding: 6px 8px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  /* 分组标题每个模块一套颜色，资源条目统一黄色，层级更清楚。 */
  color: var(--group, #1d4ed8);
  cursor: pointer;
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.03em;
  text-transform: uppercase;
  text-align: left;
  transition: background 0.12s;
}

.kind-group-title:hover { background: var(--group-bg, var(--brand-soft)); }

.group-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--group, #3b82f6);
  flex: none;
}

.group-label { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

.group-count {
  padding: 0 6px;
  border-radius: 9px;
  background: var(--group-bg, #e8efff);
  color: var(--group, #1d4ed8);
  font-size: 10px;
  font-weight: 600;
  line-height: 16px;
}

.group-caret {
  font-size: 11px;
  color: var(--group, #3b82f6);
  opacity: 0.8;
  transition: transform 0.15s ease;
}

.group-caret.folded { transform: rotate(-90deg); }

.kind-list { display: flex; flex-direction: column; gap: 1px; }

.kind-item {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 1px;
  width: 100%;
  padding: 6px 9px 6px 12px;
  border: 0;
  border-left: 2px solid transparent;
  border-radius: 7px;
  background: transparent;
  color: var(--cat-ink, var(--ink-2));
  cursor: pointer;
  text-align: left;
  transition: background 0.12s, color 0.12s, border-color 0.12s;
}

.kind-item:hover { background: rgba(245, 158, 11, 0.12); }

.kind-item.active {
  background: #fdf3d6;
  border-left-color: var(--cat, var(--brand));
  color: var(--cat-ink, var(--brand));
}

.kind-item.active .kind-name { font-weight: 650; }

.kind-name {
  max-width: 100%;
  font-size: 12.5px;
  line-height: 1.35;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.kind-api {
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 10px;
  color: var(--cat-ink, var(--ink-3));
  opacity: 0.65;
}
.kind-empty { padding: 12px; }

.resource-main {
  display: flex;
  flex-direction: column;
  min-width: 0;
  min-height: 0;
  padding: 12px 14px 10px;
}

.resource-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 0 2px 10px;
}

.resource-title { display: flex; align-items: center; gap: 9px; font-size: 14px; }

.resource-alert { margin-bottom: 10px; }

.resource-table {
  flex: 1;
  min-height: 0;
}

.resource-table :deep(.el-table__inner-wrapper) { height: 100%; }
.resource-table :deep(.el-table__body-wrapper) { flex: 1; min-height: 0; }

/* 就绪列着色：全部就绪为绿色，部分就绪橙色，0 就绪红色。 */
.ready-ok { color: #18a058; font-weight: 600; }
.ready-warn { color: #d98b0b; font-weight: 600; }
.ready-bad { color: #d03050; font-weight: 600; }

.name-link {
  border: 0;
  background: none;
  padding: 0;
  color: var(--brand);
  font-weight: 550;
  font-family: inherit;
  cursor: pointer;
  text-align: left;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  max-width: 100%;
}
.name-link:hover { text-decoration: underline; }

.row-actions { display: flex; align-items: center; flex-wrap: nowrap; gap: 5px; }
.row-actions :deep(.op-btn) {
  margin-left: 0;
  height: 26px;
  padding: 0 9px;
  border-radius: 6px;
  font-size: 12px;
  font-weight: 500;
  box-shadow: none;
}
.row-actions :deep(.op-btn + .op-btn) { margin-left: 0; }
.action-cell :deep(.cell) { padding-left: 6px; padding-right: 6px; overflow: visible; }

.row-actions :deep(.btn-detail) { color: var(--brand); border-color: rgba(75, 139, 255, 0.35); background: var(--brand-soft); }
.row-actions :deep(.btn-detail:hover) { color: var(--brand); border-color: rgba(75, 139, 255, 0.6); background: rgba(47, 111, 237, 0.2); }
.row-actions :deep(.btn-more) { color: var(--ink-2); border-color: var(--line); background: var(--surface); padding: 0 7px; }
.row-actions :deep(.btn-more:hover) { border-color: #a9c4f5; color: var(--brand); }

.danger-text { color: #d03050; display: inline-flex; align-items: center; gap: 5px; }

.browser-empty {
  flex: 1;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  color: var(--ink-3);
}

.empty-title { font-weight: 600; color: var(--ink-2); }

/* ── 详情抽屉 ─────────────────────────────────────────────── */
.drawer-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  width: 100%;
}

.drawer-id { min-width: 0; flex: 1; }
.drawer-title { font-size: 15px; font-weight: 650; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

.drawer-head-actions { margin-left: auto; display: flex; align-items: center; gap: 8px; flex-shrink: 0; }

.detail-tabs { margin-top: -8px; }
.detail-tabs :deep(.el-tabs__item) { font-size: 13px; }

.overview { display: flex; flex-direction: column; gap: 16px; }
.meta-block { display: flex; flex-direction: column; gap: 7px; }
.meta-title { font-size: 12.5px; font-weight: 600; color: var(--ink-2); }
.chip-row { display: flex; flex-wrap: wrap; gap: 6px; }
.chip { font-family: ui-monospace, 'SFMono-Regular', Menlo, Consolas, monospace; }
.spacer { flex: 1; }

.yaml-pane { display: flex; flex-direction: column; gap: 10px; }
.yaml-toolbar { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.yaml-actions { display: flex; gap: 8px; flex-shrink: 0; }

.yaml-view {
  margin: 0;
  height: 62vh;
  overflow: auto;
  background: #0b1220;
  color: #cbd5e1;
  border-radius: 8px;
  padding: 14px 16px;
  font-size: 12.5px;
  line-height: 1.65;
  white-space: pre;
}

.yaml-editor { font-size: 12.5px; }
.yaml-editor :deep(textarea) {
  font-family: ui-monospace, 'SFMono-Regular', Menlo, Consolas, monospace;
  line-height: 1.65;
  background: #0b1220;
  color: #cbd5e1;
}

.drawer-footer { display: flex; align-items: center; gap: 8px; }

/* ── 新建资源 ─────────────────────────────────────────────── */
.create-grid { display: flex; gap: 14px; margin-bottom: 8px; }
.create-field { flex: 1; display: flex; flex-direction: column; gap: 6px; min-width: 0; }
.create-mode-field { flex: 0 0 auto; }
.field-label { font-size: 12px; color: var(--ink-2); font-weight: 550; }
.create-hint { margin-bottom: 8px; }

.create-form {
  max-height: 56vh;
  overflow-y: auto;
  padding-right: 4px;
}

.create-form :deep(.el-form-item) { margin-bottom: 12px; }
.create-form :deep(.el-input-number) { width: 100%; }

.kv-list { display: flex; flex-direction: column; gap: 8px; width: 100%; }
.kv-row { display: grid; grid-template-columns: minmax(0, 1fr) minmax(0, 1.4fr) auto; gap: 8px; align-items: center; }

/* ── 集群管理 ─────────────────────────────────────────────── */
.manage-toolbar { display: flex; align-items: center; justify-content: space-between; margin-bottom: 10px; }
.manage-list { display: flex; flex-direction: column; gap: 9px; max-height: 62vh; overflow-y: auto; }

.manage-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
  border: 1px solid var(--line);
  border-radius: 10px;
  padding: 11px 13px;
}

.manage-main { min-width: 0; display: flex; flex-direction: column; gap: 4px; }
.manage-name { display: flex; align-items: center; gap: 6px; font-weight: 600; font-size: 13px; }
.manage-ops { display: flex; gap: 2px; flex-shrink: 0; }
.err-text { color: #d03050; }

/* ── 弹窗 / 日志 ──────────────────────────────────────────── */
.form-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 14px; }
.dialog-foot { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.dialog-actions { display: flex; gap: 8px; flex-shrink: 0; }
.draft-result { margin-top: 2px; }
.draft-result :deep(.el-alert__title) { white-space: pre-wrap; line-height: 1.5; }

.log-toolbar { display: flex; align-items: center; gap: 8px; margin-bottom: 10px; }
.log-select { width: 190px; }
.tail-select { width: 130px; }
.log-meta { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.log-toolbar-right { margin-left: auto; }
.pod-log-view { max-height: none; height: 58vh; margin: 0; }

/* ── 图形化编辑工作负载 ──────────────────────────────────── */
.workload-editor { display: flex; flex-direction: column; gap: 12px; }
.workload-toolbar { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
.edit-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px 14px; }
.edit-field { display: flex; flex-direction: column; gap: 4px; }
.edit-label { font-size: 12px; color: var(--muted, #6b7280); }
.container-card {
  border: 1px solid var(--line);
  border-radius: 10px;
  padding: 12px 14px 14px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.container-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-weight: 600;
  font-size: 13px;
  padding-bottom: 4px;
  border-bottom: 1px dashed var(--line);
}
.sub-title { font-size: 12px; font-weight: 600; color: var(--muted, #6b7280); margin-top: 4px; }
.edit-table { margin-bottom: 2px; }
.res-grid { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 8px 12px; }
</style>

<script setup lang="ts">
/**
 * 通用资源图形化编辑器。
 *
 * 设计原则（和 workload 表单一致）：
 *   1. 这里只渲染「最常用字段」，没出现的字段（探针、亲和性、卷挂载……）不改；
 *   2. 提交的是「改动字段的局部对象」，服务端 merge 到实时对象后再 PUT，
 *      所以不会把 resourceVersion 或未展示的字段改坏；
 *   3. 删除一个键要显式提交 null（JSON Merge Patch 语义），这里帮用户算好；
 *   4. 空字符串一律不提交 —— 避免"界面留空就把线上字段清掉"的意外。
 *
 * 只读字段（clusterIP、node 的 status、StorageClass 的 provisioner……）直接展示
 * 不可编辑，要改用 YAML 标签页。
 */
import { computed, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { useI18n } from 'vue-i18n'
import KvRowsEditor, { type KvRow } from './KvRowsEditor.vue'
import type { K8sResourceKind } from '../../lib/types'

const props = defineProps<{
  kind: K8sResourceKind | null
  object: Record<string, any> | null
  saving?: boolean
  canWrite?: boolean
}>()

const emit = defineEmits<{ save: [patch: Record<string, any>] }>()

const { t } = useI18n()
const kindKey = computed(() => props.kind?.key ?? '')

interface PortRow { name: string; port: number | null; targetPort: string; protocol: string; nodePort: number | null }
interface IngressPathRow { path: string; pathType: string; serviceName: string; servicePort: number | null }
interface IngressRuleRow { host: string; paths: IngressPathRow[] }
interface TlsRow { hosts: string; secretName: string }
interface NpRuleRow { nsLabels: KvRow[]; podLabels: KvRow[]; ports: string }
interface TaintRow { key: string; value: string; effect: string }
interface LimitRow {
  type: string
  maxCpu: string; maxMem: string
  minCpu: string; minMem: string
  defCpu: string; defMem: string
  defReqCpu: string; defReqMem: string
}

const form = reactive({
  labels: [] as KvRow[],
  annotations: [] as KvRow[],

  // Service
  svcType: 'ClusterIP',
  svcClusterIP: '',
  svcExternalName: '',
  svcSessionAffinity: 'None',
  svcTrafficPolicy: 'Cluster',
  svcSelector: [] as KvRow[],
  svcPorts: [] as PortRow[],

  // Ingress
  ingressClass: '',
  ingressTls: [] as TlsRow[],
  ingressRules: [] as IngressRuleRow[],

  // NetworkPolicy
  npSelector: [] as KvRow[],
  npTypes: [] as string[],
  npIngress: [] as NpRuleRow[],
  npEgress: [] as NpRuleRow[],

  // ConfigMap
  cmImmutable: false,
  cmData: [] as KvRow[],

  // Secret
  secretType: 'Opaque',
  secretData: [] as KvRow[],

  // PVC / PV
  pvcAccessModes: [] as string[],
  pvcStorage: '',
  pvcStorageClass: '',
  pvcVolumeMode: 'Filesystem',
  pvCapacity: '',
  pvAccessModes: [] as string[],
  pvReclaimPolicy: 'Retain',
  pvStorageClass: '',
  pvVolumeMode: 'Filesystem',
  pvSource: '',

  // StorageClass
  scProvisioner: '',
  scReclaimPolicy: 'Delete',
  scBindingMode: 'Immediate',
  scExpansion: false,
  scParameters: [] as KvRow[],

  // ServiceAccount
  saAutomount: true,
  saPullSecrets: [] as KvRow[],

  // HPA
  hpaTarget: '',
  hpaMin: 1,
  hpaMax: 5,
  hpaCpu: null as number | null,
  hpaMetricsNote: '',

  // PDB
  pdbMode: 'minAvailable' as 'minAvailable' | 'maxUnavailable',
  pdbValue: '1',
  pdbSelector: [] as KvRow[],

  // PriorityClass
  pcValue: 0,
  pcGlobalDefault: false,
  pcDescription: '',
  pcPreemption: 'PreemptLowerPriority',

  // LimitRange
  lrItems: [] as LimitRow[],

  // ResourceQuota
  rqHard: [] as KvRow[],

  // Node
  nodeUnschedulable: false,
  nodeTaints: [] as TaintRow[],
})

// 用于判断"哪些键被删掉了"与"元数据有没有变"的原始快照
const original = ref({
  labels: {} as Record<string, string>,
  annotations: {} as Record<string, string>,
  data: {} as Record<string, string>,
  parameters: {} as Record<string, string>,
  secretKeys: [] as string[],
  hard: {} as Record<string, string>,
})

function rowsToMap(rows: KvRow[]): Record<string, string> {
  const out: Record<string, string> = {}
  for (const row of rows) {
    const key = (row.key ?? '').trim()
    if (key) out[key] = row.value ?? ''
  }
  return out
}

function mapToRows(map: Record<string, any> | undefined | null): KvRow[] {
  return Object.entries(map ?? {}).map(([key, value]) => ({ key, value: String(value ?? '') }))
}

function sortedJson(map: Record<string, string>): string {
  return JSON.stringify(Object.keys(map).sort().map((k) => [k, map[k]]))
}

function sameMap(a: Record<string, string>, b: Record<string, string>): boolean {
  return sortedJson(a) === sortedJson(b)
}

/** 删除键要显式传 null，否则 merge 之后旧键会留着。 */
function mapPatchWithDeletes(next: Record<string, string>, prev: Record<string, string>): Record<string, any> {
  const out: Record<string, any> = { ...next }
  for (const key of Object.keys(prev)) {
    if (!(key in next)) out[key] = null
  }
  return out
}

function str(value: any): string {
  return value === undefined || value === null ? '' : String(value)
}

function numOrNull(value: any): number | null {
  const n = Number(value)
  return Number.isFinite(n) && n > 0 ? n : null
}

function reset() {
  const obj = props.object ?? {}
  const meta = (obj.metadata ?? {}) as Record<string, any>
  const spec = (obj.spec ?? {}) as Record<string, any>

  original.value = {
    labels: { ...(meta.labels ?? {}) },
    annotations: { ...(meta.annotations ?? {}) },
    data: { ...(obj.data ?? {}) },
    parameters: { ...(obj.parameters ?? {}) },
    secretKeys: Object.keys(obj.data ?? {}),
    hard: { ...(spec.hard ?? {}) },
  }

  form.labels = mapToRows(meta.labels)
  form.annotations = mapToRows(meta.annotations)

  // Service
  form.svcType = str(spec.type) || 'ClusterIP'
  form.svcClusterIP = str(spec.clusterIP)
  form.svcExternalName = str(spec.externalName)
  form.svcSessionAffinity = str(spec.sessionAffinity) || 'None'
  form.svcTrafficPolicy = str(spec.externalTrafficPolicy) || 'Cluster'
  form.svcSelector = mapToRows(spec.selector)
  form.svcPorts = ((spec.ports ?? []) as any[]).map((p) => ({
    name: str(p.name),
    port: numOrNull(p.port),
    targetPort: str(p.targetPort),
    protocol: str(p.protocol) || 'TCP',
    nodePort: numOrNull(p.nodePort),
  }))
  if (!form.svcPorts.length) form.svcPorts = [{ name: 'http', port: 80, targetPort: '', protocol: 'TCP', nodePort: null }]

  // Ingress
  form.ingressClass = str(spec.ingressClassName)
  form.ingressTls = ((spec.tls ?? []) as any[]).map((t) => ({
    hosts: ((t.hosts ?? []) as string[]).join(', '),
    secretName: str(t.secretName),
  }))
  form.ingressRules = ((spec.rules ?? []) as any[]).map((r) => ({
    host: str(r.host),
    paths: (((r.http?.paths ?? []) as any[]).map((p) => ({
      path: str(p.path),
      pathType: str(p.pathType) || 'Prefix',
      serviceName: str(p.backend?.service?.name),
      servicePort: numOrNull(p.backend?.service?.port?.number ?? p.backend?.service?.port),
    }))),
  }))
  if (!form.ingressRules.length) form.ingressRules = [{ host: '', paths: [{ path: '/', pathType: 'Prefix', serviceName: '', servicePort: 80 }] }]

  // NetworkPolicy
  form.npSelector = mapToRows(spec.podSelector?.matchLabels)
  form.npTypes = ((spec.policyTypes ?? []) as string[]).slice()
  form.npIngress = toNpRows(spec.ingress, 'from')
  form.npEgress = toNpRows(spec.egress, 'to')

  // ConfigMap
  form.cmImmutable = Boolean(obj.immutable)
  form.cmData = mapToRows(obj.data)

  // Secret：data 的值是 base64，界面上不回显，只列出键
  form.secretType = str(obj.type) || 'Opaque'
  form.secretData = Object.keys(obj.data ?? {}).map((key) => ({ key, value: '' }))

  // PVC / PV
  form.pvcAccessModes = ((spec.accessModes ?? []) as string[]).slice()
  form.pvcStorage = str(spec.resources?.requests?.storage)
  form.pvcStorageClass = str(spec.storageClassName)
  form.pvcVolumeMode = str(spec.volumeMode) || 'Filesystem'
  form.pvCapacity = str(spec.capacity?.storage)
  form.pvAccessModes = ((spec.accessModes ?? []) as string[]).slice()
  form.pvReclaimPolicy = str(spec.persistentVolumeReclaimPolicy) || 'Retain'
  form.pvStorageClass = str(spec.storageClassName)
  form.pvVolumeMode = str(spec.volumeMode) || 'Filesystem'
  form.pvSource = pvSourceText(spec)

  // StorageClass（这些字段在顶层，不在 spec 里）
  form.scProvisioner = str(obj.provisioner)
  form.scReclaimPolicy = str(obj.reclaimPolicy) || 'Delete'
  form.scBindingMode = str(obj.volumeBindingMode) || 'Immediate'
  form.scExpansion = Boolean(obj.allowVolumeExpansion)
  form.scParameters = mapToRows(obj.parameters)

  // ServiceAccount
  form.saAutomount = obj.automountServiceAccountToken !== false
  form.saPullSecrets = ((obj.imagePullSecrets ?? []) as any[]).map((s) => ({ key: str(s.name), value: '' }))

  // HPA
  form.hpaTarget = str(spec.scaleTargetRef?.name)
  form.hpaMin = Number(spec.minReplicas ?? 1)
  form.hpaMax = Number(spec.maxReplicas ?? 1)
  form.hpaCpu = null
  form.hpaMetricsNote = ''
  const metrics = (spec.metrics ?? []) as any[]
  if (metrics.length === 1 && metrics[0]?.type === 'Resource' && metrics[0]?.resource?.name === 'cpu') {
    form.hpaCpu = numOrNull(metrics[0]?.resource?.target?.averageUtilization)
  } else if (metrics.length) {
    form.hpaMetricsNote = metrics.map((m) => m?.type ?? '?').join(' / ')
  }

  // PDB
  form.pdbMode = spec.minAvailable !== undefined ? 'minAvailable' : 'maxUnavailable'
  form.pdbValue = str(spec.minAvailable ?? spec.maxUnavailable ?? '1')
  form.pdbSelector = mapToRows(spec.selector?.matchLabels)

  // PriorityClass
  form.pcValue = Number(obj.value ?? 0)
  form.pcGlobalDefault = Boolean(obj.globalDefault)
  form.pcDescription = str(obj.description)
  form.pcPreemption = str(obj.preemptionPolicy) || 'PreemptLowerPriority'

  // LimitRange
  form.lrItems = ((spec.limits ?? []) as any[]).map((l) => ({
    type: str(l.type) || 'Container',
    maxCpu: str(l.max?.cpu), maxMem: str(l.max?.memory),
    minCpu: str(l.min?.cpu), minMem: str(l.min?.memory),
    defCpu: str(l.default?.cpu), defMem: str(l.default?.memory),
    defReqCpu: str(l.defaultRequest?.cpu), defReqMem: str(l.defaultRequest?.memory),
  }))
  if (!form.lrItems.length) form.lrItems = [emptyLimitRow()]

  // ResourceQuota
  form.rqHard = mapToRows(spec.hard)

  // Node
  form.nodeUnschedulable = Boolean(spec.unschedulable)
  form.nodeTaints = ((spec.taints ?? []) as any[]).map((x) => ({
    key: str(x.key), value: str(x.value), effect: str(x.effect) || 'NoSchedule',
  }))
}

function emptyLimitRow(): LimitRow {
  return { type: 'Container', maxCpu: '', maxMem: '', minCpu: '', minMem: '', defCpu: '', defMem: '', defReqCpu: '', defReqMem: '' }
}

function toNpRows(rules: any[] | undefined, field: 'from' | 'to'): NpRuleRow[] {
  return ((rules ?? []) as any[]).map((rule) => {
    const peer = (rule?.[field] ?? [])[0] ?? {}
    return {
      nsLabels: mapToRows(peer.namespaceSelector?.matchLabels),
      podLabels: mapToRows(peer.podSelector?.matchLabels),
      ports: ((rule.ports ?? []) as any[])
        .map((p) => (p.port ? `${p.protocol ?? 'TCP'}/${p.port}` : (p.protocol ?? 'TCP')))
        .join(', '),
    }
  })
}

function pvSourceText(spec: Record<string, any>): string {
  const keys = ['hostPath', 'nfs', 'csi', 'local', 'iscsi', 'rbd', 'cephfs', 'glusterfs', 'awsElasticBlockStore', 'gcePersistentDisk']
  const hit = keys.find((k) => spec[k])
  if (!hit) return ''
  const detail = spec[hit]
  if (hit === 'hostPath') return `hostPath: ${detail.path ?? ''}`
  if (hit === 'csi') return `csi: ${detail.driver ?? ''}`
  if (detail?.server) return `${hit}: ${detail.server}:${detail.path ?? ''}`
  return hit
}

watch(() => [props.kind?.key, props.object], () => reset(), { immediate: true })

// ── 提交 ────────────────────────────────────────────────────

function buildMetaPatch(): Record<string, any> | null {
  const labels = rowsToMap(form.labels)
  const annotations = rowsToMap(form.annotations)
  const out: Record<string, any> = {}
  if (!sameMap(labels, original.value.labels)) out.labels = Object.keys(labels).length ? labels : null
  if (!sameMap(annotations, original.value.annotations)) {
    out.annotations = Object.keys(annotations).length ? annotations : null
  }
  return Object.keys(out).length ? out : null
}

function specPatch(): Record<string, any> {
  const key = kindKey.value
  const spec: Record<string, any> = {}

  if (key === 'services') {
    spec.type = form.svcType
    spec.selector = rowsToMap(form.svcSelector)
    spec.ports = form.svcPorts
      .filter((p) => p.port)
      .map((p) => {
        const row: Record<string, any> = {
          port: p.port,
          targetPort: p.targetPort ? (Number(p.targetPort) || p.targetPort) : p.port,
          protocol: p.protocol || 'TCP',
        }
        if (p.name) row.name = p.name
        if (p.nodePort) row.nodePort = p.nodePort
        return row
      })
    if (form.svcSessionAffinity) spec.sessionAffinity = form.svcSessionAffinity
    if (form.svcType === 'NodePort' || form.svcType === 'LoadBalancer') {
      spec.externalTrafficPolicy = form.svcTrafficPolicy || 'Cluster'
    }
    if (form.svcType === 'ExternalName' && form.svcExternalName) spec.externalName = form.svcExternalName
    return { spec }
  }

  if (key === 'ingresses') {
    if (form.ingressClass) spec.ingressClassName = form.ingressClass
    spec.tls = form.ingressTls
      .filter((t) => t.hosts || t.secretName)
      .map((t) => ({
        ...(t.hosts ? { hosts: t.hosts.split(',').map((s) => s.trim()).filter(Boolean) } : {}),
        ...(t.secretName ? { secretName: t.secretName } : {}),
      }))
    spec.rules = form.ingressRules.map((rule) => ({
      ...(rule.host ? { host: rule.host } : {}),
      http: {
        paths: rule.paths
          .filter((p) => p.path && p.serviceName)
          .map((p) => ({
            path: p.path,
            pathType: p.pathType || 'Prefix',
            backend: { service: { name: p.serviceName, port: { number: p.servicePort || 80 } } },
          })),
      },
    }))
    return { spec }
  }

  if (key === 'networkpolicies') {
    spec.podSelector = { matchLabels: rowsToMap(form.npSelector) }
    spec.policyTypes = form.npTypes
    if (form.npIngress.length) {
      spec.ingress = form.npIngress.map((r) => npRule(r, 'from'))
    }
    if (form.npEgress.length) {
      spec.egress = form.npEgress.map((r) => npRule(r, 'to'))
    }
    return { spec }
  }

  if (key === 'configmaps') {
    return {
      immutable: form.cmImmutable,
      data: mapPatchWithDeletes(rowsToMap(form.cmData), original.value.data),
    }
  }

  if (key === 'secrets') {
    const next: Record<string, string> = {}
    for (const row of form.secretData) {
      const k = row.key.trim()
      // 已有键留空 = 保持原值（base64 不回显），只有填了值才写 stringData
      if (k && row.value !== '') next[k] = row.value
    }
    const kept = new Set(form.secretData.map((r) => r.key.trim()).filter(Boolean))
    const removed = original.value.secretKeys.filter((k) => !kept.has(k))
    const patch: Record<string, any> = { type: form.secretType, stringData: next }
    if (removed.length) patch.data = Object.fromEntries(removed.map((k) => [k, null]))
    return patch
  }

  if (key === 'persistentvolumeclaims') {
    spec.accessModes = form.pvcAccessModes
    if (form.pvcStorage) spec.resources = { requests: { storage: form.pvcStorage } }
    if (form.pvcStorageClass) spec.storageClassName = form.pvcStorageClass
    spec.volumeMode = form.pvcVolumeMode
    return { spec }
  }

  if (key === 'persistentvolumes') {
    if (form.pvCapacity) spec.capacity = { storage: form.pvCapacity }
    spec.accessModes = form.pvAccessModes
    spec.persistentVolumeReclaimPolicy = form.pvReclaimPolicy
    if (form.pvStorageClass) spec.storageClassName = form.pvStorageClass
    spec.volumeMode = form.pvVolumeMode
    return { spec }
  }

  if (key === 'storageclasses') {
    const patch: Record<string, any> = {
      reclaimPolicy: form.scReclaimPolicy,
      volumeBindingMode: form.scBindingMode,
      allowVolumeExpansion: form.scExpansion,
      parameters: mapPatchWithDeletes(rowsToMap(form.scParameters), original.value.parameters),
    }
    return patch
  }

  if (key === 'serviceaccounts') {
    return {
      automountServiceAccountToken: form.saAutomount,
      imagePullSecrets: form.saPullSecrets
        .map((r) => r.key.trim())
        .filter(Boolean)
        .map((name) => ({ name })),
    }
  }

  if (key === 'horizontalpodautoscalers') {
    spec.minReplicas = form.hpaMin
    spec.maxReplicas = form.hpaMax
    if (form.hpaCpu) {
      // 只支持单 CPU 指标；多指标配置会提示改用 YAML
      spec.metrics = [{
        type: 'Resource',
        resource: { name: 'cpu', target: { type: 'Utilization', averageUtilization: form.hpaCpu } },
      }]
    }
    return { spec }
  }

  if (key === 'poddisruptionbudgets') {
    const raw = String(form.pdbValue ?? '').trim()
    const value: any = raw.endsWith('%') ? raw : Number(raw) || 0
    spec[form.pdbMode] = value
    spec.selector = { matchLabels: rowsToMap(form.pdbSelector) }
    return { spec }
  }

  if (key === 'priorityclasses') {
    return {
      value: form.pcValue,
      globalDefault: form.pcGlobalDefault,
      description: form.pcDescription,
      preemptionPolicy: form.pcPreemption,
    }
  }

  if (key === 'limitranges') {
    spec.limits = form.lrItems.map((item) => {
      const row: Record<string, any> = { type: item.type || 'Container' }
      const setBlock = (field: string, cpu: string, mem: string) => {
        if (!cpu && !mem) return
        row[field] = { ...(cpu ? { cpu } : {}), ...(mem ? { memory: mem } : {}) }
      }
      setBlock('max', item.maxCpu, item.maxMem)
      setBlock('min', item.minCpu, item.minMem)
      setBlock('default', item.defCpu, item.defMem)
      setBlock('defaultRequest', item.defReqCpu, item.defReqMem)
      return row
    })
    return { spec }
  }

  if (key === 'resourcequotas') {
    return { spec: { hard: mapPatchWithDeletes(rowsToMap(form.rqHard), original.value.hard) } }
  }

  if (key === 'nodes') {
    return {
      spec: {
        unschedulable: form.nodeUnschedulable,
        taints: form.nodeTaints
          .filter((x) => x.key.trim())
          .map((x) => ({
            key: x.key.trim(),
            ...(x.value ? { value: x.value } : {}),
            effect: x.effect || 'NoSchedule',
          })),
      },
    }
  }

  // namespaces：只改 metadata
  return {}
}

function npRule(rule: NpRuleRow, field: 'from' | 'to'): Record<string, any> {
  const peer: Record<string, any> = {}
  const ns = rowsToMap(rule.nsLabels)
  const pod = rowsToMap(rule.podLabels)
  if (Object.keys(ns).length) peer.namespaceSelector = { matchLabels: ns }
  if (Object.keys(pod).length) peer.podSelector = { matchLabels: pod }
  const ports = String(rule.ports ?? '')
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)
    .map((token) => {
      const [a, b] = token.split('/')
      if (b) return { protocol: a.trim().toUpperCase(), port: Number(b.trim()) || b.trim() }
      return { port: Number(a.trim()) || a.trim() }
    })
  return {
    ...(Object.keys(peer).length ? { [field]: [peer] } : {}),
    ...(ports.length ? { ports } : {}),
  }
}

function submit() {
  const patch: Record<string, any> = {}
  const meta = buildMetaPatch()
  if (meta) patch.metadata = meta
  Object.assign(patch, specPatch())
  if (!Object.keys(patch).length) {
    ElMessage.info('没有需要保存的改动')
    return
  }
  emit('save', patch)
}

// 供模板判断某些字段是否该显示
const isExternalName = computed(() => form.svcType === 'ExternalName')
const showTrafficPolicy = computed(() => form.svcType === 'NodePort' || form.svcType === 'LoadBalancer')
const isReadonlyKind = computed(() => kindKey.value === 'namespaces')
</script>

<template>
  <div class="rfe">
    <div class="rfe-toolbar">
      <span class="tiny muted">
        只提交下面这些字段，其余配置（探针、亲和性、卷挂载等）原样保留；留空的字段不会被写入。
      </span>
      <div class="rfe-actions">
        <el-button size="small" :disabled="saving" @click="reset">{{ t('k8s.editReset') }}</el-button>
        <el-button
          v-if="canWrite"
          size="small"
          type="primary"
          :loading="saving"
          @click="submit"
        >{{ t('k8s.editSave') }}</el-button>
      </div>
    </div>

    <!-- 通用元数据 -->
    <section class="rfe-section">
      <div class="rfe-title">Labels</div>
      <KvRowsEditor v-model="form.labels" key-placeholder="app" value-placeholder="值" add-label="添加标签" />
    </section>

    <section class="rfe-section">
      <div class="rfe-title">Annotations</div>
      <KvRowsEditor v-model="form.annotations" key-placeholder="example.com/key" value-placeholder="值" add-label="添加注解" />
    </section>

    <!-- Service -->
    <template v-if="kindKey === 'services'">
      <section class="rfe-section">
        <div class="rfe-grid">
          <div class="rfe-field">
            <span class="rfe-label">type</span>
            <el-select v-model="form.svcType" size="small" style="width: 100%">
              <el-option v-for="v in ['ClusterIP', 'NodePort', 'LoadBalancer', 'ExternalName']" :key="v" :label="v" :value="v" />
            </el-select>
          </div>
          <div class="rfe-field">
            <span class="rfe-label">sessionAffinity</span>
            <el-select v-model="form.svcSessionAffinity" size="small" style="width: 100%">
              <el-option label="None" value="None" />
              <el-option label="ClientIP" value="ClientIP" />
            </el-select>
          </div>
          <div v-if="showTrafficPolicy" class="rfe-field">
            <span class="rfe-label">externalTrafficPolicy</span>
            <el-select v-model="form.svcTrafficPolicy" size="small" style="width: 100%">
              <el-option label="Cluster" value="Cluster" />
              <el-option label="Local" value="Local" />
            </el-select>
          </div>
          <div v-if="isExternalName" class="rfe-field">
            <span class="rfe-label">externalName</span>
            <el-input v-model="form.svcExternalName" size="small" class="mono" placeholder="db.example.com" />
          </div>
          <div v-if="form.svcClusterIP" class="rfe-field">
            <span class="rfe-label">clusterIP（只读）</span>
            <el-input :model-value="form.svcClusterIP" size="small" class="mono" disabled />
          </div>
        </div>
      </section>

      <section class="rfe-section">
        <div class="rfe-title">selector</div>
        <KvRowsEditor v-model="form.svcSelector" key-placeholder="app" value-placeholder="值" add-label="添加选择器" />
      </section>

      <section class="rfe-section">
        <div class="rfe-title">ports</div>
        <el-table :data="form.svcPorts" size="small">
          <el-table-column label="name" width="130">
            <template #default="{ row }"><el-input v-model="row.name" size="small" class="mono" /></template>
          </el-table-column>
          <el-table-column label="port" width="110">
            <template #default="{ row }">
              <el-input-number v-model="row.port" :min="1" :max="65535" size="small" controls-position="right" style="width: 100%" />
            </template>
          </el-table-column>
          <el-table-column label="targetPort" width="120">
            <template #default="{ row }"><el-input v-model="row.targetPort" size="small" class="mono" placeholder="同 port" /></template>
          </el-table-column>
          <el-table-column label="protocol" width="100">
            <template #default="{ row }">
              <el-select v-model="row.protocol" size="small">
                <el-option v-for="p in ['TCP', 'UDP', 'SCTP']" :key="p" :label="p" :value="p" />
              </el-select>
            </template>
          </el-table-column>
          <el-table-column label="nodePort" width="120">
            <template #default="{ row }">
              <el-input-number v-model="row.nodePort" :min="30000" :max="32767" size="small" controls-position="right" style="width: 100%" />
            </template>
          </el-table-column>
          <el-table-column width="70">
            <template #default="{ $index }">
              <el-button text type="danger" size="small" @click="form.svcPorts.splice($index, 1)">删除</el-button>
            </template>
          </el-table-column>
        </el-table>
        <el-button text type="primary" size="small" @click="form.svcPorts.push({ name: '', port: 80, targetPort: '', protocol: 'TCP', nodePort: null })">
          + 添加端口
        </el-button>
      </section>
    </template>

    <!-- Ingress -->
    <template v-else-if="kindKey === 'ingresses'">
      <section class="rfe-section">
        <div class="rfe-field">
          <span class="rfe-label">ingressClassName</span>
          <el-input v-model="form.ingressClass" size="small" class="mono" placeholder="nginx" />
        </div>
      </section>

      <section class="rfe-section">
        <div class="rfe-title">TLS</div>
        <el-table :data="form.ingressTls" size="small">
          <el-table-column label="hosts（逗号分隔）" min-width="200">
            <template #default="{ row }"><el-input v-model="row.hosts" size="small" class="mono" placeholder="a.example.com, b.example.com" /></template>
          </el-table-column>
          <el-table-column label="secretName" min-width="160">
            <template #default="{ row }"><el-input v-model="row.secretName" size="small" class="mono" /></template>
          </el-table-column>
          <el-table-column width="70">
            <template #default="{ $index }">
              <el-button text type="danger" size="small" @click="form.ingressTls.splice($index, 1)">删除</el-button>
            </template>
          </el-table-column>
        </el-table>
        <el-button text type="primary" size="small" @click="form.ingressTls.push({ hosts: '', secretName: '' })">+ 添加 TLS</el-button>
      </section>

      <section v-for="(rule, ri) in form.ingressRules" :key="ri" class="rfe-section">
        <div class="rfe-title">rule {{ ri + 1 }}</div>
        <div class="rfe-field">
          <span class="rfe-label">host</span>
          <el-input v-model="rule.host" size="small" class="mono" placeholder="app.example.com（留空匹配所有）" />
        </div>
        <el-table :data="rule.paths" size="small" class="rfe-subtable">
          <el-table-column label="path" width="150">
            <template #default="{ row }"><el-input v-model="row.path" size="small" class="mono" /></template>
          </el-table-column>
          <el-table-column label="pathType" width="120">
            <template #default="{ row }">
              <el-select v-model="row.pathType" size="small">
                <el-option v-for="p in ['Prefix', 'Exact', 'ImplementationSpecific']" :key="p" :label="p" :value="p" />
              </el-select>
            </template>
          </el-table-column>
          <el-table-column label="service" min-width="140">
            <template #default="{ row }"><el-input v-model="row.serviceName" size="small" class="mono" /></template>
          </el-table-column>
          <el-table-column label="port" width="100">
            <template #default="{ row }">
              <el-input-number v-model="row.servicePort" :min="1" :max="65535" size="small" controls-position="right" style="width: 100%" />
            </template>
          </el-table-column>
          <el-table-column width="70">
            <template #default="{ $index }">
              <el-button text type="danger" size="small" @click="rule.paths.splice($index, 1)">删除</el-button>
            </template>
          </el-table-column>
        </el-table>
        <div class="rfe-inline">
          <el-button text type="primary" size="small" @click="rule.paths.push({ path: '/', pathType: 'Prefix', serviceName: '', servicePort: 80 })">
            + 添加路径
          </el-button>
          <el-button text type="danger" size="small" @click="form.ingressRules.splice(ri, 1)">删除该 rule</el-button>
        </div>
      </section>
      <el-button text type="primary" size="small" @click="form.ingressRules.push({ host: '', paths: [{ path: '/', pathType: 'Prefix', serviceName: '', servicePort: 80 }] })">
        + 添加 rule
      </el-button>
    </template>

    <!-- NetworkPolicy -->
    <template v-else-if="kindKey === 'networkpolicies'">
      <section class="rfe-section">
        <div class="rfe-title">podSelector（作用范围）</div>
        <KvRowsEditor v-model="form.npSelector" key-placeholder="app" value-placeholder="值" add-label="添加选择器" />
      </section>
      <section class="rfe-section">
        <div class="rfe-field">
          <span class="rfe-label">policyTypes</span>
          <el-select v-model="form.npTypes" multiple size="small" style="width: 100%">
            <el-option label="Ingress" value="Ingress" />
            <el-option label="Egress" value="Egress" />
          </el-select>
        </div>
      </section>
      <section v-for="(group, gi) in [{ key: 'ingress', label: 'ingress（允许进入）', rows: form.npIngress }, { key: 'egress', label: 'egress（允许出去）', rows: form.npEgress }]" :key="gi" class="rfe-section">
        <div class="rfe-title">{{ group.label }}</div>
        <div v-for="(rule, ri) in group.rows" :key="ri" class="rfe-rule">
          <div class="rfe-rule-head">
            <span class="tiny muted">规则 {{ ri + 1 }}</span>
            <el-button text type="danger" size="small" @click="group.rows.splice(ri, 1)">删除</el-button>
          </div>
          <div class="rfe-sub">namespaceSelector</div>
          <KvRowsEditor v-model="rule.nsLabels" key-placeholder="kubernetes.io/metadata.name" add-label="添加" />
          <div class="rfe-sub">podSelector</div>
          <KvRowsEditor v-model="rule.podLabels" key-placeholder="app" add-label="添加" />
          <div class="rfe-field">
            <span class="rfe-label">ports（TCP/80, UDP/53）</span>
            <el-input v-model="rule.ports" size="small" class="mono" placeholder="TCP/80" />
          </div>
        </div>
        <el-button text type="primary" size="small" @click="group.rows.push({ nsLabels: [], podLabels: [], ports: '' })">+ 添加规则</el-button>
      </section>
    </template>

    <!-- ConfigMap -->
    <template v-else-if="kindKey === 'configmaps'">
      <section class="rfe-section">
        <div class="rfe-field">
          <span class="rfe-label">immutable</span>
          <el-switch v-model="form.cmImmutable" />
          <span class="tiny muted">开启后该 ConfigMap 不能再修改（谨慎）</span>
        </div>
      </section>
      <section class="rfe-section">
        <div class="rfe-title">data</div>
        <KvRowsEditor v-model="form.cmData" value-type="textarea" add-label="添加键值" />
      </section>
    </template>

    <!-- Secret -->
    <template v-else-if="kindKey === 'secrets'">
      <section class="rfe-section">
        <div class="rfe-field">
          <span class="rfe-label">type</span>
          <el-select v-model="form.secretType" size="small" style="width: 100%">
            <el-option v-for="v in ['Opaque', 'kubernetes.io/tls', 'kubernetes.io/dockerconfigjson', 'kubernetes.io/basic-auth', 'kubernetes.io/ssh-auth']" :key="v" :label="v" :value="v" />
          </el-select>
        </div>
      </section>
      <section class="rfe-section">
        <div class="rfe-title">data / stringData</div>
        <div class="tiny muted" style="margin-bottom: 6px">
          已有键的值是 base64，不回显：留空表示保持原值，填入新值则覆盖；删除整行会把该键从 Secret 里移除。
        </div>
        <KvRowsEditor v-model="form.secretData" value-type="password" key-placeholder="KEY" value-placeholder="留空=不修改" add-label="添加键值" />
      </section>
    </template>

    <!-- PVC -->
    <template v-else-if="kindKey === 'persistentvolumeclaims'">
      <section class="rfe-section">
        <div class="rfe-grid">
          <div class="rfe-field">
            <span class="rfe-label">resources.requests.storage</span>
            <el-input v-model="form.pvcStorage" size="small" class="mono" placeholder="10Gi" />
          </div>
          <div class="rfe-field">
            <span class="rfe-label">storageClassName</span>
            <el-input v-model="form.pvcStorageClass" size="small" class="mono" placeholder="local-path" />
          </div>
          <div class="rfe-field">
            <span class="rfe-label">volumeMode</span>
            <el-select v-model="form.pvcVolumeMode" size="small" style="width: 100%">
              <el-option label="Filesystem" value="Filesystem" />
              <el-option label="Block" value="Block" />
            </el-select>
          </div>
          <div class="rfe-field">
            <span class="rfe-label">accessModes</span>
            <el-select v-model="form.pvcAccessModes" multiple size="small" style="width: 100%">
              <el-option v-for="m in ['ReadWriteOnce', 'ReadOnlyMany', 'ReadWriteMany', 'ReadWriteOncePod']" :key="m" :label="m" :value="m" />
            </el-select>
          </div>
        </div>
        <div class="tiny muted" style="margin-top: 6px">已绑定的 PVC 只有 storage 可以扩容（需 StorageClass 允许），其余字段不可变。</div>
      </section>
    </template>

    <!-- PV -->
    <template v-else-if="kindKey === 'persistentvolumes'">
      <section class="rfe-section">
        <div class="rfe-grid">
          <div class="rfe-field">
            <span class="rfe-label">capacity.storage</span>
            <el-input v-model="form.pvCapacity" size="small" class="mono" placeholder="10Gi" />
          </div>
          <div class="rfe-field">
            <span class="rfe-label">persistentVolumeReclaimPolicy</span>
            <el-select v-model="form.pvReclaimPolicy" size="small" style="width: 100%">
              <el-option v-for="v in ['Retain', 'Delete', 'Recycle']" :key="v" :label="v" :value="v" />
            </el-select>
          </div>
          <div class="rfe-field">
            <span class="rfe-label">storageClassName</span>
            <el-input v-model="form.pvStorageClass" size="small" class="mono" />
          </div>
          <div class="rfe-field">
            <span class="rfe-label">volumeMode</span>
            <el-select v-model="form.pvVolumeMode" size="small" style="width: 100%">
              <el-option label="Filesystem" value="Filesystem" />
              <el-option label="Block" value="Block" />
            </el-select>
          </div>
          <div class="rfe-field" style="grid-column: span 2">
            <span class="rfe-label">accessModes</span>
            <el-select v-model="form.pvAccessModes" multiple size="small" style="width: 100%">
              <el-option v-for="m in ['ReadWriteOnce', 'ReadOnlyMany', 'ReadWriteMany', 'ReadWriteOncePod']" :key="m" :label="m" :value="m" />
            </el-select>
          </div>
        </div>
        <div v-if="form.pvSource" class="tiny muted" style="margin-top: 6px">
          卷来源（只读）：{{ form.pvSource }} —— 更换存储后端请用 YAML 标签页。
        </div>
      </section>
    </template>

    <!-- StorageClass -->
    <template v-else-if="kindKey === 'storageclasses'">
      <section class="rfe-section">
        <div class="rfe-grid">
          <div class="rfe-field">
            <span class="rfe-label">provisioner（只读）</span>
            <el-input :model-value="form.scProvisioner" size="small" class="mono" disabled />
          </div>
          <div class="rfe-field">
            <span class="rfe-label">reclaimPolicy</span>
            <el-select v-model="form.scReclaimPolicy" size="small" style="width: 100%">
              <el-option v-for="v in ['Delete', 'Retain']" :key="v" :label="v" :value="v" />
            </el-select>
          </div>
          <div class="rfe-field">
            <span class="rfe-label">volumeBindingMode</span>
            <el-select v-model="form.scBindingMode" size="small" style="width: 100%">
              <el-option label="Immediate" value="Immediate" />
              <el-option label="WaitForFirstConsumer" value="WaitForFirstConsumer" />
            </el-select>
          </div>
          <div class="rfe-field">
            <span class="rfe-label">allowVolumeExpansion</span>
            <el-switch v-model="form.scExpansion" />
          </div>
        </div>
      </section>
      <section class="rfe-section">
        <div class="rfe-title">parameters</div>
        <KvRowsEditor v-model="form.scParameters" add-label="添加参数" />
      </section>
    </template>

    <!-- ServiceAccount -->
    <template v-else-if="kindKey === 'serviceaccounts'">
      <section class="rfe-section">
        <div class="rfe-field">
          <span class="rfe-label">automountServiceAccountToken</span>
          <el-switch v-model="form.saAutomount" />
        </div>
        <div class="rfe-title">imagePullSecrets</div>
        <div class="tiny muted" style="margin-bottom: 6px">填 Secret 名称即可（这些 Secret 必须已存在于同一命名空间）。</div>
        <KvRowsEditor v-model="form.saPullSecrets" key-placeholder="secret 名称" add-label="添加 imagePullSecret" />
      </section>
    </template>

    <!-- HPA -->
    <template v-else-if="kindKey === 'horizontalpodautoscalers'">
      <section class="rfe-section">
        <div class="rfe-grid">
          <div class="rfe-field">
            <span class="rfe-label">scaleTargetRef（只读）</span>
            <el-input :model-value="form.hpaTarget" size="small" class="mono" disabled />
          </div>
          <div class="rfe-field">
            <span class="rfe-label">minReplicas</span>
            <el-input-number v-model="form.hpaMin" :min="1" :max="1000" size="small" controls-position="right" style="width: 100%" />
          </div>
          <div class="rfe-field">
            <span class="rfe-label">maxReplicas</span>
            <el-input-number v-model="form.hpaMax" :min="1" :max="1000" size="small" controls-position="right" style="width: 100%" />
          </div>
          <div class="rfe-field">
            <span class="rfe-label">CPU 目标利用率（%）</span>
            <el-input-number v-model="form.hpaCpu" :min="1" :max="100" size="small" controls-position="right" style="width: 100%" />
          </div>
        </div>
        <div v-if="form.hpaMetricsNote" class="tiny muted" style="margin-top: 6px">
          当前还有其它指标（{{ form.hpaMetricsNote }}）：一旦保存会只保留 CPU 指标，多指标请用 YAML 编辑。
        </div>
      </section>
    </template>

    <!-- PDB -->
    <template v-else-if="kindKey === 'poddisruptionbudgets'">
      <section class="rfe-section">
        <div class="rfe-grid">
          <div class="rfe-field">
            <span class="rfe-label">策略</span>
            <el-select v-model="form.pdbMode" size="small" style="width: 100%">
              <el-option label="minAvailable" value="minAvailable" />
              <el-option label="maxUnavailable" value="maxUnavailable" />
            </el-select>
          </div>
          <div class="rfe-field">
            <span class="rfe-label">取值（数字或百分比）</span>
            <el-input v-model="form.pdbValue" size="small" class="mono" placeholder="1 或 50%" />
          </div>
        </div>
        <div class="rfe-title">selector</div>
        <KvRowsEditor v-model="form.pdbSelector" key-placeholder="app" add-label="添加选择器" />
      </section>
    </template>

    <!-- PriorityClass -->
    <template v-else-if="kindKey === 'priorityclasses'">
      <section class="rfe-section">
        <div class="rfe-grid">
          <div class="rfe-field">
            <span class="rfe-label">value</span>
            <el-input-number v-model="form.pcValue" :min="-2147483648" :max="1000000000" size="small" controls-position="right" style="width: 100%" />
          </div>
          <div class="rfe-field">
            <span class="rfe-label">globalDefault</span>
            <el-switch v-model="form.pcGlobalDefault" />
          </div>
          <div class="rfe-field">
            <span class="rfe-label">preemptionPolicy</span>
            <el-select v-model="form.pcPreemption" size="small" style="width: 100%">
              <el-option label="PreemptLowerPriority" value="PreemptLowerPriority" />
              <el-option label="Never" value="Never" />
            </el-select>
          </div>
          <div class="rfe-field" style="grid-column: span 2">
            <span class="rfe-label">description</span>
            <el-input v-model="form.pcDescription" size="small" class="mono" />
          </div>
        </div>
      </section>
    </template>

    <!-- LimitRange -->
    <template v-else-if="kindKey === 'limitranges'">
      <section class="rfe-section">
        <div class="rfe-title">limits</div>
        <el-table :data="form.lrItems" size="small">
          <el-table-column label="type" width="120">
            <template #default="{ row }">
              <el-select v-model="row.type" size="small">
                <el-option v-for="v in ['Container', 'Pod', 'PersistentVolumeClaim']" :key="v" :label="v" :value="v" />
              </el-select>
            </template>
          </el-table-column>
          <el-table-column label="max cpu / mem" min-width="150">
            <template #default="{ row }">
              <div class="rfe-pair">
                <el-input v-model="row.maxCpu" size="small" class="mono" placeholder="cpu" />
                <el-input v-model="row.maxMem" size="small" class="mono" placeholder="mem" />
              </div>
            </template>
          </el-table-column>
          <el-table-column label="min cpu / mem" min-width="150">
            <template #default="{ row }">
              <div class="rfe-pair">
                <el-input v-model="row.minCpu" size="small" class="mono" placeholder="cpu" />
                <el-input v-model="row.minMem" size="small" class="mono" placeholder="mem" />
              </div>
            </template>
          </el-table-column>
          <el-table-column label="default cpu / mem" min-width="150">
            <template #default="{ row }">
              <div class="rfe-pair">
                <el-input v-model="row.defCpu" size="small" class="mono" placeholder="cpu" />
                <el-input v-model="row.defMem" size="small" class="mono" placeholder="mem" />
              </div>
            </template>
          </el-table-column>
          <el-table-column label="defaultRequest cpu / mem" min-width="160">
            <template #default="{ row }">
              <div class="rfe-pair">
                <el-input v-model="row.defReqCpu" size="small" class="mono" placeholder="cpu" />
                <el-input v-model="row.defReqMem" size="small" class="mono" placeholder="mem" />
              </div>
            </template>
          </el-table-column>
          <el-table-column width="70">
            <template #default="{ $index }">
              <el-button text type="danger" size="small" @click="form.lrItems.splice($index, 1)">删除</el-button>
            </template>
          </el-table-column>
        </el-table>
        <el-button text type="primary" size="small" @click="form.lrItems.push(emptyLimitRow())">+ 添加条目</el-button>
      </section>
    </template>

    <!-- ResourceQuota -->
    <template v-else-if="kindKey === 'resourcequotas'">
      <section class="rfe-section">
        <div class="rfe-title">hard</div>
        <div class="tiny muted" style="margin-bottom: 6px">常用键：requests.cpu、requests.memory、limits.cpu、limits.memory、pods、services、persistentvolumeclaims。</div>
        <KvRowsEditor v-model="form.rqHard" key-placeholder="requests.cpu" value-placeholder="10" add-label="添加配额项" />
      </section>
    </template>

    <!-- Node -->
    <template v-else-if="kindKey === 'nodes'">
      <section class="rfe-section">
        <div class="rfe-field">
          <span class="rfe-label">unschedulable（停止调度）</span>
          <el-switch v-model="form.nodeUnschedulable" />
          <span class="tiny muted">相当于 kubectl cordon / uncordon</span>
        </div>
      </section>
      <section class="rfe-section">
        <div class="rfe-title">taints</div>
        <el-table :data="form.nodeTaints" size="small">
          <el-table-column label="key" min-width="150">
            <template #default="{ row }"><el-input v-model="row.key" size="small" class="mono" /></template>
          </el-table-column>
          <el-table-column label="value" min-width="130">
            <template #default="{ row }"><el-input v-model="row.value" size="small" class="mono" /></template>
          </el-table-column>
          <el-table-column label="effect" width="150">
            <template #default="{ row }">
              <el-select v-model="row.effect" size="small">
                <el-option v-for="v in ['NoSchedule', 'PreferNoSchedule', 'NoExecute']" :key="v" :label="v" :value="v" />
              </el-select>
            </template>
          </el-table-column>
          <el-table-column width="70">
            <template #default="{ $index }">
              <el-button text type="danger" size="small" @click="form.nodeTaints.splice($index, 1)">删除</el-button>
            </template>
          </el-table-column>
        </el-table>
        <el-button text type="primary" size="small" @click="form.nodeTaints.push({ key: '', value: '', effect: 'NoSchedule' })">+ 添加污点</el-button>
        <div class="tiny muted" style="margin-top: 6px">污点会整体替换：这里列出的就是保存后的全部污点。</div>
      </section>
    </template>

    <!-- Namespace -->
    <template v-else-if="isReadonlyKind">
      <section class="rfe-section">
        <div class="tiny muted">Namespace 能改的只有上面的 Labels / Annotations；状态与配额限制由集群维护。</div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.rfe { display: flex; flex-direction: column; gap: 16px; }
.rfe-toolbar { display: flex; align-items: center; justify-content: space-between; gap: 12px; }
.rfe-actions { display: flex; gap: 8px; flex: none; }
.rfe-section { border: 1px solid var(--el-border-color-lighter); border-radius: 6px; padding: 10px 12px; }
.rfe-title { font-size: 12px; font-weight: 600; color: var(--el-text-color-secondary); margin-bottom: 8px; }
.rfe-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.rfe-field { display: flex; flex-direction: column; gap: 4px; }
.rfe-label { font-size: 12px; color: var(--el-text-color-secondary); font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
.rfe-sub { font-size: 12px; color: var(--el-text-color-secondary); margin: 6px 0 4px; }
.rfe-inline { display: flex; gap: 12px; align-items: center; }
.rfe-rule { border: 1px dashed var(--el-border-color); border-radius: 6px; padding: 8px 10px; margin-bottom: 8px; }
.rfe-rule-head { display: flex; justify-content: space-between; align-items: center; }
.rfe-pair { display: flex; gap: 6px; }
.rfe-subtable { margin-bottom: 4px; }
</style>

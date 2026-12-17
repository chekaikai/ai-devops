<script setup lang="ts">
/**
 * 步骤入参可视化表单。
 *
 * 把 image-build / deploy-* / git-branch-check 常用的入参从「手写 JSON + 复制 UUID」
 * 变成下拉选择：服务、分支、集群、命名空间、Deployment、镜像仓库都按名称展示，
 * 实际写入定义的值也是名称（后端按 ID 或名称都能解析）。
 */
import { computed, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useQuery } from '@tanstack/vue-query'
import { request } from '@/lib/api'
import type { DockerHost, Host, K8sCluster, K8sOptions, RegistryOptions, Service } from '@/lib/types'
import { isDeployPlugin, runnerTools } from '@/lib/pipelineInputs'

type InputMap = Record<string, unknown>

const props = defineProps<{
  plugin: string
  modelValue?: InputMap
}>()

const emit = defineEmits<{ 'update:modelValue': [InputMap] }>()

const { t } = useI18n()

const toolFields = computed(() => {
  const fields: Record<string, string[]> = { helm: ['chart','namespace','release','valuesFile'], sonarqube: ['serverUrl','projectKey'], buildkit: ['address','destination'] }
  return [...(fields[props.plugin] ?? []), 'workDir', 'command']
})
const value = computed<InputMap>(() => props.modelValue ?? {})

function text(key: string): string {
  const v = value.value[key]
  if (typeof v === 'string') return v
  if (typeof v === 'object' && v && '$output' in v) return '$output: ' + String(v.$output)
  if (typeof v === 'object' && v && '$var' in v) return '$var: ' + String(v.$var)
  if (v === undefined || v === null) return ''
  return String(v)
}

function numberOf(key: string, fallback: number): number {
  const v = value.value[key]
  const n = typeof v === 'number' ? v : typeof v === 'string' ? Number(v) : NaN
  return Number.isFinite(n) ? n : fallback
}

/** 清空字段时直接删掉 key，避免提交一堆空字符串给插件。 */
function set(key: string, val: unknown) {
  const next: InputMap = { ...value.value }
  if (val === '' || val === undefined || val === null) delete next[key]
  else next[key] = val
  emit('update:modelValue', next)
}

function setStr(key: string, val: unknown) {
  set(key, typeof val === 'string' ? val : val ?? '')
}

function stringList(key: string): string[] {
  const v = value.value[key]
  if (Array.isArray(v)) return v.map((item) => String(item)).filter(Boolean)
  if (typeof v === 'string' && v.trim()) {
    return v.split(/[,\n]/).map((s) => s.trim()).filter(Boolean)
  }
  return []
}

const hostIdsModel = computed(() => stringList('hostIds'))

function setList(key: string, val: unknown) {
  const list = Array.isArray(val) ? val.map((item) => String(item).trim()).filter(Boolean) : []
  set(key, list.length > 0 ? list : '')
}

function boolOf(key: string): boolean {
  const v = value.value[key]
  return v === true || v === 'true'
}

function selectorText(key: string): string {
  const v = value.value[key]
  if (!v || typeof v !== 'object' || Array.isArray(v)) return ''
  return Object.entries(v as Record<string, unknown>)
    .filter(([k]) => k)
    .map(([k, val]) => `${k}=${val ?? ''}`)
    .join(', ')
}

function setSelectorVal(key: string, val: unknown) {
  const raw = typeof val === 'string' ? val : ''
  const out: Record<string, string> = {}
  for (const part of raw.split(',')) {
    const idx = part.indexOf('=')
    if (idx <= 0) continue
    const k = part.slice(0, idx).trim()
    const v = part.slice(idx + 1).trim()
    if (k && v) out[k] = v
  }
  set(key, Object.keys(out).length > 0 ? out : '')
}

// ── 平台数据（与其它页面共享 query 缓存）──────────────────────
const { data: serviceData } = useQuery({
  queryKey: ['services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
  staleTime: 60_000,
})
const services = computed(() => serviceData.value?.items ?? [])

const { data: clusterData } = useQuery({
  queryKey: ['k8s-clusters'],
  queryFn: () => request<{ items: K8sCluster[] }>('/api/k8s'),
  staleTime: 60_000,
  retry: false,
})
const clusters = computed(() => clusterData.value?.items ?? [])

const { data: registryData } = useQuery({
  queryKey: ['registry-options'],
  queryFn: () => request<RegistryOptions>('/api/registries/options'),
  staleTime: 60_000,
  retry: false,
})
const registries = computed(() => registryData.value?.items ?? [])

const { data: hostData } = useQuery({
  queryKey: ['pipeline-hosts'],
  queryFn: () => request<{ items: Host[] }>('/api/hosts'),
  enabled: computed(() => props.plugin === 'deploy-vm'),
  staleTime: 60_000,
  retry: false,
})
const hosts = computed(() => hostData.value?.items ?? [])

const { data: hostGroupData } = useQuery({
  queryKey: ['pipeline-host-groups'],
  queryFn: () => request<{ groups: string[] }>('/api/hosts/groups'),
  enabled: computed(() => props.plugin === 'deploy-vm'),
  staleTime: 60_000,
  retry: false,
})
const hostGroups = computed(() => hostGroupData.value?.groups ?? [])

const { data: dockerHostData } = useQuery({
  queryKey: ['pipeline-docker-hosts'],
  queryFn: () => request<{ items: DockerHost[] }>('/api/docker/hosts'),
  enabled: computed(() => props.plugin === 'deploy-docker'),
  staleTime: 60_000,
  retry: false,
})
const dockerHosts = computed(() => dockerHostData.value?.items ?? [])

/**
 * 旧流水线里存的是 UUID：选项到达后把它归一成名称。
 * 只在能唯一匹配到条目时改，未知值原样保留（可能是手工写的表达式或已删对象）。
 */
function normalizeId(key: string, list: { id: string; name?: string; repoUrl?: string }[]) {
  const current = text(key)
  if (!current) return
  const hit = list.find((item) => item.id === current)
  if (hit && hit.name && hit.name !== current) set(key, hit.name)
}
watch(services, (list) => normalizeId('serviceId', list), { immediate: true })
watch(clusters, (list) => normalizeId('clusterId', list), { immediate: true })
watch(registries, (list) => normalizeId('registryId', list), { immediate: true })

// ── 分支下拉：按选中的服务读取远端分支 ────────────────────────
const serviceKey = computed(() => text('serviceId').trim())
const serviceId = computed(() => {
  const key = serviceKey.value
  if (!key) return ''
  const hit = services.value.find((s) => s.name === key || s.id === key || s.key === key)
  return hit ? hit.id : key
})
const needsBranch = computed(() => props.plugin === 'image-build' || props.plugin === 'git-branch-check')
const {
  data: branchData,
  isFetching: branchesLoading,
  isError: branchesFailed,
} = useQuery({
  queryKey: computed(() => ['pipeline-branches', serviceId.value]),
  queryFn: () => request<{ items: string[] }>(
    `/api/services/branches?serviceId=${encodeURIComponent(serviceId.value)}`,
  ),
  enabled: computed(() => Boolean(serviceId.value) && needsBranch.value),
  staleTime: 60_000,
  retry: false,
})
const branches = computed(() => branchData.value?.items ?? [])

// ── 集群选项：命名空间 / Deployment 下拉 ──────────────────────
const deployPlugin = computed(() => isDeployPlugin(props.plugin))
const clusterKey = computed(() => text('clusterId').trim())
const clusterId = computed(() => {
  const key = clusterKey.value
  if (!key) return ''
  const hit = clusters.value.find((c) => c.name === key || c.id === key)
  return hit ? hit.id : key
})
const { data: optionsData, isFetching: optionsLoading } = useQuery({
  queryKey: computed(() => ['pipeline-k8s-options', clusterId.value]),
  queryFn: () => request<K8sOptions>(`/api/k8s/${encodeURIComponent(clusterId.value)}/options`),
  enabled: computed(() => deployPlugin.value && Boolean(clusterId.value)),
  retry: false,
})
const namespaces = computed(() => {
  const setOfNs = new Set<string>()
  const preferred = optionsData.value?.defaultNamespace
  if (preferred) setOfNs.add(preferred)
  for (const n of optionsData.value?.namespaces ?? []) {
    if (!n.name.startsWith('kube-')) setOfNs.add(n.name)
  }
  setOfNs.add('default')
  return [...setOfNs]
})
const deployments = computed(() => {
  const ns = text('namespace').trim()
  const names = new Set<string>()
  for (const d of optionsData.value?.deployments ?? []) {
    if (ns && d.namespace !== ns) continue
    if (d.kind && d.kind !== 'Deployment') continue
    names.add(d.name)
  }
  return [...names].sort()
})

// 语言清单来自「构建工具链」页面：新增 java8 这类版本标识后这里自动出现，
// 不再在代码里维护一份可能与后端不一致的固定列表。
const { data: toolchainOptions } = useQuery({
  queryKey: ['build-toolchain-options'],
  queryFn: () => request<{ items: { value: string; label: string }[] }>('/api/build-toolchains/options'),
  staleTime: 60_000,
  retry: false,
})
const languageOptions = computed(() => toolchainOptions.value?.items ?? [])

const { data: toolchainListData } = useQuery({
  queryKey: ['build-toolchains'],
  queryFn: () => request<{ items: { id: string; language: string; label: string; image: string; enabled: boolean }[] }>('/api/build-toolchains'),
  enabled: computed(() => props.plugin === 'image-build'),
  staleTime: 60_000,
  retry: false,
})
const buildImageOptions = computed(() => {
  const seen = new Set<string>()
  const out: { label: string; image: string }[] = []
  for (const tc of toolchainListData.value?.items ?? []) {
    if (!tc.enabled || !tc.image || seen.has(tc.image)) continue
    seen.add(tc.image)
    out.push({ label: tc.label || tc.language, image: tc.image })
  }
  return out
})
</script>

<template>
  <div class="input-form">
    <template v-if="runnerTools.includes(plugin)">
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldService') }}</span>
        <el-select :model-value="text('serviceId')" clearable filterable @update:model-value="(v: string) => setStr('serviceId', v)">
          <el-option v-for="svc in services" :key="svc.id" :label="svc.name" :value="svc.name" />
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldBranch') }}</span>
        <el-input :model-value="text('branch')" @update:model-value="(v: string) => setStr('branch', v)" />
      </div>
      <div v-if="plugin === 'helm'" class="field">
        <span class="field-label">Helm</span>
        <el-select :model-value="text('action') || 'lint'" @update:model-value="(v: string) => setStr('action', v)">
          <el-option v-for="v in ['lint','template','upgrade']" :key="v" :value="v" />
        </el-select>
      </div>
      <div v-for="key in toolFields" :key="key" class="field">
        <span class="field-label">{{ key }}</span>
        <el-input :model-value="text(key)" @update:model-value="(v: string) => setStr(key, v)" />
      </div>
      <span class="tiny muted wide">{{ t('pipelines.toolHint') }}</span>
    </template>
    <!-- image-build：检出、编译、构建并推送镜像 -->
    <template v-else-if="plugin === 'image-build'">
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldService') }}</span>
        <el-select
          :model-value="text('serviceId')"
          filterable
          clearable
          class="w"
          :placeholder="t('pipelines.fieldServicePlaceholder')"
          @update:model-value="(val: unknown) => setStr('serviceId', val)"
        >
          <el-option v-for="s in services" :key="s.id" :label="s.name" :value="s.name">
            <span class="opt-main">{{ s.name }}</span>
            <span class="opt-sub">{{ s.repoUrl }}</span>
          </el-option>
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldBranch') }}</span>
        <el-select
          :model-value="text('branch')"
          filterable
          allow-create
          default-first-option
          clearable
          class="w"
          :loading="branchesLoading"
          :placeholder="t('pipelines.fieldBranchPlaceholder')"
          @update:model-value="(val: unknown) => setStr('branch', val)"
        >
          <el-option v-for="b in branches" :key="b" :label="b" :value="b" />
        </el-select>
        <span v-if="branchesFailed" class="field-tip warn">{{ t('pipelines.fieldBranchFailed') }}</span>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldLanguage') }}</span>
        <el-select
          :model-value="text('language')"
          filterable
          allow-create
          default-first-option
          clearable
          class="w"
          :placeholder="t('pipelines.fieldLanguagePlaceholder')"
          @update:model-value="(val: unknown) => setStr('language', val)"
        >
          <el-option v-for="lang in languageOptions" :key="lang.value" :label="lang.label" :value="lang.value" />
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldBuildImage') }}</span>
        <el-select
          :model-value="text('buildImage')"
          filterable
          allow-create
          default-first-option
          clearable
          class="w"
          :placeholder="t('pipelines.fieldBuildImagePlaceholder')"
          @update:model-value="(val: unknown) => setStr('buildImage', val)"
        >
          <el-option v-for="opt in buildImageOptions" :key="opt.image" :label="opt.image" :value="opt.image">
            <span class="opt-main">{{ opt.label }}</span>
            <span class="opt-sub">{{ opt.image }}</span>
          </el-option>
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldRegistry') }}</span>
        <el-select
          :model-value="text('registryId')"
          filterable
          clearable
          class="w"
          :placeholder="t('pipelines.fieldRegistryPlaceholder')"
          @update:model-value="(val: unknown) => setStr('registryId', val)"
        >
          <el-option v-for="r in registries" :key="r.id" :label="r.name" :value="r.name">
            <span class="opt-main">{{ r.name }}</span>
            <span class="opt-sub">{{ r.host }}</span>
          </el-option>
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldBuildCluster') }}</span>
        <el-select
          :model-value="text('clusterId')"
          filterable
          clearable
          class="w"
          :placeholder="t('pipelines.fieldBuildClusterPlaceholder')"
          @update:model-value="(val: unknown) => setStr('clusterId', val)"
        >
          <el-option v-for="c in clusters" :key="c.id" :label="c.name" :value="c.name" />
        </el-select>
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldImage') }}</span>
        <el-input
          :model-value="text('image')"
          class="mono"
          :placeholder="t('pipelines.fieldImagePlaceholder')"
          @update:model-value="(val: unknown) => setStr('image', val)"
        />
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldCommit') }}</span>
        <el-input
          :model-value="text('commit')"
          class="mono"
          :placeholder="t('pipelines.fieldCommitPlaceholder')"
          @update:model-value="(val: unknown) => setStr('commit', val)"
        />
      </div>
    </template>

    <!-- git-branch-check：校验分支存在 -->
    <template v-else-if="plugin === 'git-branch-check'">
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldService') }}</span>
        <el-select
          :model-value="text('serviceId')"
          filterable
          clearable
          class="w"
          :placeholder="t('pipelines.fieldServicePlaceholder')"
          @update:model-value="(val: unknown) => setStr('serviceId', val)"
        >
          <el-option v-for="s in services" :key="s.id" :label="s.name" :value="s.name" />
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldBranch') }}</span>
        <el-select
          :model-value="text('branch')"
          filterable
          allow-create
          default-first-option
          clearable
          class="w"
          :loading="branchesLoading"
          :placeholder="t('pipelines.fieldBranchPlaceholder')"
          @update:model-value="(val: unknown) => setStr('branch', val)"
        >
          <el-option v-for="b in branches" :key="b" :label="b" :value="b" />
        </el-select>
      </div>
    </template>

    <!-- deploy-rolling / deploy-canary：选集群、命名空间与工作负载 -->
    <template v-else-if="deployPlugin">
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldCluster') }}</span>
        <el-select
          :model-value="text('clusterId')"
          filterable
          clearable
          class="w"
          :placeholder="t('pipelines.fieldClusterPlaceholder')"
          @update:model-value="(val: unknown) => setStr('clusterId', val)"
        >
          <el-option v-for="c in clusters" :key="c.id" :label="c.name" :value="c.name" />
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldNamespace') }}</span>
        <el-select
          :model-value="text('namespace')"
          filterable
          allow-create
          default-first-option
          clearable
          class="w"
          :loading="optionsLoading"
          :placeholder="t('pipelines.fieldNamespacePlaceholder')"
          @update:model-value="(val: unknown) => setStr('namespace', val)"
        >
          <el-option v-for="ns in namespaces" :key="ns" :label="ns" :value="ns" />
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldDeployment') }}</span>
        <el-select
          :model-value="text('deployment')"
          filterable
          allow-create
          default-first-option
          clearable
          class="w"
          :loading="optionsLoading"
          :placeholder="t('pipelines.fieldDeploymentPlaceholder')"
          @update:model-value="(val: unknown) => setStr('deployment', val)"
        >
          <el-option v-for="name in deployments" :key="name" :label="name" :value="name" />
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldContainer') }}</span>
        <el-input
          :model-value="text('container')"
          class="mono"
          :placeholder="t('pipelines.fieldContainerPlaceholder')"
          @update:model-value="(val: unknown) => setStr('container', val)"
        />
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldImage') }}</span>
        <el-input
          :model-value="text('image')"
          class="mono"
          :placeholder="t('pipelines.fieldDeployImagePlaceholder')"
          @update:model-value="(val: unknown) => setStr('image', val)"
        />
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldHealthUrl') }}</span>
        <el-input :model-value="text('healthUrl')" placeholder="https://app.example.com/health" @update:model-value="(v: string) => setStr('healthUrl', v)" />
      </div>
      <div v-if="plugin === 'deploy-canary'" class="field">
        <span class="field-label">{{ t('pipelines.fieldReplicas') }}</span>
        <el-input-number
          :model-value="numberOf('replicas', 1)"
          :min="1"
          :max="100"
          size="small"
          controls-position="right"
          @update:model-value="(val: unknown) => set('replicas', val)"
        />
      </div>
      <template v-if="plugin === 'deploy-blue-green'">
        <div class="field">
          <span class="field-label">{{ t('pipelines.fieldK8sService') }}</span>
          <el-input
            :model-value="text('service')"
            class="mono"
            :placeholder="t('pipelines.fieldK8sServicePlaceholder')"
            @update:model-value="(val: unknown) => setStr('service', val)"
          />
        </div>
        <div class="field">
          <span class="field-label">{{ t('pipelines.fieldCurrentSelector') }}</span>
          <el-input
            :model-value="selectorText('currentSelector')"
            class="mono"
            :placeholder="t('pipelines.fieldSelectorPlaceholder')"
            @update:model-value="(val: unknown) => setSelectorVal('currentSelector', val)"
          />
        </div>
        <div class="field">
          <span class="field-label">{{ t('pipelines.fieldNextSelector') }}</span>
          <el-input
            :model-value="selectorText('nextSelector')"
            class="mono"
            :placeholder="t('pipelines.fieldSelectorPlaceholder')"
            @update:model-value="(val: unknown) => setSelectorVal('nextSelector', val)"
          />
        </div>
      </template>
      <div v-else class="field">
        <span class="field-label">{{ t('pipelines.fieldAutoRollback') }}</span>
        <el-checkbox
          :model-value="boolOf('autoRollback')"
          @update:model-value="(val: unknown) => set('autoRollback', val ? true : '')"
        >
          {{ t('pipelines.fieldAutoRollbackHint') }}
        </el-checkbox>
      </div>
    </template>

    <!-- deploy-vm：通过 SSH 发布到纳管主机或主机组 -->
    <template v-else-if="plugin === 'deploy-vm'">
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldHosts') }}</span>
        <el-select
          :model-value="hostIdsModel"
          multiple
          filterable
          allow-create
          default-first-option
          clearable
          class="w"
          :placeholder="t('pipelines.fieldHostsPlaceholder')"
          @update:model-value="(val: unknown) => setList('hostIds', val)"
        >
          <el-option v-for="h in hosts" :key="h.id" :label="h.name" :value="h.name">
            <span class="opt-main">{{ h.name }}</span>
            <span class="opt-sub">{{ h.ip }} · {{ h.env }}</span>
          </el-option>
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldHostGroup') }}</span>
        <el-select
          :model-value="text('hostGroup')"
          filterable
          allow-create
          default-first-option
          clearable
          class="w"
          :placeholder="t('pipelines.fieldHostGroupPlaceholder')"
          @update:model-value="(val: unknown) => setStr('hostGroup', val)"
        >
          <el-option v-for="g in hostGroups" :key="g" :label="g" :value="g" />
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldService') }}</span>
        <el-input
          :model-value="text('service')"
          class="mono"
          :placeholder="t('pipelines.fieldServicePlaceholder')"
          @update:model-value="(val: unknown) => setStr('service', val)"
        />
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldEnv') }}</span>
        <el-input
          :model-value="text('env')"
          placeholder="prod / staging / test"
          @update:model-value="(val: unknown) => setStr('env', val)"
        />
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldPort') }}</span>
        <el-input-number
          :model-value="numberOf('port', 0)"
          :min="0"
          :max="65535"
          size="small"
          controls-position="right"
          @update:model-value="(val: unknown) => set('port', val || '')"
        />
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldImage') }}</span>
        <el-input
          :model-value="text('image')"
          class="mono"
          :placeholder="t('pipelines.fieldDeployImagePlaceholder')"
          @update:model-value="(val: unknown) => setStr('image', val)"
        />
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldDeployCmd') }}</span>
        <el-input
          type="textarea"
          :rows="2"
          :model-value="text('deployCmd')"
          class="mono"
          :placeholder="t('pipelines.fieldDeployCmdPlaceholder')"
          @update:model-value="(val: unknown) => setStr('deployCmd', val)"
        />
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldRestartCmd') }}</span>
        <el-input
          :model-value="text('restartCmd')"
          class="mono"
          :placeholder="t('pipelines.fieldRestartCmdPlaceholder')"
          @update:model-value="(val: unknown) => setStr('restartCmd', val)"
        />
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldHealthCmd') }}</span>
        <el-input
          :model-value="text('healthCmd')"
          class="mono"
          :placeholder="t('pipelines.fieldHealthCmdPlaceholder')"
          @update:model-value="(val: unknown) => setStr('healthCmd', val)"
        />
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldHealthUrl') }}</span>
        <el-input
          :model-value="text('healthUrl')"
          class="mono"
          :placeholder="t('pipelines.fieldHealthUrlPlaceholder')"
          @update:model-value="(val: unknown) => setStr('healthUrl', val)"
        />
      </div>
    </template>

    <!-- deploy-docker：在纳管 Docker 主机上拉取镜像并重建容器 -->
    <template v-else-if="plugin === 'deploy-docker'">
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldDockerHost') }}</span>
        <el-select
          :model-value="text('dockerHostId')"
          filterable
          clearable
          class="w"
          :placeholder="t('pipelines.fieldDockerHostPlaceholder')"
          @update:model-value="(val: unknown) => setStr('dockerHostId', val)"
        >
          <el-option v-for="d in dockerHosts" :key="d.id" :label="d.name" :value="d.name">
            <span class="opt-main">{{ d.name }}</span>
            <span class="opt-sub">{{ d.ipAddress }}</span>
          </el-option>
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldDockerContainer') }}</span>
        <el-input
          :model-value="text('container')"
          class="mono"
          :placeholder="t('pipelines.fieldDockerContainerPlaceholder')"
          @update:model-value="(val: unknown) => setStr('container', val)"
        />
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldRegistry') }}</span>
        <el-select
          :model-value="text('registryId')"
          filterable
          clearable
          class="w"
          :placeholder="t('pipelines.fieldRegistryPlaceholder')"
          @update:model-value="(val: unknown) => setStr('registryId', val)"
        >
          <el-option v-for="r in registries" :key="r.id" :label="r.name" :value="r.name">
            <span class="opt-main">{{ r.name }}</span>
            <span class="opt-sub">{{ r.host }}</span>
          </el-option>
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldRestartPolicy') }}</span>
        <el-select
          :model-value="text('restartPolicy') || 'unless-stopped'"
          class="w"
          @update:model-value="(val: unknown) => setStr('restartPolicy', val)"
        >
          <el-option label="unless-stopped" value="unless-stopped" />
          <el-option label="always" value="always" />
          <el-option label="on-failure" value="on-failure" />
          <el-option label="no" value="no" />
        </el-select>
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldImage') }}</span>
        <el-input
          :model-value="text('image')"
          class="mono"
          :placeholder="t('pipelines.fieldDeployImagePlaceholder')"
          @update:model-value="(val: unknown) => setStr('image', val)"
        />
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldPorts') }}</span>
        <el-input
          :model-value="text('ports')"
          class="mono"
          :placeholder="t('pipelines.fieldPortsPlaceholder')"
          @update:model-value="(val: unknown) => setStr('ports', val)"
        />
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldNetwork') }}</span>
        <el-input
          :model-value="text('network')"
          class="mono"
          :placeholder="t('pipelines.fieldNetworkPlaceholder')"
          @update:model-value="(val: unknown) => setStr('network', val)"
        />
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldEnvVars') }}</span>
        <el-input
          :model-value="text('env')"
          class="mono"
          :placeholder="t('pipelines.fieldEnvVarsPlaceholder')"
          @update:model-value="(val: unknown) => setStr('env', val)"
        />
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldVolumes') }}</span>
        <el-input
          :model-value="text('volumes')"
          class="mono"
          :placeholder="t('pipelines.fieldVolumesPlaceholder')"
          @update:model-value="(val: unknown) => setStr('volumes', val)"
        />
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldHealthCmd') }}</span>
        <el-input
          :model-value="text('healthCmd')"
          class="mono"
          :placeholder="t('pipelines.fieldHealthCmdPlaceholder')"
          @update:model-value="(val: unknown) => setStr('healthCmd', val)"
        />
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldAutoRollback') }}</span>
        <el-checkbox
          :model-value="boolOf('autoRollback')"
          @update:model-value="(val: unknown) => set('autoRollback', val ? true : '')"
        >
          {{ t('pipelines.fieldAutoRollbackHint') }}
        </el-checkbox>
      </div>
    </template>

    <!-- notify：发送平台通知（邮件 / 飞书 / 企微 / Webhook） -->
    <template v-else-if="plugin === 'notify'">
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldNotifyTitle') }}</span>
        <el-input
          :model-value="text('title')"
          :placeholder="t('pipelines.fieldNotifyTitlePlaceholder')"
          @update:model-value="(val: unknown) => setStr('title', val)"
        />
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldNotifySeverity') }}</span>
        <el-select
          :model-value="text('severity') || 'info'"
          class="w"
          @update:model-value="(val: unknown) => setStr('severity', val)"
        >
          <el-option label="info" value="info" />
          <el-option label="warning" value="warning" />
          <el-option label="critical" value="critical" />
        </el-select>
      </div>
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldNotifyTarget') }}</span>
        <el-input
          :model-value="text('target')"
          :placeholder="t('pipelines.fieldNotifyTargetPlaceholder')"
          @update:model-value="(val: unknown) => setStr('target', val)"
        />
      </div>
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldMessage') }}</span>
        <el-input
          type="textarea"
          :rows="2"
          :model-value="text('message')"
          :placeholder="t('pipelines.fieldMessagePlaceholder')"
          @update:model-value="(val: unknown) => setStr('message', val)"
        />
      </div>
    </template>

    <!-- echo / wait / noop：内置演示步骤 -->
    <template v-else-if="plugin === 'echo'">
      <div class="field wide">
        <span class="field-label">{{ t('pipelines.fieldMessage') }}</span>
        <el-input
          :model-value="text('message')"
          :placeholder="t('pipelines.fieldMessagePlaceholder')"
          @update:model-value="(val: unknown) => setStr('message', val)"
        />
      </div>
    </template>
    <template v-else-if="plugin === 'wait'">
      <div class="field">
        <span class="field-label">{{ t('pipelines.fieldSeconds') }}</span>
        <el-input-number
          :model-value="numberOf('seconds', 1)"
          :min="0"
          :max="600"
          size="small"
          controls-position="right"
          @update:model-value="(val: unknown) => set('seconds', val)"
        />
      </div>
    </template>
    <template v-else-if="plugin === 'noop'">
      <div class="tiny muted">{{ t('pipelines.fieldNoInput') }}</div>
    </template>
  </div>
</template>

<style scoped>
.input-form {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(230px, 1fr));
  gap: 8px 12px;
  padding: 10px 12px;
  border: 1px solid var(--line);
  border-radius: 8px;
  background: var(--surface-2);
}

.field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.field.wide {
  grid-column: 1 / -1;
}

.field-label {
  font-size: 12px;
  color: var(--ink-3);
}

.field .w {
  width: 100%;
}

.field-tip {
  font-size: 11.5px;
  color: var(--ink-3);
}

.field-tip.warn {
  color: var(--warning, #b88230);
}

.opt-main {
  margin-right: 8px;
}

.opt-sub {
  font-size: 11.5px;
  color: var(--ink-3);
}
</style>

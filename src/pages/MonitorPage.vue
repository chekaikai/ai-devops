<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { ElMessage } from 'element-plus'
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { ApprovalList, BigScreen, Finding, MonitorPanel, MetricSeries, Release, Service } from '@/lib/types'
import MonitorPanelCard from '@/components/MonitorPanelCard.vue'
import { formatDateTime, formatTime } from '@/lib/format'

const { t } = useI18n()
const router = useRouter()
const autoRefresh = ref(true)
const fullscreen = ref(false)
const clock = ref(new Date())
const hostFilter = ref(localStorage.getItem('monitor.host') || '')

const { data: hostData } = useQuery({
  queryKey: ['monitor-hosts'],
  queryFn: () => request<{ items: string[] }>('/api/monitoring/hosts'),
})
const hosts = computed(() => hostData.value?.items ?? [])

const { data, isLoading, refetch, isFetching, dataUpdatedAt } = useQuery({
  queryKey: computed(() => ['big-screen', hostFilter.value]),
  queryFn: () => {
    const qs = hostFilter.value ? `?host=${encodeURIComponent(hostFilter.value)}` : ''
    return request<{ screen: BigScreen }>(`/api/monitoring/screen${qs}`)
  },
  refetchInterval: computed(() => (autoRefresh.value ? 15_000 : false)),
})

watch(hostFilter, (value) => {
  localStorage.setItem('monitor.host', value)
})

const screen = computed(() => data.value?.screen)
const updatedAt = computed(() => dataUpdatedAt.value ? formatTime(dataUpdatedAt.value) : '—')

let timer: number | undefined
onMounted(() => {
  timer = window.setInterval(() => { clock.value = new Date() }, 1000)
  document.addEventListener('fullscreenchange', onFsChange)
})
onBeforeUnmount(() => {
  if (timer) window.clearInterval(timer)
  document.removeEventListener('fullscreenchange', onFsChange)
})

function onFsChange() { fullscreen.value = Boolean(document.fullscreenElement) }

async function toggleFullscreen() {
  try {
    if (document.fullscreenElement) await document.exitFullscreen()
    else await document.documentElement.requestFullscreen()
  } catch {
    ElMessage.warning(t('monitor.fullscreenUnsupported'))
  }
}

const kpis = computed(() => {
  const k = screen.value?.kpi
  return [
    { label: t('monitor.kpiHosts'), value: k?.hosts ?? 0, sub: t('monitor.kpiHostsSub', { n: k?.onlineHosts ?? 0 }), tone: 'blue' },
    { label: t('monitor.kpiServices'), value: k?.services ?? 0, sub: t('monitor.kpiServicesSub'), tone: 'cyan' },
    { label: t('monitor.kpiClusters'), value: k?.clusters ?? 0, sub: t('monitor.kpiClustersSub', { n: k?.datasources ?? 0 }), tone: 'purple' },
    { label: t('monitor.kpiReleasing'), value: k?.runningRelease ?? 0, sub: t('monitor.kpiReleasingSub', { n: k?.pendingApprove ?? 0 }), tone: 'green' },
    { label: t('monitor.kpiFailed'), value: k?.failedRelease ?? 0, sub: t('monitor.kpiFailedSub'), tone: 'orange' },
    { label: t('monitor.kpiFindings'), value: k?.openFindings ?? 0, sub: t('monitor.kpiFindingsSub'), tone: 'red' },
  ]
})

function sparkline(series?: MetricSeries[]) {
  const points = series?.[0]?.points ?? []
  if (points.length < 2) return ''
  const values = points.map((p) => p.value)
  const min = Math.min(...values)
  const max = Math.max(...values)
  const span = max - min || 1
  const width = 240
  const height = 56
  return values.map((v, i) => {
    const x = (i / (values.length - 1)) * width
    const y = height - ((v - min) / span) * (height - 8) - 4
    return `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${y.toFixed(1)}`
  }).join(' ')
}

function levelClass(panel: MonitorPanel) {
  if (panel.error) return 'unknown'
  return panel.level ?? 'normal'
}

function hostTone(value: number) {
  return value >= 90 ? 'crit' : value >= 75 ? 'warn' : 'ok'
}

// ── 组件健康度 ──────────────────────────────────────────────
const healths = computed(() => screen.value?.health ?? [])

/** 健康度状态色：score 越低越危险；total 为 0 表示「未配置」。 */
function healthTone(h: { total: number; score: number; critical: number; warning: number }) {
  if (h.total === 0) return 'idle'
  if (h.critical > 0) return 'crit'
  if (h.warning > 0) return 'warn'
  if (h.score < 100) return 'warn'
  return 'ok'
}

function themeColor(name: string, fallback: string) {
  const value = getComputedStyle(document.documentElement).getPropertyValue(name).trim()
  return value || fallback
}

function healthBarColor(h: { total: number; score: number; critical: number; warning: number }) {
  const tone = healthTone(h)
  if (tone === 'crit') return themeColor('--danger', '#dc2626')
  if (tone === 'warn') return themeColor('--warn', '#d97706')
  if (tone === 'idle') return themeColor('--dot-idle', '#b7c0cd')
  return themeColor('--ok', '#16a34a')
}

/** 是否未配置：总数为 0。 */
function healthEmpty(h: { total: number }) {
  return h.total === 0
}

/** 健康度详情文案，如「健康 1 · 异常 0」。 */
function healthDetail(h: { healthy: number; warning: number; critical: number; unknown: number }) {
  const parts: string[] = []
  if (h.healthy) parts.push(`${t('monitor.healthy')} ${h.healthy}`)
  if (h.warning) parts.push(`${t('monitor.warning')} ${h.warning}`)
  if (h.critical) parts.push(`${t('monitor.critical')} ${h.critical}`)
  if (h.unknown) parts.push(`${t('monitor.unknown')} ${h.unknown}`)
  return parts.join(' · ')
}

// ── 业务观测区：服务健康度 / SLA / 业务墙（来自服务目录与发布记录） ──
const { data: servicesData } = useQuery({
  queryKey: ['ops-biz-services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
  refetchInterval: computed(() => (autoRefresh.value ? 30_000 : false)),
})
const { data: releaseData } = useQuery({
  queryKey: ['ops-biz-releases'],
  queryFn: () => request<{ items: Release[] }>('/api/releases?limit=200'),
  refetchInterval: computed(() => (autoRefresh.value ? 15_000 : false)),
})
const { data: approvalData } = useQuery({
  queryKey: ['ops-biz-approvals'],
  queryFn: () => request<ApprovalList>('/api/approvals?status=pending'),
  refetchInterval: computed(() => (autoRefresh.value ? 15_000 : false)),
})
const services = computed(() => servicesData.value?.items ?? [])
const releases = computed(() => releaseData.value?.items ?? [])
const approvals = computed(() => approvalData.value?.items ?? [])

interface BizStat {
  service: Service
  total: number
  success: number
  failed: number
  health: number | null
  sla: number | null
  grade: string
  alerts: number
  resources: number
  p95: number
  last: Release | null
  status: 'healthy' | 'warning' | 'critical' | 'idle'
}

function withinDays(iso: string, days: number) {
  return Date.now() - new Date(iso).getTime() <= days * 86400_000
}

function percentile(values: number[], p: number) {
  if (!values.length) return 0
  const sorted = [...values].sort((a, b) => a - b)
  return Math.round(sorted[Math.min(sorted.length - 1, Math.floor(sorted.length * p))])
}

function bizStatusText(status: string) {
  return t(`observability.status.${status}`)
}

function bizStatusTone(status: string) {
  if (status === 'success') return 'ok'
  if (status === 'failed') return 'crit'
  if (status === 'deploying' || status === 'approved') return 'run'
  if (status === 'pending_approval') return 'warn'
  return 'idle'
}

function bizHealthColor(stat: BizStat) {
  if (stat.status === 'critical') return themeColor('--danger', '#dc2626')
  if (stat.status === 'warning') return themeColor('--warn', '#d97706')
  if (stat.status === 'idle') return themeColor('--dot-idle', '#b7c0cd')
  return themeColor('--ok', '#16a34a')
}

function bizRingDash(stat: BizStat) {
  const r = 22
  const c = 2 * Math.PI * r
  const pct = (stat.health ?? 0) / 100
  return { r, c, dash: `${c * pct} ${c * (1 - pct)}` }
}

function bizFmtTime(iso?: string | null) {
  if (!iso) return '—'
  return formatDateTime(iso, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}

function openReleases(stat: BizStat) {
  void router.push({ path: '/releases', query: { serviceId: stat.service.id } })
}

const bizStats = computed<BizStat[]>(() => services.value.map((service) => {
  const list = releases.value.filter((r) => r.serviceId === service.id)
  const success = list.filter((r) => r.status === 'success').length
  const failed = list.filter((r) => r.status === 'failed').length
  const done = success + failed
  const health = done ? Math.round((success / done) * 100) : null
  const alerts = list.filter((r) => r.status === 'failed' && withinDays(r.createdAt, 7)).length
    + approvals.value.filter((a) => a.serviceKey === service.key).length
  const durations = list
    .filter((r) => r.startedAt && r.finishedAt && r.status === 'success')
    .map((r) => (new Date(r.finishedAt as string).getTime() - new Date(r.startedAt as string).getTime()) / 1000)
  const last = list[0] ?? null
  const grade = health == null ? '—' : health >= 95 ? 'A' : health >= 85 ? 'B' : health >= 70 ? 'C' : 'D'
  const status: BizStat['status'] = health == null
    ? 'idle'
    : last?.status === 'failed' || health < 70
      ? 'critical'
      : health < 85 || alerts > 0
        ? 'warning'
        : 'healthy'
  return {
    service,
    total: list.length,
    success,
    failed,
    health,
    sla: health,
    grade,
    alerts,
    resources: service.targets?.length ?? 0,
    p95: percentile(durations, 0.95),
    last,
    status,
  }
}).sort((a, b) => (a.health ?? -1) - (b.health ?? -1)))

const bizSelectedId = ref('')
const bizSelected = computed(() => bizStats.value.find((s) => s.service.id === bizSelectedId.value) ?? bizStats.value[0] ?? null)

const bizKpi = computed(() => {
  const monitored = bizStats.value.filter((s) => s.health != null)
  const avg = monitored.length
    ? Math.round(monitored.reduce((sum, s) => sum + (s.health ?? 0), 0) / monitored.length)
    : 0
  const total = bizStats.value.reduce((n, s) => n + s.success + s.failed, 0)
  const success = bizStats.value.reduce((n, s) => n + s.success, 0)
  const alerts = bizStats.value.reduce((n, s) => n + s.alerts, 0)
  const faultSeconds = releases.value
    .filter((r) => r.status === 'failed' && withinDays(r.createdAt, 30) && r.startedAt && r.finishedAt)
    .reduce((sum, r) => sum + (new Date(r.finishedAt as string).getTime() - new Date(r.startedAt as string).getTime()) / 60000, 0)
  return [
    { key: 'biz', label: t('observability.businessSystems'), value: services.value.length, sub: t('observability.bizSub'), tone: 'cyan' },
    { key: 'health', label: t('observability.avgHealth'), value: monitored.length ? `${avg}%` : '—', sub: t('observability.healthSub', { n: monitored.length }), tone: 'green' },
    { key: 'sla', label: t('observability.annualSla'), value: total ? `${Math.round((success / total) * 100)}%` : '—', sub: t('observability.slaSub', { n: total }), tone: 'blue' },
    { key: 'alerts', label: t('observability.alertCount'), value: alerts, sub: t('observability.alertSub'), tone: 'amber' },
    { key: 'fault', label: t('observability.faultTime'), value: `${Math.round(faultSeconds)}m`, sub: t('observability.faultSub'), tone: 'red' },
    { key: 'resources', label: t('observability.resourceCount'), value: bizStats.value.reduce((n, s) => n + s.resources, 0), sub: t('observability.resourceSub'), tone: 'purple' },
  ]
})

const bizRecentAlerts = computed(() => {
  const failed = releases.value
    .filter((r) => r.status === 'failed')
    .slice(0, 5)
    .map((r) => ({ key: r.id, name: r.serviceName, text: `${r.version} ${bizStatusText('failed')}`, time: r.createdAt }))
  const pending = approvals.value.slice(0, 3).map((a) => ({ key: a.id, name: a.serviceName, text: `${a.version} ${bizStatusText('pending_approval')}`, time: a.createdAt }))
  return [...failed, ...pending].slice(0, 6)
})

const bizTicker = computed(() => {
  const items = releases.value.slice(0, 4).map((r) => `${r.serviceName} ${r.version} ${bizStatusText(r.status)}`)
  if (approvals.value.length) items.push(`${approvals.value.length} ${t('observability.pendingTicker')}`)
  return items.length ? items : [t('observability.allClear')]
})

// ── 实时告警与 AIOps 根因分析流 ────────────────────────────
const { data: findingsData } = useQuery({
  queryKey: ['monitor-findings'],
  queryFn: () => request<{ items: Finding[] }>('/api/aiops/findings?status=open&limit=8'),
  refetchInterval: computed(() => (autoRefresh.value ? 30_000 : false)),
})
const findings = computed(() => findingsData.value?.items ?? [])
const expandedFindingId = ref('')
const expandedFinding = computed(() => findings.value.find((f) => f.id === expandedFindingId.value) ?? null)

function toggleFinding(f: Finding) {
  expandedFindingId.value = expandedFindingId.value === f.id ? '' : f.id
}

function severityLevel(severity: Finding['severity']) {
  return severity === 'critical' ? 'P1' : 'P2'
}

function findingTime(iso: string) {
  return formatDateTime(iso, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}

// ── 集群资源水位：聚合主机 CPU / 内存 / 磁盘 ───────────────
const clusterWaterLevel = computed(() => {
  const list = (screen.value?.hosts ?? []).filter((h) => h.hasData)
  const avg = (pick: (h: { cpuPct: number; memPct: number; diskPct: number }) => number) =>
    list.length ? Math.round((list.reduce((sum, h) => sum + pick(h), 0) / list.length) * 10) / 10 : null
  return {
    cpu: avg((h) => h.cpuPct),
    mem: avg((h) => h.memPct),
    disk: avg((h) => h.diskPct),
    hostCount: list.length,
  }
})

const infraCards = computed(() => healths.value.slice(0, 4).map((h) => {
  const tone = healthTone(h)
  return {
    key: h.key,
    label: h.label,
    sub: healthEmpty(h) ? t('monitor.wlNotConfigured') : `${h.score}% · ${healthDetail(h)}`,
    tone,
    tag: healthEmpty(h)
      ? t('monitor.wlIdle')
      : tone === 'crit'
        ? t('monitor.critical')
        : tone === 'warn'
          ? t('monitor.warning')
          : t('monitor.wlHealthy'),
  }
}))

const infraHealthyCount = computed(() => infraCards.value.filter((c) => c.tone === 'ok' || c.tone === 'idle').length)

// ── 近 24 小时部署频率与异常事件趋势（每 2 小时窗口） ───────
const deployBuckets = computed(() => {
  const now = Date.now()
  const windowMs = 2 * 3600_000
  const start = now - 24 * 3600_000
  const buckets = Array.from({ length: 12 }, (_, i) => {
    const from = start + i * windowMs
    const to = from + windowMs
    const inBucket = releases.value.filter((r) => {
      const ts = new Date(r.createdAt).getTime()
      return ts >= from && ts < to
    })
    const failed = inBucket.filter((r) => r.status === 'failed').length
    return {
      from,
      label: `${new Date(from).getHours().toString().padStart(2, '0')}:00`,
      count: inBucket.length,
      failed,
    }
  })
  const last24 = releases.value.filter((r) => new Date(r.createdAt).getTime() >= start)
  const done = last24.filter((r) => r.status === 'success' || r.status === 'failed')
  const failed = done.filter((r) => r.status === 'failed').length
  const durations = last24
    .filter((r) => r.startedAt && r.finishedAt && r.status === 'success')
    .map((r) => (new Date(r.finishedAt as string).getTime() - new Date(r.startedAt as string).getTime()) / 60000)
  const maxCount = Math.max(1, ...buckets.map((b) => b.count))
  return {
    buckets,
    maxCount,
    total: last24.length,
    cfr: done.length ? Math.round((failed / done.length) * 1000) / 10 : null,
    leadTime: durations.length ? Math.round(durations.reduce((s, v) => s + v, 0) / durations.length) : null,
  }
})

const trendBarMax = computed(() => Math.max(1, ...deployBuckets.value.buckets.map((b) => b.count)))
const trendLinePoints = computed(() => {
  const buckets = deployBuckets.value.buckets
  const max = Math.max(1, ...buckets.map((b) => b.failed))
  const width = 100
  const height = 100
  return buckets.map((b, i) => {
    const x = buckets.length > 1 ? (i / (buckets.length - 1)) * width : 0
    const y = height - (b.failed / max) * (height - 12) - 6
    return `${x.toFixed(2)},${y.toFixed(2)}`
  }).join(' ')
})
</script>

<template>
  <div class="screen" v-loading="isLoading">
    <header class="screen-head">
      <div class="head-left">
        <div class="head-logo">DV</div>
        <div>
          <h1>{{ t('monitor.title') }}</h1>
          <p>{{ t('monitor.desc') }}</p>
        </div>
      </div>
      <div class="head-right">
        <span class="clock">{{ formatTime(clock) }}</span>
        <span class="sep">|</span>
        <span class="tiny">{{ t('monitor.updatedAt') }} {{ updatedAt }}</span>
        <el-switch v-model="autoRefresh" size="small" :active-text="t('monitor.autoRefresh')" />
        <el-button size="small" :loading="isFetching" @click="refetch()"><el-icon><Refresh /></el-icon></el-button>
        <el-button size="small" @click="toggleFullscreen"><el-icon><FullScreen /></el-icon>{{ fullscreen ? t('monitor.exitFullscreen') : t('monitor.fullscreen') }}</el-button>
        <el-button size="small" @click="router.push('/monitor-config')"><el-icon><Setting /></el-icon>{{ t('monitor.configure') }}</el-button>
      </div>
    </header>

    <section class="kpi-row">
      <div v-for="k in kpis" :key="k.label" class="kpi" :class="k.tone">
        <div class="kpi-label">{{ k.label }}</div>
        <div class="kpi-value">{{ k.value }}</div>
        <div class="kpi-sub">{{ k.sub }}</div>
      </div>
    </section>

    <section class="health-section">
      <div class="section-title">
        <span>{{ t('monitor.health') }}</span>
        <span class="tiny">{{ t('monitor.healthDesc') }}</span>
      </div>
      <div class="health-grid">
        <div v-for="h in healths" :key="h.key" class="health-card" :class="healthTone(h)">
          <div class="health-head">
            <span class="health-label">{{ h.label }}</span>
            <span v-if="!healthEmpty(h)" class="health-score" :style="{ color: healthBarColor(h) }">{{ h.score }}%</span>
            <span v-else class="health-score idle">—</span>
          </div>
          <div class="health-bar">
            <div
              class="health-bar-fill"
              :class="{ idle: healthEmpty(h) }"
              :style="healthEmpty(h) ? {} : { width: h.score + '%', background: healthBarColor(h) }"
            ></div>
          </div>
          <div class="health-detail">
            <template v-if="healthEmpty(h)">{{ t('monitor.notConfigured') }}</template>
            <template v-else>{{ healthDetail(h) }}</template>
          </div>
        </div>
      </div>
    </section>

    <section class="panel-section">
      <div class="section-title">
        <span>{{ t('monitor.customPanels') }}</span>
        <span class="tiny">{{ t('monitor.panelsCount', { n: screen?.panels.length ?? 0 }) }} · {{ t('monitor.datasourceCount', { n: screen?.datasources.length ?? 0 }) }}</span>
        <el-link type="primary" :underline="false" class="tiny" @click="router.push('/monitor-config')">{{ t('monitor.addEdit') }}</el-link>
        <el-select v-model="hostFilter" size="small" class="panel-host-select" :placeholder="t('monitor.hostAll')">
          <el-option :label="t('monitor.hostAll')" value="" />
          <el-option v-for="h in hosts" :key="h" :label="h" :value="h" />
        </el-select>
      </div>

      <div v-if="!screen?.panels.length" class="empty-state">
        <el-icon :size="34"><TrendCharts /></el-icon>
        <p>{{ t('monitor.emptyPanels') }}</p>
        <span>{{ t('monitor.emptyPanelsHint') }}</span>
        <el-button type="primary" size="small" @click="router.push('/monitor-config')">{{ t('monitor.goConfig') }}</el-button>
      </div>

      <div v-else class="panel-grid">
        <MonitorPanelCard v-for="p in screen.panels" :key="p.id" :panel="p" />
      </div>
    </section>

    <!-- 集群资源水位 + 实时告警与 AIOps 根因分析流 -->
    <section class="ops-grid">
      <div class="ops-card water-card">
        <div class="ops-card-head">
          <span class="ops-card-title">{{ t('monitor.wlTitle') }}</span>
          <span class="ops-card-badge">{{ t('monitor.wlCluster', { n: clusterWaterLevel.hostCount }) }}</span>
        </div>
        <div class="wl-bars">
          <div v-for="bar in [
            { key: 'cpu', label: t('monitor.wlCpu'), pct: clusterWaterLevel.cpu, tone: 'blue' },
            { key: 'mem', label: t('monitor.wlMem'), pct: clusterWaterLevel.mem, tone: 'amber' },
            { key: 'disk', label: t('monitor.wlDisk'), pct: clusterWaterLevel.disk, tone: 'green' },
          ]" :key="bar.key" class="wl-bar-row">
            <div class="wl-bar-top">
              <span class="wl-bar-label"><i class="wl-dot" :class="bar.tone"></i>{{ bar.label }}</span>
              <span class="wl-bar-value">{{ bar.pct == null ? '—' : `${bar.pct}%` }}</span>
            </div>
            <div class="wl-track">
              <div v-if="bar.pct != null" class="wl-fill" :class="bar.tone" :style="{ width: `${Math.min(100, bar.pct)}%` }"></div>
            </div>
          </div>
        </div>
        <div class="wl-infra">
          <div class="wl-infra-head">
            <span>{{ t('monitor.wlInfra') }}</span>
            <span class="wl-infra-ok">{{ t('monitor.wlInfraOk', { n: infraHealthyCount }) }} / {{ infraCards.length }}</span>
          </div>
          <div class="wl-infra-grid">
            <div v-for="c in infraCards" :key="c.key" class="wl-infra-card">
              <span class="wl-infra-dot" :class="c.tone"></span>
              <div class="wl-infra-info">
                <span class="wl-infra-name">{{ c.label }}</span>
                <span class="wl-infra-sub">{{ c.sub }}</span>
              </div>
              <span class="wl-infra-tag" :class="c.tone">{{ c.tag }}</span>
            </div>
            <div v-if="!infraCards.length" class="tiny muted wl-infra-empty">{{ t('common.empty') }}</div>
          </div>
        </div>
      </div>

      <div class="ops-card alert-card">
        <div class="ops-card-head">
          <span class="ops-card-title">{{ t('monitor.alertTitle') }}</span>
          <span class="ops-card-badge warn">{{ findings.length }}</span>
        </div>
        <p class="ops-card-sub">{{ t('monitor.alertHint') }}</p>
        <div class="alert-list">
          <div
            v-for="f in findings"
            :key="f.id"
            class="alert-item"
            :class="{ open: expandedFinding?.id === f.id }"
          >
            <button type="button" class="alert-main" @click="toggleFinding(f)">
              <span class="alert-level" :class="f.severity">{{ severityLevel(f.severity) }}</span>
              <span class="alert-body">
                <span class="alert-title">{{ f.title }}</span>
                <span class="alert-meta">{{ f.target }} · {{ f.category }} · {{ findingTime(f.detectedAt) }}</span>
              </span>
              <el-icon class="alert-arrow" :class="{ open: expandedFinding?.id === f.id }"><ArrowDown /></el-icon>
            </button>
            <div v-if="expandedFinding?.id === f.id" class="alert-detail">
              <p class="alert-analysis"><b>AI</b>{{ f.analysis || t('monitor.alertNoAnalysis') }}</p>
              <p v-if="f.suggestion" class="alert-suggestion"><b>{{ t('monitor.alertSuggestion') }}</b>{{ f.suggestion }}</p>
            </div>
          </div>
          <div v-if="!findings.length" class="tiny muted alert-empty">{{ t('monitor.alertEmpty') }}</div>
        </div>
      </div>
    </section>

    <!-- 近 24 小时部署频率与异常事件趋势 -->
    <section class="ops-card trend-card">
      <div class="ops-card-head">
        <span class="ops-card-title">{{ t('monitor.trendTitle') }}</span>
        <span class="ops-card-sub-inline">{{ t('monitor.trendHint') }}</span>
        <div class="trend-legend">
          <span class="lg-bar"></span>{{ t('monitor.trendLegendDeploy') }}
          <span class="lg-dot"></span>{{ t('monitor.trendLegendAlert') }}
        </div>
      </div>
      <div class="trend-chart">
        <div class="trend-grid-lines">
          <span v-for="i in 4" :key="i"></span>
        </div>
        <div class="trend-bars">
          <div v-for="b in deployBuckets.buckets" :key="b.from" class="trend-col" :title="`${b.label} · ${t('monitor.trendLegendDeploy')} ${b.count} · ${t('monitor.trendLegendAlert')} ${b.failed}`">
            <div class="trend-bar" :style="{ height: `${(b.count / trendBarMax) * 100}%` }"></div>
            <svg class="trend-line" viewBox="0 0 100 100" preserveAspectRatio="none">
              <polyline :points="trendLinePoints" fill="none" stroke="var(--warn)" stroke-width="2" vector-effect="non-scaling-stroke" />
            </svg>
          </div>
        </div>
        <div class="trend-x">
          <span v-for="b in deployBuckets.buckets" :key="b.from">{{ b.label }}</span>
        </div>
      </div>
      <div class="trend-stats">
        <div class="trend-stat">
          <span class="trend-stat-value">{{ deployBuckets.total }}</span>
          <span class="trend-stat-label">{{ t('monitor.trendTotal') }}</span>
        </div>
        <div class="trend-stat">
          <span class="trend-stat-value">{{ deployBuckets.cfr == null ? '—' : `${deployBuckets.cfr}%` }}</span>
          <span class="trend-stat-label">{{ t('monitor.trendCfr') }}</span>
        </div>
        <div class="trend-stat">
          <span class="trend-stat-value">{{ deployBuckets.leadTime == null ? '—' : `${deployBuckets.leadTime}m` }}</span>
          <span class="trend-stat-label">{{ t('monitor.trendLead') }}</span>
        </div>
      </div>
    </section>

    <section class="bottom-grid">
      <div class="host-panel">
        <div class="section-title"><span>{{ t('monitor.hostWatermark') }}</span><span class="tiny">{{ t('monitor.hostWatermarkSub') }}</span></div>
        <div class="host-head"><span>{{ t('monitor.colHost') }}</span><span>{{ t('monitor.colEnv') }}</span><span>{{ t('monitor.colCpu') }}</span><span>{{ t('monitor.colMemory') }}</span><span>{{ t('monitor.colDisk') }}</span></div>
        <div class="host-scroll">
          <div v-for="h in screen?.hosts ?? []" :key="h.name" class="host-row">
            <span class="host-name">
              <i :class="h.status === 'online' ? 'dot-ok' : 'dot-bad'"></i>{{ h.name }}
              <small class="mono">{{ h.ip }}</small>
            </span>
            <span><el-tag size="small" effect="plain">{{ h.env }}</el-tag></span>
            <span v-if="h.hasData" :class="hostTone(h.cpuPct)">{{ h.cpuPct.toFixed(1) }}%</span>
            <span v-if="h.hasData" :class="hostTone(h.memPct)">{{ h.memPct.toFixed(1) }}%</span>
            <span v-if="h.hasData" :class="hostTone(h.diskPct)">{{ h.diskPct.toFixed(1) }}%</span>
            <span v-if="!h.hasData" class="muted" style="grid-column: span 3">{{ t('monitor.notCollected') }}</span>
          </div>
          <div v-if="!screen?.hosts.length" class="empty tiny">{{ t('monitor.noHosts') }}</div>
        </div>
      </div>

      <div class="ds-panel">
        <div class="section-title"><span>{{ t('monitor.datasourceStatus') }}</span></div>
        <div v-for="d in screen?.datasources ?? []" :key="d.id" class="ds-row">
          <span class="ds-dot" :class="d.lastStatus === 'ok' ? 'ok' : d.lastStatus === 'failed' ? 'bad' : 'idle'"></span>
          <span class="ds-name">{{ d.name }}<small class="mono">{{ d.baseUrl }}</small></span>
          <el-tag size="small" effect="plain" :type="d.lastStatus === 'ok' ? 'success' : d.lastStatus === 'failed' ? 'danger' : 'info'">{{ d.lastStatus }}</el-tag>
        </div>
        <div v-if="!screen?.datasources.length" class="tiny muted">{{ t('monitor.noDatasource') }}</div>
      </div>
    </section>

    <!-- 业务观测分区 -->
    <section class="biz-divider">
      <span class="biz-divider-mark">B</span>
      <span class="biz-divider-title">{{ t('observability.businessTitle') }}</span>
      <span class="biz-divider-sub">{{ t('observability.businessSubtitle') }}</span>
    </section>

    <section class="biz-kpis">
      <div v-for="k in bizKpi" :key="k.key" class="biz-kpi" :class="k.tone">
        <span class="biz-kpi-label">{{ k.label }}</span>
        <strong class="biz-kpi-value">{{ k.value }}</strong>
        <span class="biz-kpi-sub">{{ k.sub }}</span>
      </div>
    </section>

    <section class="biz-layout">
      <aside class="biz-panel biz-list">
        <h3>{{ t('observability.businessList') }} <b class="biz-count">{{ bizStats.length }}</b></h3>
        <div class="biz-scroll">
          <button
            v-for="stat in bizStats"
            :key="stat.service.id"
            type="button"
            class="biz-item"
            :class="{ active: bizSelected?.service.id === stat.service.id }"
            @click="bizSelectedId = stat.service.id"
          >
            <span class="biz-dot" :class="stat.status"></span>
            <span class="biz-name">{{ stat.service.name }}</span>
            <span class="biz-grade" :class="`g${stat.grade}`">{{ stat.grade }}</span>
            <span v-if="stat.alerts" class="biz-alert">{{ stat.alerts }}</span>
          </button>
          <div v-if="!bizStats.length" class="biz-empty">{{ t('observability.noBusiness') }}</div>
        </div>
      </aside>

      <main class="biz-panel biz-wall">
        <h3>{{ t('observability.wall') }} <span class="biz-hint">{{ t('observability.wallHint') }}</span></h3>
        <div class="biz-wall-grid">
          <button
            v-for="stat in bizStats"
            :key="stat.service.id"
            type="button"
            class="biz-card"
            :class="stat.status"
            @click="bizSelectedId = stat.service.id"
          >
            <div class="biz-card-top">
              <span class="biz-card-name">{{ stat.service.name }}</span>
              <span class="biz-card-grade" :class="`g${stat.grade}`">{{ stat.grade }}</span>
            </div>
            <div class="biz-card-body">
              <svg class="biz-ring" viewBox="0 0 56 56">
                <circle cx="28" cy="28" :r="bizRingDash(stat).r" fill="none" stroke="var(--line)" stroke-width="6" />
                <circle
                  cx="28" cy="28" :r="bizRingDash(stat).r" fill="none"
                  :stroke="bizHealthColor(stat)" stroke-width="6" stroke-linecap="round"
                  :stroke-dasharray="bizRingDash(stat).dash" transform="rotate(-90 28 28)"
                />
                <text x="28" y="30" text-anchor="middle" class="biz-ring-text">{{ stat.health ?? '—' }}</text>
              </svg>
              <div class="biz-card-metrics">
                <div><span>{{ t('observability.sla') }}</span><strong>{{ stat.sla == null ? '—' : `${stat.sla}%` }}</strong></div>
                <div><span>{{ t('observability.alerts') }}</span><strong :class="{ danger: stat.alerts }">{{ stat.alerts }}</strong></div>
                <div><span>{{ t('observability.resources') }}</span><strong>{{ stat.resources }}</strong></div>
              </div>
            </div>
            <div class="biz-card-envs">
              <span v-for="target in stat.service.targets" :key="target.env" class="biz-env-tag">{{ target.env }}</span>
              <span v-if="!stat.service.targets?.length" class="biz-env-tag muted">{{ t('observability.unmonitored') }}</span>
            </div>
            <div class="biz-card-foot">
              <span class="biz-status" :class="bizStatusTone(stat.last?.status ?? 'pending_approval')">
                {{ stat.last ? bizStatusText(stat.last.status) : t('observability.unmonitored') }}
              </span>
              <span class="biz-last-time">{{ bizFmtTime(stat.last?.createdAt) }}</span>
            </div>
          </button>
          <div v-if="!bizStats.length" class="biz-empty">{{ t('observability.noBusiness') }}</div>
        </div>
      </main>

      <aside class="biz-panel biz-detail">
        <h3>{{ t('observability.details') }}</h3>
        <template v-if="bizSelected">
          <div class="biz-detail-head">
            <div>
              <strong>{{ bizSelected.service.name }}</strong>
              <span class="biz-owner">{{ bizSelected.service.owner || '—' }}</span>
            </div>
            <span class="biz-card-grade" :class="`g${bizSelected.grade}`">{{ bizSelected.grade }}</span>
          </div>
          <div class="biz-detail-score">
            <span class="biz-score" :style="{ color: bizHealthColor(bizSelected) }">{{ bizSelected.health ?? '—' }}</span>
            <span class="biz-score-unit">/ 100</span>
            <span class="biz-detail-status" :class="bizSelected.status">{{ t(`observability.bizStatus.${bizSelected.status}`) }}</span>
          </div>
          <div class="biz-detail-kv">
            <div><span>{{ t('observability.totalReleases') }}</span><b>{{ bizSelected.total }}</b></div>
            <div><span>{{ t('observability.successCount') }}</span><b class="ok">{{ bizSelected.success }}</b></div>
            <div><span>{{ t('observability.failCount') }}</span><b class="crit">{{ bizSelected.failed }}</b></div>
            <div><span>{{ t('observability.p95') }}</span><b>{{ bizSelected.p95 ? `${bizSelected.p95}s` : '—' }}</b></div>
          </div>
          <div class="biz-detail-sub">{{ t('observability.recent') }}</div>
          <div class="biz-detail-list">
            <div v-for="r in releases.filter((x) => x.serviceId === bizSelected.service.id).slice(0, 5)" :key="r.id" class="biz-detail-row">
              <span class="biz-status" :class="bizStatusTone(r.status)">{{ bizStatusText(r.status) }}</span>
              <span class="mono">{{ r.version }}</span>
              <span class="biz-env">{{ r.env }}</span>
            </div>
            <div v-if="bizSelected.total === 0" class="biz-empty">{{ t('observability.noReleases') }}</div>
          </div>
          <button type="button" class="biz-detail-link" @click="openReleases(bizSelected)">{{ t('observability.viewReleases') }}</button>
        </template>
        <div v-else class="biz-empty">{{ t('observability.selectHint') }}</div>
      </aside>
    </section>

    <div class="biz-ticker">
      <span class="biz-ticker-label">{{ t('observability.live') }}</span>
      <div class="biz-ticker-track">
        <span v-for="(item, i) in bizTicker" :key="i" class="biz-ticker-item">{{ item }}</span>
      </div>
      <span v-if="bizRecentAlerts.length" class="biz-ticker-alert">{{ bizRecentAlerts.length }} {{ t('observability.alerts') }}</span>
    </div>
  </div>
</template>

<style scoped>
.screen {
  /* 跟随平台主题：浅色主题浅底、深色主题深底，强调色跟随侧边栏皮肤。 */
  --mon-accent: var(--skin-accent, var(--brand));
  --mon-panel: var(--surface);
  --mon-panel-2: var(--surface-2);
  --mon-line: var(--line);
  min-height: 100vh;
  background:
    radial-gradient(1100px 480px at 50% -12%, var(--skin-accent-soft, var(--brand-soft)), transparent 66%),
    var(--bg);
  color: var(--ink);
  padding: 18px 22px 26px;
  box-sizing: border-box;
}
.screen-head { display: flex; justify-content: space-between; align-items: center; gap: 16px; margin-bottom: 18px; }
.head-left { display: flex; align-items: center; gap: 12px; }
.head-logo { width: 34px; height: 34px; border-radius: 9px; background: linear-gradient(135deg, #2f6fed, var(--mon-accent)); display: flex; align-items: center; justify-content: center; font-weight: 700; font-size: 12px; color: #fff; }
.screen-head h1 { font-size: 17px; margin: 0; font-weight: 650; letter-spacing: 0.02em; }
.screen-head p { margin: 2px 0 0; font-size: 11px; color: var(--ink-3); }
.head-right { display: flex; align-items: center; gap: 10px; font-size: 12px; color: var(--ink-3); }
.clock { font-variant-numeric: tabular-nums; font-size: 15px; color: var(--ink); font-weight: 600; }
.sep { color: var(--line); }
.head-right :deep(.el-switch__label) { color: var(--ink-3); }
.head-right :deep(.el-button) { background: var(--surface-2); border-color: var(--mon-line); color: var(--ink); }

.kpi-row { display: grid; grid-template-columns: repeat(6, 1fr); gap: 12px; margin-bottom: 18px; }
@media (max-width: 1200px) { .kpi-row { grid-template-columns: repeat(3, 1fr); } }
.kpi { border: 1px solid var(--mon-line); border-radius: 10px; padding: 12px 14px; background: linear-gradient(140deg, var(--mon-panel), var(--mon-panel-2)); position: relative; overflow: hidden; }
.kpi::after { content: ''; position: absolute; left: 0; top: 0; bottom: 0; width: 3px; background: var(--accent, var(--mon-accent)); }
.kpi.blue { --accent: var(--mon-accent); } .kpi.cyan { --accent: var(--mon-accent); } .kpi.purple { --accent: #9b7bff; }
.kpi.green { --accent: var(--ok); } .kpi.orange { --accent: var(--warn); } .kpi.red { --accent: var(--danger); }
.kpi-label { font-size: 11px; color: var(--ink-3); }
.kpi-value { font-size: 26px; font-weight: 650; line-height: 1.25; font-variant-numeric: tabular-nums; }
.kpi-sub { font-size: 10px; color: var(--ink-3); }

.health-section { margin-bottom: 16px; }
.health-grid { display: grid; grid-template-columns: repeat(5, 1fr); gap: 12px; }
@media (max-width: 1200px) { .health-grid { grid-template-columns: repeat(3, 1fr); } }
@media (max-width: 760px) { .health-grid { grid-template-columns: repeat(2, 1fr); } }
.health-card {
  border: 1px solid var(--mon-line);
  border-radius: 10px;
  padding: 12px 14px;
  background: linear-gradient(140deg, var(--mon-panel), var(--mon-panel-2));
  position: relative;
  overflow: hidden;
}
.health-card::after {
  content: '';
  position: absolute;
  left: 0;
  top: 0;
  bottom: 0;
  width: 3px;
  background: var(--accent, var(--ok));
}
.health-card.ok { --accent: var(--ok); }
.health-card.warn { --accent: var(--warn); }
.health-card.crit { --accent: var(--danger); }
.health-card.idle { --accent: var(--dot-idle); opacity: 0.75; }
.health-head { display: flex; justify-content: space-between; align-items: baseline; }
.health-label { font-size: 12px; color: var(--ink-2); font-weight: 600; }
.health-score { font-size: 22px; font-weight: 700; font-variant-numeric: tabular-nums; }
.health-score.idle { color: var(--dot-idle); }
.health-bar {
  height: 6px;
  border-radius: 3px;
  background: var(--surface-3);
  margin-top: 8px;
  overflow: hidden;
}
.health-bar-fill { height: 100%; border-radius: 3px; transition: width 0.4s ease; }
.health-bar-fill.idle { width: 100%; background: var(--surface-3); }
.health-detail { margin-top: 8px; font-size: 11px; color: var(--ink-3); }

.panel-section, .bottom-grid { margin-bottom: 16px; }
.section-title { display: flex; align-items: center; gap: 12px; font-size: 13px; font-weight: 600; margin-bottom: 10px; }
.section-title .tiny { font-weight: 400; color: var(--ink-3); }
.section-title :deep(.el-link) { margin-left: auto; }
.panel-host-select { width: 140px; flex: 0 0 140px; }
.panel-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; }
@media (max-width: 1200px) { .panel-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
.mcard { border: 1px solid var(--mon-line); border-radius: 10px; padding: 12px 14px; background: var(--mon-panel); min-height: 148px; display: flex; flex-direction: column; min-width: 0; overflow: hidden; }
.mcard.full { grid-column: 1 / -1; min-width: 0; }
.mcard.wide { grid-column: span 2; }
.mcard.critical { border-color: var(--danger); } .mcard.warning { border-color: var(--warn); } .mcard.unknown { border-color: var(--mon-line); }
.mcard-head { display: flex; justify-content: space-between; align-items: center; }
.mcard-title { font-size: 12px; color: var(--ink-2); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.mcard-value { font-size: 26px; font-weight: 650; margin-top: 6px; font-variant-numeric: tabular-nums; }
.mcard-value small { font-size: 12px; margin-left: 3px; color: var(--ink-3); font-weight: 400; }
.spark { width: 100%; height: 52px; margin-top: 4px; }
.mcard-empty { flex: 1; display: flex; align-items: center; font-size: 11px; color: var(--ink-3); }
.mcard-foot { display: flex; justify-content: space-between; gap: 12px; font-size: 10px; color: var(--ink-3); border-top: 1px solid var(--surface-3); padding-top: 7px; margin-top: auto; min-width: 0; overflow: hidden; }
.mcard-foot span:first-child { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.empty-state { border: 1px dashed var(--mon-line); border-radius: 10px; padding: 26px; text-align: center; color: var(--ink-3); display: flex; flex-direction: column; align-items: center; gap: 8px; }
.empty-state p { margin: 0; font-size: 14px; color: var(--ink-2); }
.empty-state span { font-size: 11px; }

.bottom-grid { display: grid; grid-template-columns: 1.7fr 1fr; gap: 12px; }
@media (max-width: 1100px) { .bottom-grid { grid-template-columns: 1fr; } }
.host-panel, .ds-panel { border: 1px solid var(--mon-line); border-radius: 10px; padding: 12px 14px; background: var(--mon-panel); }
.host-head, .host-row { display: grid; grid-template-columns: 2fr 0.8fr 0.8fr 0.8fr 0.8fr; gap: 8px; align-items: center; font-size: 12px; padding: 6px 0; border-bottom: 1px solid var(--mon-line); }
.host-head { color: var(--ink-3); font-size: 11px; }
.host-scroll { max-height: 230px; overflow-y: auto; }
.host-name { display: flex; align-items: center; gap: 6px; overflow: hidden; }
.host-name small { color: var(--ink-3); font-size: 10px; }
.dot-ok, .dot-bad { width: 6px; height: 6px; border-radius: 50%; flex: 0 0 6px; display: inline-block; }
.dot-ok { background: var(--ok); } .dot-bad { background: var(--danger); }
.crit { color: var(--danger); } .warn { color: var(--warn); } .ok { color: var(--ok); } .muted { color: var(--ink-3); }
.ds-row { display: flex; align-items: center; gap: 9px; padding: 7px 0; border-bottom: 1px solid var(--mon-line); font-size: 12px; }
.ds-dot { width: 7px; height: 7px; border-radius: 50%; }
.ds-dot.ok { background: var(--ok); } .ds-dot.bad { background: var(--danger); } .ds-dot.idle { background: var(--dot-idle); }
.ds-name { flex: 1; display: flex; flex-direction: column; min-width: 0; }
.ds-name small { color: var(--ink-3); font-size: 10px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.tiny { font-size: 11px; }

/* ── 集群资源水位 / 实时告警流 / 24h 部署趋势 ── */
.ops-grid { display: grid; grid-template-columns: 1fr 1.15fr; gap: 12px; margin-bottom: 16px; }
@media (max-width: 1100px) { .ops-grid { grid-template-columns: 1fr; } }
.ops-card { border: 1px solid var(--mon-line); border-radius: 10px; padding: 12px 14px; background: linear-gradient(140deg, var(--mon-panel), var(--mon-panel-2)); display: flex; flex-direction: column; min-width: 0; }
.ops-card-head { display: flex; align-items: center; gap: 10px; }
.ops-card-title { font-size: 13px; font-weight: 600; color: var(--ink-2); }
.ops-card-sub-inline { font-size: 11px; color: var(--ink-3); font-weight: 400; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.ops-card-badge { margin-left: auto; padding: 2px 9px; border-radius: 10px; background: var(--brand-soft); color: var(--mon-accent); font-size: 11px; font-variant-numeric: tabular-nums; flex-shrink: 0; }
.ops-card-badge.warn { background: rgba(255, 180, 77, .16); color: var(--warn); }
.ops-card-sub { margin: 4px 0 8px; font-size: 11px; color: var(--ink-3); }

.wl-bars { display: flex; flex-direction: column; gap: 12px; margin-top: 12px; }
.wl-bar-top { display: flex; justify-content: space-between; align-items: center; font-size: 12px; }
.wl-bar-label { display: flex; align-items: center; gap: 7px; color: var(--ink-2); }
.wl-bar-value { font-variant-numeric: tabular-nums; font-weight: 650; }
.wl-dot { width: 7px; height: 7px; border-radius: 50%; display: inline-block; }
.wl-dot.blue { background: var(--mon-accent); } .wl-dot.amber { background: var(--warn); } .wl-dot.green { background: var(--ok); }
.wl-track { height: 8px; border-radius: 4px; background: var(--surface-3); margin-top: 6px; overflow: hidden; }
.wl-fill { height: 100%; border-radius: 4px; transition: width 0.4s ease; }
.wl-fill.blue { background: linear-gradient(90deg, var(--mon-accent), #2f6fed); }
.wl-fill.amber { background: linear-gradient(90deg, var(--warn), #f59e0b); }
.wl-fill.green { background: linear-gradient(90deg, var(--ok), #34d399); }

.wl-infra { margin-top: 14px; border-top: 1px dashed var(--mon-line); padding-top: 10px; }
.wl-infra-head { display: flex; justify-content: space-between; align-items: center; font-size: 12px; font-weight: 600; color: var(--ink-2); margin-bottom: 8px; }
.wl-infra-ok { font-size: 11px; font-weight: 500; color: var(--ok); }
.wl-infra-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; }
@media (max-width: 520px) { .wl-infra-grid { grid-template-columns: 1fr; } }
.wl-infra-card { display: flex; align-items: center; gap: 8px; padding: 8px 10px; border: 1px solid var(--mon-line); border-radius: 8px; background: var(--surface-2); min-width: 0; }
.wl-infra-dot { width: 7px; height: 7px; border-radius: 50%; flex-shrink: 0; }
.wl-infra-dot.ok { background: var(--ok); box-shadow: 0 0 8px var(--ok); }
.wl-infra-dot.warn { background: var(--warn); box-shadow: 0 0 8px var(--warn); }
.wl-infra-dot.crit { background: var(--danger); box-shadow: 0 0 8px var(--danger); }
.wl-infra-dot.idle { background: var(--dot-idle); }
.wl-infra-info { flex: 1; display: flex; flex-direction: column; min-width: 0; }
.wl-infra-name { font-size: 12px; color: var(--ink); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.wl-infra-sub { font-size: 10px; color: var(--ink-3); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.wl-infra-tag { flex-shrink: 0; padding: 1px 7px; border-radius: 8px; font-size: 10px; }
.wl-infra-tag.ok { background: rgba(62, 224, 143, .14); color: var(--ok); }
.wl-infra-tag.warn { background: rgba(255, 180, 77, .16); color: var(--warn); }
.wl-infra-tag.crit { background: rgba(255, 95, 122, .16); color: var(--danger); }
.wl-infra-tag.idle { background: rgba(127, 151, 189, .16); color: var(--ink-3); }
.wl-infra-empty { grid-column: 1 / -1; text-align: center; padding: 8px 0; }

.alert-list { display: flex; flex-direction: column; gap: 8px; overflow: auto; max-height: 340px; }
.alert-item { border: 1px solid var(--mon-line); border-radius: 8px; background: var(--surface-2); overflow: hidden; transition: border-color .15s ease; }
.alert-item.open { border-color: var(--mon-accent); }
.alert-main { display: flex; align-items: center; gap: 10px; width: 100%; padding: 9px 10px; border: none; background: transparent; color: var(--ink); cursor: pointer; text-align: left; font-size: 12px; }
.alert-main:hover { background: var(--surface-3); }
.alert-level { flex-shrink: 0; min-width: 26px; padding: 1px 6px; border-radius: 6px; font-size: 11px; font-weight: 700; text-align: center; }
.alert-level.critical { background: rgba(255, 95, 122, .18); color: var(--danger); }
.alert-level.warning { background: rgba(255, 180, 77, .18); color: var(--warn); }
.alert-level.info { background: rgba(127, 151, 189, .18); color: var(--ink-3); }
.alert-body { flex: 1; display: flex; flex-direction: column; gap: 2px; min-width: 0; }
.alert-title { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--ink); }
.alert-meta { font-size: 10.5px; color: var(--ink-3); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.alert-arrow { flex-shrink: 0; color: var(--ink-3); transition: transform .2s ease; }
.alert-arrow.open { transform: rotate(180deg); }
.alert-detail { border-top: 1px dashed var(--mon-line); padding: 8px 10px; }
.alert-detail p { margin: 0 0 6px; font-size: 11.5px; line-height: 1.6; color: var(--ink-2); }
.alert-detail p:last-child { margin-bottom: 0; }
.alert-detail b { margin-right: 6px; font-size: 10px; }
.alert-analysis { background: var(--brand-soft); color: var(--mon-accent); padding: 6px 8px; border-radius: 6px; }
.alert-analysis b { color: var(--mon-accent); }
.alert-suggestion b { color: var(--ink-3); }
.alert-empty { text-align: center; padding: 14px 0; }

.trend-card { margin-bottom: 16px; }
.trend-legend { margin-left: auto; display: flex; align-items: center; gap: 6px; font-size: 11px; color: var(--ink-3); flex-shrink: 0; }
.lg-bar { width: 10px; height: 10px; border-radius: 2px; background: var(--mon-accent); }
.lg-dot { width: 8px; height: 8px; border-radius: 50%; background: var(--warn); }
.trend-chart { position: relative; margin-top: 12px; padding-top: 6px; }
.trend-grid-lines { position: absolute; inset: 6px 0 22px; display: flex; flex-direction: column; justify-content: space-between; pointer-events: none; }
.trend-grid-lines span { border-top: 1px dashed var(--surface-3); height: 0; }
.trend-bars { position: relative; display: grid; grid-template-columns: repeat(12, minmax(0, 1fr)); gap: 6px; height: 140px; align-items: end; }
.trend-col { position: relative; height: 100%; display: flex; align-items: flex-end; justify-content: center; }
.trend-bar { width: 46%; border-radius: 4px 4px 0 0; background: linear-gradient(180deg, var(--mon-accent), rgba(47, 111, 237, .35)); min-height: 2px; transition: height .3s ease; }
.trend-line { position: absolute; inset: 0; width: 100%; height: 100%; pointer-events: none; }
.trend-x { display: grid; grid-template-columns: repeat(12, minmax(0, 1fr)); gap: 6px; margin-top: 5px; }
.trend-x span { text-align: center; font-size: 9.5px; color: var(--ink-3); font-variant-numeric: tabular-nums; }
.trend-stats { display: grid; grid-template-columns: repeat(3, 1fr); gap: 12px; border-top: 1px dashed var(--mon-line); margin-top: 12px; padding-top: 10px; }
.trend-stat { display: flex; align-items: baseline; gap: 8px; }
.trend-stat-value { font-size: 22px; font-weight: 700; font-variant-numeric: tabular-nums; }
.trend-stat-label { font-size: 11px; color: var(--ink-3); }

/* ── 业务观测区（服务健康度 / SLA / 业务墙） ── */
.biz-divider { display: flex; align-items: center; gap: 10px; margin: 10px 0 14px; padding-top: 10px; border-top: 1px dashed var(--mon-line); }
.biz-divider-mark { width: 26px; height: 26px; display: grid; place-items: center; border-radius: 8px; background: linear-gradient(135deg, #2f6fed, var(--mon-accent)); color: #fff; font-weight: 800; font-size: 13px; }
.biz-divider-title { font-size: 16px; font-weight: 650; letter-spacing: 0.05em; }
.biz-divider-sub { font-size: 11px; color: var(--ink-3); }
.biz-kpis { display: grid; grid-template-columns: repeat(6, minmax(0, 1fr)); gap: 12px; margin-bottom: 14px; }
@media (max-width: 1200px) { .biz-kpis { grid-template-columns: repeat(3, 1fr); } }
.biz-kpi { border: 1px solid var(--mon-line); border-radius: 10px; padding: 12px 14px; background: linear-gradient(140deg, var(--surface), var(--surface-2)); position: relative; overflow: hidden; }
.biz-kpi::before { content: ''; position: absolute; inset: 0 auto 0 0; width: 3px; background: var(--tone, var(--mon-accent)); box-shadow: 0 0 16px var(--tone, var(--mon-accent)); }
.biz-kpi.cyan { --tone: var(--mon-accent); } .biz-kpi.blue { --tone: var(--mon-accent); } .biz-kpi.green { --tone: var(--ok); } .biz-kpi.amber { --tone: var(--warn); } .biz-kpi.red { --tone: var(--danger); } .biz-kpi.purple { --tone: #a78bfa; }
.biz-kpi-label { font-size: 11px; color: var(--ink-3); }
.biz-kpi-value { display: block; margin-top: 4px; font-size: 26px; line-height: 1.1; font-weight: 700; font-variant-numeric: tabular-nums; }
.biz-kpi-sub { font-size: 10px; color: var(--ink-3); }

.biz-layout { display: grid; grid-template-columns: 0.9fr 2fr 1.1fr; gap: 12px; margin-bottom: 14px; }
@media (max-width: 1280px) { .biz-layout { grid-template-columns: 1fr; } }
.biz-panel { padding: 12px 14px; border: 1px solid var(--mon-line); border-radius: 10px; background: var(--surface); overflow: hidden; }
.biz-panel h3 { margin: 0 0 10px; font-size: 13px; font-weight: 600; color: var(--ink-2); letter-spacing: 1px; display: flex; align-items: center; gap: 8px; }
.biz-panel h3::before { content: ''; width: 4px; height: 12px; border-radius: 2px; background: linear-gradient(180deg, var(--mon-accent), #2f6fed); }
.biz-hint { margin-left: auto; font-size: 10.5px; color: var(--ink-3); font-weight: 400; letter-spacing: 0; }
.biz-count { margin-left: auto; min-width: 20px; padding: 1px 6px; border-radius: 10px; background: rgba(53, 214, 255, .16); color: var(--mon-accent); font-size: 11px; text-align: center; }
.biz-scroll { height: calc(100% - 30px); min-height: 320px; overflow: auto; display: flex; flex-direction: column; gap: 4px; }
.biz-item { display: flex; align-items: center; gap: 8px; width: 100%; padding: 8px 9px; border: 1px solid transparent; border-radius: 8px; background: transparent; color: var(--ink-2); font-size: 12px; cursor: pointer; text-align: left; }
.biz-item:hover { background: var(--surface-2); }
.biz-item.active { border-color: var(--mon-accent); background: var(--brand-soft); }
.biz-name { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.biz-grade { width: 18px; height: 18px; display: grid; place-items: center; border-radius: 5px; font-size: 11px; font-weight: 700; }
.biz-grade.gA { background: rgba(62,224,143,.18); color: var(--ok); }
.biz-grade.gB { background: rgba(53,214,255,.16); color: var(--mon-accent); }
.biz-grade.gC { background: rgba(255,180,77,.18); color: var(--warn); }
.biz-grade.gD { background: rgba(255,95,122,.18); color: var(--danger); }
.biz-alert { min-width: 16px; padding: 0 4px; border-radius: 8px; background: rgba(255, 95, 122, .18); color: var(--danger); font-size: 10px; text-align: center; }
.biz-wall-grid { height: calc(100% - 30px); min-height: 320px; overflow: auto; display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; align-content: start; }
@media (max-width: 1280px) { .biz-wall-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
.biz-card { display: flex; flex-direction: column; gap: 8px; padding: 12px; border: 1px solid var(--line); border-radius: 10px; background: linear-gradient(180deg, var(--surface), var(--surface-2)); color: var(--ink); text-align: left; cursor: pointer; transition: border-color .15s ease, transform .15s ease; }
.biz-card:hover { border-color: var(--mon-accent); transform: translateY(-1px); }
.biz-card.critical { box-shadow: inset 0 0 0 1px var(--danger); }
.biz-card.warning { box-shadow: inset 0 0 0 1px var(--warn); }
.biz-card-top { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.biz-card-name { font-size: 13px; font-weight: 650; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.biz-card-grade { width: 22px; height: 22px; display: grid; place-items: center; border-radius: 6px; font-size: 12px; font-weight: 800; background: var(--brand-soft); color: var(--mon-accent); }
.biz-card-grade.gA { background: rgba(62,224,143,.18); color: var(--ok); }
.biz-card-grade.gB { background: rgba(53,214,255,.16); color: var(--mon-accent); }
.biz-card-grade.gC { background: rgba(255,180,77,.18); color: var(--warn); }
.biz-card-grade.gD { background: rgba(255,95,122,.18); color: var(--danger); }
.biz-card-body { display: flex; align-items: center; gap: 12px; }
.biz-ring { width: 56px; height: 56px; flex-shrink: 0; }
.biz-ring-text { fill: var(--ink); font-size: 13px; font-weight: 700; }
.biz-card-metrics { flex: 1; display: flex; flex-direction: column; gap: 3px; font-size: 11px; color: var(--ink-3); }
.biz-card-metrics > div { display: flex; justify-content: space-between; gap: 8px; }
.biz-card-metrics strong { color: var(--ink); font-weight: 600; }
.biz-card-metrics strong.danger { color: var(--danger); }
.biz-card-envs { display: flex; gap: 5px; flex-wrap: wrap; }
.biz-env-tag { padding: 1px 6px; border-radius: 5px; background: rgba(75,139,255,.14); color: var(--mon-accent); font-size: 10px; }
.biz-env-tag.muted { background: var(--surface-3); color: var(--ink-3); }
.biz-card-foot { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.biz-status { padding: 1px 6px; border-radius: 8px; font-size: 10.5px; text-align: center; }
.biz-status.ok { background: rgba(62,224,143,.14); color: var(--ok); }
.biz-status.crit { background: rgba(255,95,122,.16); color: var(--danger); }
.biz-status.run { background: rgba(75,139,255,.16); color: var(--mon-accent); }
.biz-status.warn { background: rgba(255,180,77,.16); color: var(--warn); }
.biz-status.idle { background: rgba(127,151,189,.16); color: var(--ink-3); }
.biz-last-time { font-size: 10.5px; color: var(--ink-3); }
.biz-dot { width: 7px; height: 7px; border-radius: 50%; flex-shrink: 0; }
.biz-dot.healthy { background: var(--ok); box-shadow: 0 0 8px var(--ok); }
.biz-dot.warning { background: var(--warn); box-shadow: 0 0 8px var(--warn); }
.biz-dot.critical { background: var(--danger); box-shadow: 0 0 8px var(--danger); }
.biz-dot.idle { background: var(--dot-idle); }
.biz-detail { display: flex; flex-direction: column; gap: 10px; }
.biz-detail-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 10px; }
.biz-detail-head strong { display: block; font-size: 15px; }
.biz-owner { display: block; margin-top: 2px; font-size: 11px; color: var(--ink-3); }
.biz-detail-score { display: flex; align-items: baseline; gap: 6px; }
.biz-score { font-size: 42px; font-weight: 800; line-height: 1; }
.biz-score-unit { font-size: 11px; color: var(--ink-3); }
.biz-detail-status { margin-left: auto; padding: 2px 8px; border-radius: 8px; font-size: 11px; }
.biz-detail-status.healthy { background: rgba(62,224,143,.14); color: var(--ok); }
.biz-detail-status.warning { background: rgba(255,180,77,.16); color: var(--warn); }
.biz-detail-status.critical { background: rgba(255,95,122,.16); color: var(--danger); }
.biz-detail-status.idle { background: rgba(127,151,189,.16); color: var(--ink-3); }
.biz-detail-kv { display: grid; grid-template-columns: 1fr 1fr; gap: 6px 14px; }
.biz-detail-kv > div { display: flex; justify-content: space-between; font-size: 11.5px; color: var(--ink-3); }
.biz-detail-kv b { color: var(--ink); }
.biz-detail-sub { margin-top: 2px; font-size: 12px; color: var(--ink-2); }
.biz-detail-list { display: flex; flex-direction: column; gap: 6px; overflow: auto; }
.biz-detail-row { display: flex; align-items: center; gap: 8px; font-size: 11px; color: var(--ink-2); }
.biz-detail-row .biz-env { margin-left: auto; color: var(--ink-3); }
.biz-detail-link { margin-top: auto; padding: 7px 10px; border: 1px solid rgba(53,214,255,.35); border-radius: 7px; background: rgba(53,214,255,.08); color: var(--mon-accent); font-size: 12px; cursor: pointer; }
.biz-detail-link:hover { background: var(--surface-2); }
.biz-ticker { display: flex; align-items: center; gap: 10px; padding: 8px 12px; border: 1px solid var(--mon-line); border-radius: 8px; background: var(--surface-2); overflow: hidden; }
.biz-ticker-label { flex-shrink: 0; padding: 2px 8px; border-radius: 4px; background: var(--brand-soft); color: var(--mon-accent); font-size: 11px; }
.biz-ticker-track { display: flex; gap: 26px; font-size: 12px; color: var(--ink-3); white-space: nowrap; animation: bizTicker 24s linear infinite; }
.biz-ticker-item { color: var(--ink-2); }
.biz-ticker-alert { margin-left: auto; flex-shrink: 0; color: var(--warn); font-size: 11px; }
@keyframes bizTicker { from { transform: translateX(0); } to { transform: translateX(-50%); } }
.biz-empty { padding: 18px 0; text-align: center; color: var(--ink-3); font-size: 12px; }
@media (max-width: 1280px) { .biz-ticker-track { animation: none; } }
</style>

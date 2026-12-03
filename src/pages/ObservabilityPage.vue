<script setup lang="ts">
/**
 * 业务观测大屏：面向电视/投屏的业务视角。
 *
 * 参考「业务观测大屏」的信息组织：业务清单 + 全景业务墙 + 健康度详情。
 * 数据全部来自平台已有接口，健康度/SLA/告警由发布记录推导，不伪造 APM 指标。
 */
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { ApprovalList, K8sCluster, Release, Service } from '@/lib/types'
import { formatDateTime, formatDate, formatTime } from '@/lib/format'

const { t } = useI18n()
const router = useRouter()

const autoRefresh = ref(true)
const clock = ref(new Date())
const obsRoot = ref<HTMLElement | null>(null)
const fullscreen = ref(false)
const selectedId = ref('')

const { data: servicesData } = useQuery({
  queryKey: ['obs-services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
  refetchInterval: computed(() => (autoRefresh.value ? 30_000 : false)),
})

const { data: releaseData } = useQuery({
  queryKey: ['obs-releases'],
  queryFn: () => request<{ items: Release[] }>('/api/releases?limit=200'),
  refetchInterval: computed(() => (autoRefresh.value ? 15_000 : false)),
})

const { data: approvalData } = useQuery({
  queryKey: ['obs-approvals'],
  queryFn: () => request<ApprovalList>('/api/approvals?status=pending'),
  refetchInterval: computed(() => (autoRefresh.value ? 15_000 : false)),
})

const { data: clusterData } = useQuery({
  queryKey: ['obs-clusters'],
  queryFn: () => request<{ items: K8sCluster[] }>('/api/k8s'),
  refetchInterval: computed(() => (autoRefresh.value ? 30_000 : false)),
})

const services = computed(() => servicesData.value?.items ?? [])
const releases = computed(() => releaseData.value?.items ?? [])
const approvals = computed(() => approvalData.value?.items ?? [])
const clusters = computed(() => (clusterData.value?.items ?? []).filter((c) => c.enabled))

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

const stats = computed<BizStat[]>(() => services.value.map((service) => {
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

const selected = computed(() => stats.value.find((s) => s.service.id === selectedId.value) ?? stats.value[0] ?? null)

const kpi = computed(() => {
  const monitored = stats.value.filter((s) => s.health != null)
  const avg = monitored.length
    ? Math.round(monitored.reduce((sum, s) => sum + (s.health ?? 0), 0) / monitored.length)
    : 0
  const total = stats.value.reduce((n, s) => n + s.success + s.failed, 0)
  const success = stats.value.reduce((n, s) => n + s.success, 0)
  const alerts = stats.value.reduce((n, s) => n + s.alerts, 0)
  const faultSeconds = releases.value
    .filter((r) => r.status === 'failed' && withinDays(r.createdAt, 30) && r.startedAt && r.finishedAt)
    .reduce((sum, r) => sum + (new Date(r.finishedAt as string).getTime() - new Date(r.startedAt as string).getTime()) / 60000, 0)
  return [
    { key: 'biz', label: t('observability.businessSystems'), value: services.value.length, sub: t('observability.bizSub'), tone: 'cyan' },
    { key: 'health', label: t('observability.avgHealth'), value: monitored.length ? `${avg}%` : '—', sub: t('observability.healthSub', { n: monitored.length }), tone: 'green' },
    { key: 'sla', label: t('observability.annualSla'), value: total ? `${Math.round((success / total) * 100)}%` : '—', sub: t('observability.slaSub', { n: total }), tone: 'blue' },
    { key: 'alerts', label: t('observability.alertCount'), value: alerts, sub: t('observability.alertSub'), tone: 'amber' },
    { key: 'fault', label: t('observability.faultTime'), value: `${Math.round(faultSeconds)}m`, sub: t('observability.faultSub'), tone: 'red' },
    { key: 'resources', label: t('observability.resourceCount'), value: stats.value.reduce((n, s) => n + s.resources, 0), sub: t('observability.resourceSub'), tone: 'purple' },
  ]
})

const recentAlerts = computed(() => {
  const failed = releases.value
    .filter((r) => r.status === 'failed')
    .slice(0, 5)
    .map((r) => ({ key: r.id, name: r.serviceName, text: `${r.version} ${t('observability.status.failed')}`, time: r.createdAt }))
  const pending = approvals.value.slice(0, 3).map((a) => ({ key: a.id, name: a.serviceName, text: `${a.version} ${t('observability.status.pending_approval')}`, time: a.createdAt }))
  return [...failed, ...pending].slice(0, 6)
})

const ticker = computed(() => {
  const items = releases.value.slice(0, 4).map((r) => `${r.serviceName} ${r.version} ${statusText(r.status)}`)
  if (approvals.value.length) items.push(`${approvals.value.length} ${t('observability.pendingTicker')}`)
  return items.length ? items : [t('observability.allClear')]
})

const timeText = computed(() => formatTime(clock.value, { hour12: false }))
const dateText = computed(() => formatDate(clock.value))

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
    else await obsRoot.value?.requestFullscreen()
  } catch {
    // ignore
  }
}

function withinDays(iso: string, days: number) {
  return Date.now() - new Date(iso).getTime() <= days * 86400_000
}

function percentile(values: number[], p: number) {
  if (!values.length) return 0
  const sorted = [...values].sort((a, b) => a - b)
  return Math.round(sorted[Math.min(sorted.length - 1, Math.floor(sorted.length * p))])
}

function statusText(status: string) {
  return t(`observability.status.${status}`)
}

function statusTone(status: string) {
  if (status === 'success') return 'ok'
  if (status === 'failed') return 'crit'
  if (status === 'deploying' || status === 'approved') return 'run'
  if (status === 'pending_approval') return 'warn'
  return 'idle'
}

function cssVar(name: string, fallback: string) {
  const value = getComputedStyle(document.documentElement).getPropertyValue(name).trim()
  return value || fallback
}

function healthColor(stat: BizStat) {
  if (stat.status === 'critical') return cssVar('--danger', '#dc2626')
  if (stat.status === 'warning') return cssVar('--warn', '#d97706')
  if (stat.status === 'idle') return cssVar('--dot-idle', '#b7c0cd')
  return cssVar('--ok', '#16a34a')
}

function ringDash(stat: BizStat) {
  const r = 22
  const c = 2 * Math.PI * r
  const pct = (stat.health ?? 0) / 100
  return { r, c, dash: `${c * pct} ${c * (1 - pct)}` }
}

function fmtTime(iso?: string | null) {
  if (!iso) return '—'
  return formatDateTime(iso, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}

function openReleases(stat: BizStat) {
  void router.push({ path: '/releases', query: { serviceId: stat.service.id } })
}
</script>

<template>
  <div ref="obsRoot" class="obs" :class="{ fullscreen }">
    <header class="obs-head">
      <div class="brand">
        <span class="brand-mark">B</span>
        <span class="brand-text">BSW · {{ t('observability.businessTitle') }}</span>
      </div>
      <div class="head-title">{{ t('observability.businessSubtitle') }}</div>
      <div class="head-right">
        <span class="clock">{{ timeText }}</span>
        <span class="date">{{ dateText }}</span>
        <button type="button" class="ghost" :class="{ active: autoRefresh }" @click="autoRefresh = !autoRefresh">
          <span class="pulse"></span>{{ autoRefresh ? t('observability.autoOn') : t('observability.autoOff') }}
        </button>
        <button type="button" class="ghost" @click="toggleFullscreen">
          {{ fullscreen ? t('observability.exitFullscreen') : t('observability.fullscreen') }}
        </button>
      </div>
    </header>

    <section class="kpis">
      <div v-for="k in kpi" :key="k.key" class="kpi" :class="k.tone">
        <span class="kpi-label">{{ k.label }}</span>
        <strong class="kpi-value">{{ k.value }}</strong>
        <span class="kpi-sub">{{ k.sub }}</span>
      </div>
    </section>

    <section class="layout">
      <aside class="panel biz-list">
        <h3>{{ t('observability.businessList') }} <b class="count">{{ stats.length }}</b></h3>
        <div class="biz-scroll">
          <button
            v-for="stat in stats"
            :key="stat.service.id"
            type="button"
            class="biz-item"
            :class="{ active: selected?.service.id === stat.service.id }"
            @click="selectedId = stat.service.id"
          >
            <span class="dot" :class="stat.status"></span>
            <span class="biz-name">{{ stat.service.name }}</span>
            <span class="biz-grade" :class="`g${stat.grade}`">{{ stat.grade }}</span>
            <span v-if="stat.alerts" class="biz-alert">{{ stat.alerts }}</span>
          </button>
          <div v-if="!stats.length" class="empty">{{ t('observability.noBusiness') }}</div>
        </div>
      </aside>

      <main class="panel wall">
        <h3>{{ t('observability.wall') }} <span class="hint">{{ t('observability.wallHint') }}</span></h3>
        <div class="wall-grid">
          <button
            v-for="stat in stats"
            :key="stat.service.id"
            type="button"
            class="biz-card"
            :class="stat.status"
            @click="selectedId = stat.service.id"
          >
            <div class="card-top">
              <span class="card-name">{{ stat.service.name }}</span>
              <span class="card-grade" :class="`g${stat.grade}`">{{ stat.grade }}</span>
            </div>
            <div class="card-body">
              <svg class="ring" viewBox="0 0 56 56">
                <circle cx="28" cy="28" :r="ringDash(stat).r" fill="none" stroke="var(--line)" stroke-width="6" />
                <circle
                  cx="28" cy="28" :r="ringDash(stat).r" fill="none"
                  :stroke="healthColor(stat)" stroke-width="6" stroke-linecap="round"
                  :stroke-dasharray="ringDash(stat).dash" transform="rotate(-90 28 28)"
                />
                <text x="28" y="30" text-anchor="middle" class="ring-text">{{ stat.health ?? '—' }}</text>
              </svg>
              <div class="card-metrics">
                <div><span>{{ t('observability.sla') }}</span><strong>{{ stat.sla == null ? '—' : `${stat.sla}%` }}</strong></div>
                <div><span>{{ t('observability.alerts') }}</span><strong :class="{ danger: stat.alerts }">{{ stat.alerts }}</strong></div>
                <div><span>{{ t('observability.resources') }}</span><strong>{{ stat.resources }}</strong></div>
              </div>
            </div>
            <div class="card-envs">
              <span v-for="target in stat.service.targets" :key="target.env" class="env-tag">{{ target.env }}</span>
              <span v-if="!stat.service.targets?.length" class="env-tag muted">{{ t('observability.unmonitored') }}</span>
            </div>
            <div class="card-foot">
              <span class="status" :class="statusTone(stat.last?.status ?? 'pending_approval')">
                {{ stat.last ? statusText(stat.last.status) : t('observability.unmonitored') }}
              </span>
              <span class="last-time">{{ fmtTime(stat.last?.createdAt) }}</span>
            </div>
          </button>
          <div v-if="!stats.length" class="empty">{{ t('observability.noBusiness') }}</div>
        </div>
      </main>

      <aside class="panel detail">
        <h3>{{ t('observability.details') }}</h3>
        <template v-if="selected">
          <div class="detail-head">
            <div>
              <strong>{{ selected.service.name }}</strong>
              <span class="owner">{{ selected.service.owner || '—' }}</span>
            </div>
            <span class="card-grade" :class="`g${selected.grade}`">{{ selected.grade }}</span>
          </div>
          <div class="detail-score">
            <span class="score" :style="{ color: healthColor(selected) }">{{ selected.health ?? '—' }}</span>
            <span class="score-unit">/ 100</span>
            <span class="detail-status" :class="selected.status">{{ t(`observability.bizStatus.${selected.status}`) }}</span>
          </div>
          <div class="detail-kv">
            <div><span>{{ t('observability.totalReleases') }}</span><b>{{ selected.total }}</b></div>
            <div><span>{{ t('observability.successCount') }}</span><b class="ok">{{ selected.success }}</b></div>
            <div><span>{{ t('observability.failCount') }}</span><b class="crit">{{ selected.failed }}</b></div>
            <div><span>{{ t('observability.p95') }}</span><b>{{ selected.p95 ? `${selected.p95}s` : '—' }}</b></div>
          </div>
          <div class="detail-sub">{{ t('observability.recent') }}</div>
          <div class="detail-list">
            <div v-for="r in releases.filter((x) => x.serviceId === selected.service.id).slice(0, 5)" :key="r.id" class="detail-row">
              <span class="status" :class="statusTone(r.status)">{{ statusText(r.status) }}</span>
              <span class="mono">{{ r.version }}</span>
              <span class="env">{{ r.env }}</span>
            </div>
            <div v-if="selected.total === 0" class="empty">{{ t('observability.noReleases') }}</div>
          </div>
          <button type="button" class="detail-link" @click="openReleases(selected)">{{ t('observability.viewReleases') }}</button>
        </template>
        <div v-else class="empty">{{ t('observability.selectHint') }}</div>
      </aside>
    </section>

    <footer class="ticker">
      <span class="ticker-label">{{ t('observability.live') }}</span>
      <div class="ticker-track">
        <span v-for="(item, i) in ticker" :key="i" class="ticker-item">{{ item }}</span>
      </div>
      <span v-if="recentAlerts.length" class="ticker-alert">{{ recentAlerts.length }} {{ t('observability.alerts') }}</span>
    </footer>
  </div>
</template>

<style scoped>
.obs {
  /* 全部取平台主题变量：浅色主题是浅底，深色主题是深底，主色跟随皮肤。 */
  --obs-bg: var(--bg);
  --obs-panel: var(--surface);
  --obs-line: var(--line);
  --obs-text: var(--ink);
  --obs-dim: var(--ink-3);
  --obs-accent: var(--skin-accent, var(--obs-accent));
  --obs-cyan: var(--obs-accent);
  --obs-blue: var(--obs-accent);
  --obs-green: var(--ok);
  --obs-amber: var(--warn);
  --obs-red: var(--danger);
  min-height: calc(100vh - 56px);
  padding: 16px 18px 12px;
  background:
    radial-gradient(1200px 520px at 50% -10%, var(--skin-accent-soft, var(--brand-soft)), transparent 65%),
    radial-gradient(900px 420px at 100% 100%, var(--skin-accent-soft, var(--brand-soft)), transparent 72%),
    var(--obs-bg);
  color: var(--obs-text);
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.obs.fullscreen { min-height: 100vh; padding: 22px 26px 16px; }

.obs-head { display: flex; align-items: center; gap: 18px; padding-bottom: 10px; border-bottom: 1px solid var(--obs-line); }
.brand { display: flex; align-items: center; gap: 8px; font-weight: 700; letter-spacing: .5px; }
.brand-mark { width: 26px; height: 26px; display: grid; place-items: center; border-radius: 8px; background: var(--obs-accent); color: #ffffff; font-weight: 900; }
.brand-text { font-size: 15px; }
.head-title { flex: 1; text-align: center; font-size: 18px; font-weight: 600; letter-spacing: 4px; color: var(--ink); text-shadow: 0 0 18px var(--brand-soft); }
.head-right { display: flex; align-items: center; gap: 10px; color: var(--obs-dim); font-size: 12px; }
.clock { font-size: 20px; font-weight: 700; color: var(--ink); font-variant-numeric: tabular-nums; }
.ghost { display: inline-flex; align-items: center; gap: 6px; padding: 5px 10px; border: 1px solid var(--obs-line); border-radius: 6px; background: var(--surface-2); color: var(--obs-dim); font-size: 12px; cursor: pointer; }
.ghost:hover, .ghost.active { color: var(--ink); border-color: var(--obs-accent); }
.pulse { width: 7px; height: 7px; border-radius: 50%; background: var(--obs-dim); }
.ghost.active .pulse { background: var(--obs-green); box-shadow: 0 0 8px var(--obs-green); animation: pulse 1.6s infinite; }
@keyframes pulse { 0%,100% { opacity: 1; } 50% { opacity: .35; } }

.kpis { display: grid; grid-template-columns: repeat(6, minmax(0,1fr)); gap: 10px; }
.kpi { position: relative; padding: 12px 14px; border: 1px solid var(--obs-line); border-radius: 10px; background: linear-gradient(180deg, var(--surface), var(--surface-2)); overflow: hidden; }
.kpi::before { content: ''; position: absolute; inset: 0 auto 0 0; width: 3px; background: var(--tone, var(--obs-blue)); box-shadow: 0 0 16px var(--tone, var(--obs-blue)); }
.kpi.cyan { --tone: var(--obs-cyan); } .kpi.blue { --tone: var(--obs-blue); } .kpi.green { --tone: var(--obs-green); } .kpi.amber { --tone: var(--obs-amber); } .kpi.red { --tone: var(--obs-red); } .kpi.purple { --tone: #a78bfa; }
.kpi-label { font-size: 12px; color: var(--obs-dim); }
.kpi-value { display: block; margin-top: 4px; font-size: 30px; line-height: 1.1; font-weight: 800; color: var(--ink); font-variant-numeric: tabular-nums; }
.kpi-sub { font-size: 11px; color: var(--obs-dim); }

.layout { flex: 1; min-height: 0; display: grid; grid-template-columns: 0.9fr 2fr 1.1fr; gap: 12px; }
.panel { min-height: 0; padding: 12px 14px; border: 1px solid var(--obs-line); border-radius: 10px; background: var(--obs-panel); backdrop-filter: blur(6px); overflow: hidden; }
.panel h3 { margin: 0 0 10px; font-size: 13px; font-weight: 600; color: var(--ink-2); letter-spacing: 1px; display: flex; align-items: center; gap: 8px; }
.panel h3::before { content: ''; width: 4px; height: 12px; border-radius: 2px; background: linear-gradient(180deg, var(--obs-cyan), var(--obs-blue)); }
.hint { margin-left: auto; font-size: 10.5px; color: var(--obs-dim); font-weight: 400; letter-spacing: 0; }
.count { margin-left: auto; min-width: 20px; padding: 1px 6px; border-radius: 10px; background: rgba(53, 214, 255, .16); color: var(--obs-cyan); font-size: 11px; text-align: center; }

.biz-scroll { height: calc(100% - 30px); overflow: auto; display: flex; flex-direction: column; gap: 4px; }
.biz-item { display: flex; align-items: center; gap: 8px; width: 100%; padding: 8px 9px; border: 1px solid transparent; border-radius: 8px; background: transparent; color: var(--ink-2); font-size: 12px; cursor: pointer; text-align: left; }
.biz-item:hover { background: var(--surface-2); }
.biz-item.active { border-color: var(--obs-accent); background: var(--brand-soft); }
.biz-name { flex: 1; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.biz-grade { width: 18px; height: 18px; display: grid; place-items: center; border-radius: 5px; font-size: 11px; font-weight: 700; }
.biz-alert { min-width: 16px; padding: 0 4px; border-radius: 8px; background: rgba(255, 95, 122, .18); color: var(--obs-red); font-size: 10px; text-align: center; }

.wall-grid { height: calc(100% - 30px); overflow: auto; display: grid; grid-template-columns: repeat(3, minmax(0,1fr)); gap: 10px; align-content: start; }
.biz-card { display: flex; flex-direction: column; gap: 8px; padding: 12px; border: 1px solid var(--line); border-radius: 10px; background: linear-gradient(180deg, var(--surface), var(--surface-2)); color: #dbe7ff; text-align: left; cursor: pointer; transition: border-color .15s ease, transform .15s ease; }
.biz-card:hover { border-color: var(--obs-accent); transform: translateY(-1px); }
.biz-card.critical { box-shadow: inset 0 0 0 1px var(--danger); }
.biz-card.warning { box-shadow: inset 0 0 0 1px var(--warn); }
.card-top { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.card-name { font-size: 13px; font-weight: 650; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.card-grade { width: 22px; height: 22px; display: grid; place-items: center; border-radius: 6px; font-size: 12px; font-weight: 800; background: var(--brand-soft); color: var(--obs-accent); }
.card-grade.gA { background: rgba(62,224,143,.18); color: var(--obs-green); }
.card-grade.gB { background: rgba(53,214,255,.16); color: var(--obs-cyan); }
.card-grade.gC { background: rgba(255,180,77,.18); color: var(--obs-amber); }
.card-grade.gD { background: rgba(255,95,122,.18); color: var(--obs-red); }
.card-body { display: flex; align-items: center; gap: 12px; }
.ring { width: 56px; height: 56px; flex-shrink: 0; }
.ring-text { fill: #eaf3ff; font-size: 13px; font-weight: 700; }
.card-metrics { flex: 1; display: flex; flex-direction: column; gap: 3px; font-size: 11px; color: var(--obs-dim); }
.card-metrics > div { display: flex; justify-content: space-between; gap: 8px; }
.card-metrics strong { color: var(--ink); font-weight: 600; }
.card-metrics strong.danger { color: var(--obs-red); }
.card-envs { display: flex; gap: 5px; flex-wrap: wrap; }
.env-tag { padding: 1px 6px; border-radius: 5px; background: rgba(75,139,255,.14); color: var(--obs-accent); font-size: 10px; }
.env-tag.muted { background: var(--surface-3); color: var(--obs-dim); }
.card-foot { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.status { padding: 1px 6px; border-radius: 8px; font-size: 10.5px; text-align: center; }
.status.ok { background: rgba(62,224,143,.14); color: var(--obs-green); }
.status.crit { background: rgba(255,95,122,.16); color: var(--obs-red); }
.status.run { background: rgba(75,139,255,.16); color: var(--obs-blue); }
.status.warn { background: rgba(255,180,77,.16); color: var(--obs-amber); }
.status.idle { background: rgba(127,151,189,.16); color: var(--obs-dim); }
.last-time { font-size: 10.5px; color: var(--obs-dim); }

.dot { width: 7px; height: 7px; border-radius: 50%; flex-shrink: 0; }
.dot.healthy { background: var(--obs-green); box-shadow: 0 0 8px var(--obs-green); }
.dot.warning { background: var(--obs-amber); box-shadow: 0 0 8px var(--obs-amber); }
.dot.critical { background: var(--obs-red); box-shadow: 0 0 8px var(--obs-red); }
.dot.idle { background: #4a5f7f; }

.detail { display: flex; flex-direction: column; gap: 10px; }
.detail-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 10px; }
.detail-head strong { display: block; font-size: 15px; color: var(--ink); }
.owner { display: block; margin-top: 2px; font-size: 11px; color: var(--obs-dim); }
.detail-score { display: flex; align-items: baseline; gap: 6px; }
.score { font-size: 42px; font-weight: 800; line-height: 1; text-shadow: 0 0 22px rgba(62,224,143,.35); }
.score-unit { font-size: 11px; color: var(--obs-dim); }
.detail-status { margin-left: auto; padding: 2px 8px; border-radius: 8px; font-size: 11px; }
.detail-status.healthy { background: rgba(62,224,143,.14); color: var(--obs-green); }
.detail-status.warning { background: rgba(255,180,77,.16); color: var(--obs-amber); }
.detail-status.critical { background: rgba(255,95,122,.16); color: var(--obs-red); }
.detail-status.idle { background: rgba(127,151,189,.16); color: var(--obs-dim); }
.detail-kv { display: grid; grid-template-columns: 1fr 1fr; gap: 6px 14px; }
.detail-kv > div { display: flex; justify-content: space-between; font-size: 11.5px; color: var(--obs-dim); }
.detail-kv b { color: var(--ink); }
.detail-kv b.ok { color: var(--obs-green); }
.detail-kv b.crit { color: var(--obs-red); }
.detail-sub { margin-top: 2px; font-size: 12px; color: var(--ink-2); }
.detail-list { display: flex; flex-direction: column; gap: 6px; overflow: auto; }
.detail-row { display: flex; align-items: center; gap: 8px; font-size: 11px; color: var(--ink-2); }
.detail-row .env { margin-left: auto; color: var(--obs-dim); }
.detail-link { margin-top: auto; padding: 7px 10px; border: 1px solid rgba(53,214,255,.35); border-radius: 7px; background: rgba(53,214,255,.08); color: var(--obs-cyan); font-size: 12px; cursor: pointer; }
.detail-link:hover { background: var(--surface-2); }

.ticker { display: flex; align-items: center; gap: 10px; padding: 8px 12px; border: 1px solid var(--obs-line); border-radius: 8px; background: var(--surface-2); overflow: hidden; }
.ticker-label { flex-shrink: 0; padding: 2px 8px; border-radius: 4px; background: var(--brand-soft); color: var(--obs-accent); font-size: 11px; }
.ticker-track { display: flex; gap: 26px; font-size: 12px; color: var(--obs-dim); white-space: nowrap; animation: ticker 24s linear infinite; }
.ticker-item { color: var(--ink-2); }
.ticker-alert { margin-left: auto; flex-shrink: 0; color: var(--obs-amber); font-size: 11px; }
@keyframes ticker { from { transform: translateX(0); } to { transform: translateX(-50%); } }

.empty { padding: 18px 0; text-align: center; color: var(--obs-dim); font-size: 12px; }

@media (max-width: 1280px) {
  .kpis { grid-template-columns: repeat(3, minmax(0,1fr)); }
  .layout { grid-template-columns: 1fr; }
  .wall-grid { grid-template-columns: repeat(2, minmax(0,1fr)); }
  .ticker-track { animation: none; }
}
</style>

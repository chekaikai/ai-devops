<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { ElMessage } from 'element-plus'
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { BigScreen, MonitorPanel, MetricSeries } from '@/lib/types'
import MonitorPanelCard from '@/components/MonitorPanelCard.vue'
import { formatTime } from '@/lib/format'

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
</style>

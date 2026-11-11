<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { ElMessage } from 'element-plus'
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { BigScreen, MonitorPanel, MetricSeries } from '@/lib/types'

const { t } = useI18n()
const router = useRouter()
const autoRefresh = ref(true)
const fullscreen = ref(false)
const clock = ref(new Date())

const { data, isLoading, refetch, isFetching, dataUpdatedAt } = useQuery({
  queryKey: ['big-screen'],
  queryFn: () => request<{ screen: BigScreen }>('/api/monitoring/screen'),
  refetchInterval: computed(() => (autoRefresh.value ? 15_000 : false)),
})

const screen = computed(() => data.value?.screen)
const updatedAt = computed(() => dataUpdatedAt.value ? new Date(dataUpdatedAt.value).toLocaleTimeString('zh-CN') : '—')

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

function healthBarColor(h: { total: number; score: number; critical: number; warning: number }) {
  const tone = healthTone(h)
  if (tone === 'crit') return '#f2637b'
  if (tone === 'warn') return '#f0a44b'
  if (tone === 'idle') return '#4a5f7f'
  return '#3ecf8e'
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
        <span class="clock">{{ clock.toLocaleTimeString('zh-CN') }}</span>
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
      </div>

      <div v-if="!screen?.panels.length" class="empty-state">
        <el-icon :size="34"><TrendCharts /></el-icon>
        <p>{{ t('monitor.emptyPanels') }}</p>
        <span>{{ t('monitor.emptyPanelsHint') }}</span>
        <el-button type="primary" size="small" @click="router.push('/monitor-config')">{{ t('monitor.goConfig') }}</el-button>
      </div>

      <div v-else class="panel-grid">
        <div v-for="p in screen.panels" :key="p.id" class="mcard" :class="[levelClass(p), p.span > 1 ? 'wide' : '']">
          <div class="mcard-head">
            <span class="mcard-title">{{ p.title }}</span>
            <el-tag size="small" effect="dark" :type="levelClass(p) === 'critical' ? 'danger' : levelClass(p) === 'warning' ? 'warning' : levelClass(p) === 'unknown' ? 'info' : 'success'">
              {{ levelClass(p) === 'unknown' ? t('monitor.noData') : levelClass(p) === 'critical' ? t('monitor.criticalLevel') : levelClass(p) === 'warning' ? t('monitor.warningLevel') : t('monitor.normalLevel') }}
            </el-tag>
          </div>
          <div class="mcard-value">
            {{ (p.value ?? 0).toFixed(1) }}<small>{{ p.unit }}</small>
          </div>
          <svg v-if="sparkline(p.series)" viewBox="0 0 240 56" preserveAspectRatio="none" class="spark">
            <defs>
              <linearGradient :id="'g' + p.id" x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stop-color="#4b8bff" stop-opacity="0.45" />
                <stop offset="100%" stop-color="#4b8bff" stop-opacity="0" />
              </linearGradient>
            </defs>
            <path :d="sparkline(p.series) + ' L240,56 L0,56 Z'" :fill="'url(#g' + p.id + ')'" />
            <path :d="sparkline(p.series)" fill="none" stroke="#61a5ff" stroke-width="1.8" vector-effect="non-scaling-stroke" />
          </svg>
          <div v-else class="mcard-empty">{{ p.error || t('monitor.noPoints') }}</div>
          <div class="mcard-foot">
            <span class="mono">{{ p.query }}</span>
            <span>{{ p.datasource }}</span>
          </div>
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
  </div>
</template>

<style scoped>
.screen {
  min-height: 100vh;
  background: #080f1e;
  color: #dce7f7;
  padding: 18px 22px 26px;
  box-sizing: border-box;
}
.screen-head { display: flex; justify-content: space-between; align-items: center; gap: 16px; margin-bottom: 18px; }
.head-left { display: flex; align-items: center; gap: 12px; }
.head-logo { width: 34px; height: 34px; border-radius: 9px; background: linear-gradient(135deg, #2f6fed, #22b8cf); display: flex; align-items: center; justify-content: center; font-weight: 700; font-size: 12px; color: #fff; }
.screen-head h1 { font-size: 17px; margin: 0; font-weight: 650; letter-spacing: 0.02em; }
.screen-head p { margin: 2px 0 0; font-size: 11px; color: #6f85a5; }
.head-right { display: flex; align-items: center; gap: 10px; font-size: 12px; color: #8ba1c0; }
.clock { font-variant-numeric: tabular-nums; font-size: 15px; color: #fff; font-weight: 600; }
.sep { color: #33445f; }
.head-right :deep(.el-switch__label) { color: #8ba1c0; }
.head-right :deep(.el-button) { background: #142239; border-color: #263a59; color: #dce7f7; }

.kpi-row { display: grid; grid-template-columns: repeat(6, 1fr); gap: 12px; margin-bottom: 18px; }
@media (max-width: 1200px) { .kpi-row { grid-template-columns: repeat(3, 1fr); } }
.kpi { border: 1px solid #1b2c47; border-radius: 10px; padding: 12px 14px; background: linear-gradient(140deg, #101d33, #0c1729); position: relative; overflow: hidden; }
.kpi::after { content: ''; position: absolute; left: 0; top: 0; bottom: 0; width: 3px; background: var(--accent, #4b8bff); }
.kpi.blue { --accent: #4b8bff; } .kpi.cyan { --accent: #22b8cf; } .kpi.purple { --accent: #9b7bff; }
.kpi.green { --accent: #3ecf8e; } .kpi.orange { --accent: #f0a44b; } .kpi.red { --accent: #f2637b; }
.kpi-label { font-size: 11px; color: #8299ba; }
.kpi-value { font-size: 26px; font-weight: 650; line-height: 1.25; font-variant-numeric: tabular-nums; }
.kpi-sub { font-size: 10px; color: #5f7698; }

.health-section { margin-bottom: 16px; }
.health-grid { display: grid; grid-template-columns: repeat(5, 1fr); gap: 12px; }
@media (max-width: 1200px) { .health-grid { grid-template-columns: repeat(3, 1fr); } }
@media (max-width: 760px) { .health-grid { grid-template-columns: repeat(2, 1fr); } }
.health-card {
  border: 1px solid #1b2c47;
  border-radius: 10px;
  padding: 12px 14px;
  background: linear-gradient(140deg, #101d33, #0c1729);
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
  background: var(--accent, #3ecf8e);
}
.health-card.ok { --accent: #3ecf8e; }
.health-card.warn { --accent: #f0a44b; }
.health-card.crit { --accent: #f2637b; }
.health-card.idle { --accent: #4a5f7f; opacity: 0.75; }
.health-head { display: flex; justify-content: space-between; align-items: baseline; }
.health-label { font-size: 12px; color: #a8bdd9; font-weight: 600; }
.health-score { font-size: 22px; font-weight: 700; font-variant-numeric: tabular-nums; }
.health-score.idle { color: #4a5f7f; }
.health-bar {
  height: 6px;
  border-radius: 3px;
  background: #182943;
  margin-top: 8px;
  overflow: hidden;
}
.health-bar-fill { height: 100%; border-radius: 3px; transition: width 0.4s ease; }
.health-bar-fill.idle { width: 100%; background: #1f2f49; }
.health-detail { margin-top: 8px; font-size: 11px; color: #5f7698; }

.panel-section, .bottom-grid { margin-bottom: 16px; }
.section-title { display: flex; align-items: center; gap: 12px; font-size: 13px; font-weight: 600; margin-bottom: 10px; }
.section-title .tiny { font-weight: 400; color: #6f85a5; }
.section-title :deep(.el-link) { margin-left: auto; }
.panel-grid { display: grid; grid-template-columns: repeat(3, 1fr); gap: 12px; }
@media (max-width: 1200px) { .panel-grid { grid-template-columns: repeat(2, 1fr); } }
.mcard { border: 1px solid #1b2c47; border-radius: 10px; padding: 12px 14px; background: #0e1a2e; min-height: 148px; display: flex; flex-direction: column; }
.mcard.wide { grid-column: span 2; }
.mcard.critical { border-color: #6d2a3b; } .mcard.warning { border-color: #6b5224; } .mcard.unknown { border-color: #263a59; }
.mcard-head { display: flex; justify-content: space-between; align-items: center; }
.mcard-title { font-size: 12px; color: #a8bdd9; }
.mcard-value { font-size: 26px; font-weight: 650; margin-top: 6px; font-variant-numeric: tabular-nums; }
.mcard-value small { font-size: 12px; margin-left: 3px; color: #7e96b8; font-weight: 400; }
.spark { width: 100%; height: 52px; margin-top: 4px; }
.mcard-empty { flex: 1; display: flex; align-items: center; font-size: 11px; color: #6f85a5; }
.mcard-foot { display: flex; justify-content: space-between; gap: 12px; font-size: 10px; color: #5f7698; border-top: 1px solid #182943; padding-top: 7px; margin-top: auto; }
.mcard-foot span:first-child { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.empty-state { border: 1px dashed #263a59; border-radius: 10px; padding: 26px; text-align: center; color: #8299ba; display: flex; flex-direction: column; align-items: center; gap: 8px; }
.empty-state p { margin: 0; font-size: 14px; color: #c3d5ec; }
.empty-state span { font-size: 11px; }

.bottom-grid { display: grid; grid-template-columns: 1.7fr 1fr; gap: 12px; }
@media (max-width: 1100px) { .bottom-grid { grid-template-columns: 1fr; } }
.host-panel, .ds-panel { border: 1px solid #1b2c47; border-radius: 10px; padding: 12px 14px; background: #0d182b; }
.host-head, .host-row { display: grid; grid-template-columns: 2fr 0.8fr 0.8fr 0.8fr 0.8fr; gap: 8px; align-items: center; font-size: 12px; padding: 6px 0; border-bottom: 1px solid #172741; }
.host-head { color: #6f85a5; font-size: 11px; }
.host-scroll { max-height: 230px; overflow-y: auto; }
.host-name { display: flex; align-items: center; gap: 6px; overflow: hidden; }
.host-name small { color: #5f7698; font-size: 10px; }
.dot-ok, .dot-bad { width: 6px; height: 6px; border-radius: 50%; flex: 0 0 6px; display: inline-block; }
.dot-ok { background: #3ecf8e; } .dot-bad { background: #f2637b; }
.crit { color: #f2637b; } .warn { color: #f0a44b; } .ok { color: #3ecf8e; } .muted { color: #6f85a5; }
.ds-row { display: flex; align-items: center; gap: 9px; padding: 7px 0; border-bottom: 1px solid #172741; font-size: 12px; }
.ds-dot { width: 7px; height: 7px; border-radius: 50%; }
.ds-dot.ok { background: #3ecf8e; } .ds-dot.bad { background: #f2637b; } .ds-dot.idle { background: #4a5f7f; }
.ds-name { flex: 1; display: flex; flex-direction: column; min-width: 0; }
.ds-name small { color: #5f7698; font-size: 10px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.tiny { font-size: 11px; }
</style>

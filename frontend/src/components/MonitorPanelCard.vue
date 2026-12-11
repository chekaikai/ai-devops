<script setup lang="ts">
/**
 * Grafana 风格的时间序列面板。
 *
 * 所有面板统一按时间轴渲染：底部时间刻度、左侧百分比/数值刻度，
 * bar 用柱状、line 用折线；stat/gauge 仍保留作为可选类型。
 */
import { computed } from 'vue'
import type { MonitorPanel } from '@/lib/types'
import { formatTime } from '@/lib/format'

const props = defineProps<{ panel: MonitorPanel }>()

const palette = ['#73bf69', '#5794f2', '#ff9830', '#f2495c', '#b877d9', '#fade2a', '#8ab8ff']
const seriesList = computed(() => (props.panel.series ?? []).filter((s) => (s.points?.length ?? 0) >= 2))
const isPercent = computed(() => props.panel.unit === '%')

/** 百分比固定 0–100，其它按数据范围取 5 个刻度。 */
const scale = computed(() => {
  if (isPercent.value) return { min: 0, max: 100 }
  const values = seriesList.value.flatMap((s) => s.points.map((p) => p.value)).filter((v) => Number.isFinite(v))
  if (!values.length) return { min: 0, max: 1 }
  let min = Math.min(...values)
  let max = Math.max(...values)
  if (min === max) { min -= 1; max += 1 }
  const pad = (max - min) * 0.08
  return { min: min - pad, max: max + pad }
})

const yTicks = computed(() => {
  const { min, max } = scale.value
  return Array.from({ length: 5 }, (_, i) => {
    const value = max - ((max - min) * i) / 4
    return { value, y: 8 + (96 * i) / 4, label: fmtTick(value) }
  })
})

const xTicks = computed(() => {
  const points = seriesList.value[0]?.points ?? []
  if (points.length < 2) return []
  const indexes = [0, Math.round((points.length - 1) / 3), Math.round(((points.length - 1) * 2) / 3), points.length - 1]
  return indexes.map((idx, i) => ({
    label: timeLabel(points[idx]?.ts),
    pct: i * (100 / 3),
  }))
})

function fmtTick(v: number) {
  if (isPercent.value) return `${Math.round(v)}%`
  if (Math.abs(v) >= 1000) return (v / 1000).toFixed(1) + 'k'
  if (Math.abs(v) >= 10) return v.toFixed(0)
  return v.toFixed(1)
}

function yOf(value: number) {
  const { min, max } = scale.value
  const span = max - min || 1
  return 104 - ((value - min) / span) * 96
}

function barHeight(value: number) {
  const { min } = scale.value
  return Math.max(0.5, ((value - min) / (scale.value.max - min || 1)) * 96)
}

const barWidth = computed(() => {
  const n = Math.max(1, seriesList.value[0]?.points?.length ?? 1)
  const groups = Math.max(1, seriesList.value.length)
  return Math.max(1.2, (308 / n / groups) * 0.72)
})

function barX(pointIndex: number, seriesIndex: number) {
  const n = Math.max(1, seriesList.value[0]?.points?.length ?? 1)
  const groups = Math.max(1, seriesList.value.length)
  const slot = 308 / n
  return 6 + pointIndex * slot + (seriesIndex * slot) / groups + (slot / groups) * 0.14
}

function linePath(seriesIndex: number) {
  const s = seriesList.value[seriesIndex]
  if (!s) return ''
  return s.points.map((p, i) => {
    const x = 6 + (i / (s.points.length - 1)) * 308
    return `${i === 0 ? 'M' : 'L'}${x.toFixed(1)},${yOf(p.value).toFixed(1)}`
  }).join(' ')
}

function areaPath(seriesIndex: number) {
  const d = linePath(seriesIndex)
  return d ? `${d} L314,104 L6,104 Z` : ''
}

function seriesLabel(index: number) {
  const labels = seriesList.value[index]?.labels ?? {}
  for (const key of ['device', 'mountpoint', 'cpu', 'mode', 'host']) if (labels[key]) return labels[key]
  return `series ${index + 1}`
}

function fmtNum(v: number) {
  if (!Number.isFinite(v)) return '—'
  if (Math.abs(v) >= 1000) return (v / 1000).toFixed(1) + 'k'
  if (Math.abs(v) >= 100) return v.toFixed(0)
  return v.toFixed(1)
}

function timeLabel(ts?: string) {
  if (!ts) return ''
  if (/^\d{2}:\d{2}$/.test(ts)) return ts
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ''
  return formatTime(d, { hour: '2-digit', minute: '2-digit' })
}

const valueText = computed(() => {
  const v = props.panel.value ?? 0
  if (!Number.isFinite(v)) return '—'
  return props.panel.unit === '%' ? v.toFixed(1) : fmtNum(v)
})

const hasChart = computed(() => seriesList.value.length > 0)
</script>

<template>
  <article class="gp" :class="[panel.level ?? 'normal', panel.span > 2 ? 'full' : panel.span > 1 ? 'wide' : '']">
    <header class="gp-head">
      <span class="gp-title" :title="panel.title">{{ panel.title }}</span>
      <span class="gp-value">{{ valueText }}<small v-if="panel.unit">{{ panel.unit }}</small></span>
    </header>

    <div class="gp-body">
      <template v-if="panel.kind === 'stat' || panel.kind === 'gauge'">
        <template v-if="panel.kind === 'stat'">
          <div class="gp-stat">{{ valueText }}<small v-if="panel.unit">{{ panel.unit }}</small></div>
          <svg v-if="hasChart" class="gp-spark" viewBox="0 0 320 44" preserveAspectRatio="none">
            <path :d="linePath(0)" fill="none" stroke="var(--mon-accent)" stroke-width="1.6" vector-effect="non-scaling-stroke" />
          </svg>
          <div v-else class="gp-empty">{{ panel.error || '暂无数据点' }}</div>
        </template>
        <svg v-if="panel.kind === 'gauge'" class="gp-gauge" viewBox="0 0 200 120">
          <path d="M30,100 A70,70 0 0 1 170,100" fill="none" stroke="var(--surface-3)" stroke-width="12" stroke-linecap="round" />
          <path d="M30,100 A70,70 0 0 1 170,100" fill="none" :stroke="panel.level === 'critical' ? 'var(--danger)' : panel.level === 'warning' ? 'var(--warn)' : 'var(--ok)'" stroke-width="12" stroke-linecap="round" stroke-dasharray="220" :stroke-dashoffset="220 - 220 * Math.min(100, Math.max(0, panel.value ?? 0)) / 100" />
          <text x="100" y="88" text-anchor="middle" class="gauge-num">{{ valueText }}</text>
          <text x="100" y="106" text-anchor="middle" class="gauge-unit">{{ panel.unit }}</text>
        </svg>
      </template>

      <template v-else>
        <div v-if="hasChart" class="gp-chart-wrap">
          <div class="gp-y-axis">
            <span v-for="t in yTicks" :key="t.label + t.y" :style="{ top: `${((t.y - 8) / 96) * 100}%` }">{{ t.label }}</span>
          </div>
          <svg class="gp-chart" viewBox="0 0 320 112" preserveAspectRatio="none">
            <line v-for="t in yTicks" :key="'g' + t.y" x1="6" x2="314" :y1="t.y" :y2="t.y" class="grid" />
            <g v-if="panel.kind === 'bar'">
              <rect
                v-for="(p, pi) in seriesList[0].points"
                :key="pi"
                :x="barX(pi, 0)"
                :y="yOf(p.value)"
                :width="barWidth"
                :height="barHeight(p.value)"
                :fill="palette[0]"
                rx="1"
              />
            </g>
            <g v-else>
              <path :d="areaPath(0)" :fill="palette[0]" opacity="0.10" />
              <path :d="linePath(0)" fill="none" :stroke="palette[0]" stroke-width="1.6" vector-effect="non-scaling-stroke" />
            </g>
          </svg>
          <div class="gp-x-axis">
            <span v-for="t in xTicks" :key="t.label + t.pct" :style="{ left: `${t.pct}%` }">{{ t.label }}</span>
          </div>
        </div>
        <div v-else class="gp-empty">{{ panel.error || '暂无数据点' }}</div>
      </template>
    </div>

    <footer class="gp-foot">
      <span class="mono" :title="panel.query">{{ panel.query }}</span>
      <span>{{ panel.datasource }}</span>
    </footer>
  </article>
</template>

<style scoped>
.gp {
  border: 1px solid var(--mon-line);
  border-radius: 4px;
  background: var(--mon-panel);
  min-height: 220px;
  min-width: 0;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}
.gp.full { grid-column: 1 / -1; }
.gp.wide { grid-column: span 2; }
.gp.warning { border-color: var(--warn); }
.gp.critical { border-color: var(--danger); }

.gp-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 7px 10px;
  border-bottom: 1px solid var(--mon-line);
  background: var(--surface-2);
}
.gp-title { font-size: 12px; font-weight: 600; color: var(--ink-2); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.gp-value { font-size: 13px; font-weight: 700; color: var(--ink); font-variant-numeric: tabular-nums; }
.gp-value small { margin-left: 2px; font-size: 10px; color: var(--ink-3); font-weight: 400; }

.gp-body { flex: 1; min-height: 0; padding: 8px 10px 4px; display: flex; flex-direction: column; }

.gp-chart-wrap { position: relative; flex: 1; min-height: 150px; padding: 4px 6px 20px 34px; }
.gp-chart { width: 100%; height: 100%; overflow: visible; }
.gp-chart .grid { stroke: var(--mon-line); stroke-width: 1; stroke-dasharray: 2 3; }

.gp-y-axis { position: absolute; left: 0; top: 4px; bottom: 20px; width: 30px; }
.gp-y-axis span { position: absolute; right: 4px; transform: translateY(-50%); font-size: 9px; color: var(--ink-3); white-space: nowrap; }

.gp-x-axis { position: absolute; left: 34px; right: 6px; bottom: 2px; height: 14px; }
.gp-x-axis span { position: absolute; transform: translateX(-50%); font-size: 9px; color: var(--ink-3); white-space: nowrap; }
.gp-x-axis span:first-child { transform: none; }
.gp-x-axis span:last-child { transform: translateX(-100%); }

.gp-stat { font-size: 30px; font-weight: 700; color: var(--ink); font-variant-numeric: tabular-nums; margin: 2px 0 4px; }
.gp-stat small { margin-left: 3px; font-size: 11px; color: var(--ink-3); font-weight: 400; }
.gp-spark { width: 100%; height: 48px; margin-top: auto; }

.gp-gauge { width: 100%; height: 150px; }
.gauge-num { font-size: 26px; font-weight: 700; fill: var(--ink); }
.gauge-unit { font-size: 10px; fill: var(--ink-3); }

.gp-empty { flex: 1; display: flex; align-items: center; justify-content: center; font-size: 11px; color: var(--ink-3); }

.gp-foot {
  display: flex;
  justify-content: space-between;
  gap: 10px;
  padding: 5px 10px 7px;
  font-size: 9px;
  color: var(--ink-3);
  border-top: 1px solid var(--mon-line);
  min-width: 0;
}
.gp-foot span:first-child { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.gp-foot span:last-child { flex: 0 0 auto; }
</style>

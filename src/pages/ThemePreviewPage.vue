<script setup lang="ts">
/**
 * 主题色彩预览（路线 A）：保留 Element Plus，用一套设计 token 驱动
 * 主色、侧边栏、按钮、标签与表格。这里只做“看效果、选色板”，
 * 不直接修改全局主题，避免选型阶段影响现有页面。
 */
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'

const { t } = useI18n()

type Mode = 'light' | 'dark'
const mode = ref<Mode>('light')

interface Palette {
  key: string
  name: string
  brand: string
  desc: string
}

const palettes: Palette[] = [
  { key: 'graphite', name: '石墨蓝', brand: '#3b82f6', desc: '稳重、默认推荐' },
  { key: 'ocean', name: '深海青', brand: '#0ea5e9', desc: '清爽、偏科技' },
  { key: 'emerald', name: '翡翠绿', brand: '#10b981', desc: '健康、运维感' },
  { key: 'amber', name: '琥珀橙', brand: '#f59e0b', desc: '活力、告警强调' },
  { key: 'rose', name: '玫瑰红', brand: '#f43f5e', desc: '风险、强提醒' },
  { key: 'violet', name: '紫罗兰', brand: '#8b5cf6', desc: '未来感、偏 AI' },
  { key: 'slate', name: '中性灰', brand: '#64748b', desc: '低饱和、耐看' },
]

const levels = computed(() => {
  const dark = mode.value === 'dark'
  return (brand: string) => {
    // 50 / 100 / 400 / 500 / 600 / 700
    return [
      dark ? mix(brand, '#0b1220', 0.86) : mix(brand, '#ffffff', 0.92),
      dark ? mix(brand, '#0b1220', 0.74) : mix(brand, '#ffffff', 0.84),
      mix(brand, dark ? '#000000' : '#ffffff', 0.25),
      brand,
      mix(brand, '#000000', 0.16),
      mix(brand, '#000000', 0.3),
    ]
  }
})

function paletteStyle(p: Palette) {
  const dark = mode.value === 'dark'
  const brand = p.brand
  const soft = dark ? rgba(brand, 0.2) : mix(brand, '#ffffff', 0.9)
  const sideFrom = dark ? mix(brand, '#0b1220', 0.72) : mix(brand, '#ffffff', 0.87)
  const sideTo = dark ? mix(brand, '#0b1220', 0.9) : mix(brand, '#ffffff', 0.96)
  return {
    '--p-brand': brand,
    '--p-soft': soft,
    '--p-hover': dark ? rgba(brand, 0.16) : mix(brand, '#ffffff', 0.86),
    '--p-side-bg': `linear-gradient(180deg, ${sideFrom} 0%, ${sideTo} 55%, ${sideFrom} 100%)`,
    '--p-side-active': dark ? rgba(brand, 0.26) : mix(brand, '#ffffff', 0.84),
    '--p-side-text': dark ? '#cbd5e1' : '#4b5563',
    '--p-on-brand': '#ffffff',
    '--p-ink': dark ? '#e7edf7' : '#0f172a',
    '--p-ink-2': dark ? '#c2cee0' : '#475467',
    '--p-ink-3': dark ? '#8799b5' : '#8492a6',
    '--p-line': dark ? '#1e2b43' : '#e5e9f0',
    '--p-surface': dark ? '#101a2b' : '#ffffff',
    '--p-surface-2': dark ? '#16223a' : '#f6f8fc',
    '--p-bg': dark ? '#0a1120' : '#f5f7fa',
    '--p-ok': dark ? '#34d399' : '#16a34a',
    '--p-warn': dark ? '#fbbf24' : '#d97706',
    '--p-danger': dark ? '#f87171' : '#dc2626',
  }
}

function mix(base: string, target: string, weight: number) {
  const a = hexToRgb(base)
  const b = hexToRgb(target)
  const r = Math.round(a.r * (1 - weight) + b.r * weight)
  const g = Math.round(a.g * (1 - weight) + b.g * weight)
  const bl = Math.round(a.b * (1 - weight) + b.b * weight)
  return `#${[r, g, bl].map((v) => v.toString(16).padStart(2, '0')).join('')}`
}

function rgba(hex: string, alpha: number) {
  const { r, g, b } = hexToRgb(hex)
  return `rgba(${r}, ${g}, ${b}, ${alpha})`
}

function hexToRgb(hex: string) {
  const value = hex.replace('#', '')
  return {
    r: parseInt(value.slice(0, 2), 16),
    g: parseInt(value.slice(2, 4), 16),
    b: parseInt(value.slice(4, 6), 16),
  }
}
</script>

<template>
  <div class="theme-preview">
    <header class="pv-head">
      <div>
        <h1>{{ t('themePreview.title') }}</h1>
        <p>{{ t('themePreview.desc') }}</p>
      </div>
      <div class="pv-mode">
        <span>{{ t('themePreview.previewMode') }}</span>
        <el-radio-group v-model="mode" size="small">
          <el-radio-button value="light">{{ t('themePreview.light') }}</el-radio-button>
          <el-radio-button value="dark">{{ t('themePreview.dark') }}</el-radio-button>
        </el-radio-group>
      </div>
    </header>

    <div class="pv-grid">
      <section v-for="p in palettes" :key="p.key" class="pv-card" :style="paletteStyle(p)">
        <header class="pv-card-head">
          <div>
            <strong>{{ p.name }}</strong>
            <span class="pv-desc">{{ p.desc }}</span>
          </div>
          <code class="pv-hex">{{ p.brand }}</code>
        </header>

        <div class="pv-body">
          <aside class="pv-side">
            <div class="pv-logo"><span class="pv-logo-mark">O</span>devops</div>
            <div class="pv-menu-item">{{ t('themePreview.sampleDashboard') }}</div>
            <div class="pv-menu-item active">{{ t('themePreview.sampleServices') }}</div>
            <div class="pv-menu-item">{{ t('themePreview.sampleK8s') }}</div>
            <div class="pv-menu-item">{{ t('themePreview.sampleApprovals') }}</div>
          </aside>

          <div class="pv-main">
            <div class="pv-kpis">
              <div class="pv-kpi">
                <span>{{ t('themePreview.sampleKpi') }}</span>
                <strong>128</strong>
                <em>+12.6%</em>
              </div>
              <div class="pv-kpi">
                <span>{{ t('themePreview.sampleKpi2') }}</span>
                <strong>99.2%</strong>
                <em class="ok">SLA</em>
              </div>
            </div>

            <div class="pv-actions">
              <button type="button" class="pv-btn primary">{{ t('themePreview.samplePrimary') }}</button>
              <button type="button" class="pv-btn">{{ t('themePreview.sampleSecondary') }}</button>
              <span class="pv-link">{{ t('themePreview.sampleLink') }}</span>
              <span class="pv-tag ok">{{ t('themePreview.sampleOk') }}</span>
              <span class="pv-tag warn">{{ t('themePreview.sampleWarn') }}</span>
              <span class="pv-tag danger">{{ t('themePreview.sampleDanger') }}</span>
            </div>

            <div class="pv-table">
              <div class="pv-row head">
                <span>{{ t('themePreview.sampleService') }}</span>
                <span>{{ t('themePreview.sampleStatus') }}</span>
                <span>{{ t('themePreview.sampleTime') }}</span>
              </div>
              <div class="pv-row">
                <span>hello-docker</span>
                <span class="pv-tag ok">{{ t('themePreview.sampleOk') }}</span>
                <span class="muted">21:42:10</span>
              </div>
              <div class="pv-row">
                <span>hello-backend</span>
                <span class="pv-tag warn">{{ t('themePreview.sampleWarn') }}</span>
                <span class="muted">21:38:02</span>
              </div>
              <div class="pv-row">
                <span>nginx</span>
                <span class="pv-tag danger">{{ t('themePreview.sampleDanger') }}</span>
                <span class="muted">20:59:47</span>
              </div>
            </div>

            <div class="pv-bars">
              <div><span style="width: 78%"></span><b>78%</b></div>
              <div><span class="soft" style="width: 46%"></span><b>46%</b></div>
            </div>
          </div>
        </div>

        <footer class="pv-levels">
          <span v-for="(c, i) in levels(p.brand)" :key="i" class="pv-level" :style="{ background: c }"></span>
        </footer>
      </section>
    </div>

    <footer class="pv-foot">{{ t('themePreview.foot') }}</footer>
  </div>
</template>

<style scoped>
.theme-preview {
  padding: 22px 24px 30px;
  min-height: calc(100vh - 56px);
  background: var(--bg);
}

.pv-head {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: 18px;
  margin-bottom: 18px;
}

.pv-head h1 {
  margin: 0 0 4px;
  font-size: 20px;
  color: var(--ink);
}

.pv-head p {
  margin: 0;
  color: var(--ink-3);
  font-size: 12.5px;
}

.pv-mode {
  display: flex;
  align-items: center;
  gap: 10px;
  font-size: 12px;
  color: var(--ink-3);
}

.pv-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 18px;
}

@media (max-width: 1200px) {
  .pv-grid { grid-template-columns: 1fr; }
}

.pv-card {
  border: 1px solid var(--p-line);
  border-radius: 14px;
  background: var(--p-bg);
  color: var(--p-ink);
  overflow: hidden;
  box-shadow: 0 10px 30px rgba(15, 23, 42, 0.08);
}

.pv-card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 12px 14px;
  border-bottom: 1px solid var(--p-line);
  background: var(--p-surface);
}

.pv-card-head strong {
  font-size: 14px;
  color: var(--p-ink);
}

.pv-desc {
  margin-left: 8px;
  font-size: 11px;
  color: var(--p-ink-3);
}

.pv-hex {
  padding: 2px 7px;
  border-radius: 6px;
  background: var(--p-soft);
  color: var(--p-brand);
  font-size: 11px;
}

.pv-body {
  display: flex;
  min-height: 250px;
}

.pv-side {
  width: 134px;
  flex: 0 0 134px;
  padding: 12px 8px;
  background: var(--p-side-bg);
  border-right: 1px solid var(--p-line);
}

.pv-logo {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 2px 6px 12px;
  font-size: 12px;
  font-weight: 700;
  color: var(--p-ink);
}

.pv-logo-mark {
  width: 18px;
  height: 18px;
  display: grid;
  place-items: center;
  border-radius: 5px;
  background: var(--p-brand);
  color: var(--p-on-brand);
  font-size: 10px;
}

.pv-menu-item {
  padding: 6px 8px;
  border-radius: 6px;
  font-size: 11px;
  color: var(--p-side-text);
}

.pv-menu-item.active {
  background: var(--p-side-active);
  color: var(--p-brand);
  font-weight: 600;
}

.pv-main {
  flex: 1;
  min-width: 0;
  padding: 12px 14px;
  display: flex;
  flex-direction: column;
  gap: 10px;
  background: var(--p-surface);
}

.pv-kpis {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
}

.pv-kpi {
  padding: 8px 10px;
  border: 1px solid var(--p-line);
  border-radius: 8px;
  background: var(--p-surface-2);
}

.pv-kpi span { display: block; font-size: 10.5px; color: var(--p-ink-3); }
.pv-kpi strong { display: block; margin-top: 2px; font-size: 20px; color: var(--p-ink); }
.pv-kpi em { font-style: normal; font-size: 10px; color: var(--p-brand); }
.pv-kpi em.ok { color: var(--p-ok); }

.pv-actions { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }

.pv-btn {
  padding: 5px 12px;
  border: 1px solid var(--p-line);
  border-radius: 6px;
  background: var(--p-surface);
  color: var(--p-ink-2);
  font-size: 11.5px;
  cursor: pointer;
}

.pv-btn.primary {
  border-color: var(--p-brand);
  background: var(--p-brand);
  color: var(--p-on-brand);
}

.pv-link { color: var(--p-brand); font-size: 11.5px; }

.pv-tag {
  padding: 1px 7px;
  border-radius: 10px;
  font-size: 10.5px;
  white-space: nowrap;
}

.pv-tag.ok { background: color-mix(in srgb, var(--p-ok) 16%, transparent); color: var(--p-ok); }
.pv-tag.warn { background: color-mix(in srgb, var(--p-warn) 16%, transparent); color: var(--p-warn); }
.pv-tag.danger { background: color-mix(in srgb, var(--p-danger) 16%, transparent); color: var(--p-danger); }

.pv-table {
  border: 1px solid var(--p-line);
  border-radius: 8px;
  overflow: hidden;
}

.pv-row {
  display: grid;
  grid-template-columns: 1.4fr 0.8fr 0.8fr;
  gap: 8px;
  align-items: center;
  padding: 6px 10px;
  font-size: 11px;
  color: var(--p-ink-2);
  border-top: 1px solid var(--p-line);
}

.pv-row.head {
  border-top: none;
  background: var(--p-surface-2);
  color: var(--p-ink-3);
  font-size: 10.5px;
}

.pv-row .muted { color: var(--p-ink-3); }

.pv-bars { display: flex; flex-direction: column; gap: 6px; }
.pv-bars > div { display: flex; align-items: center; gap: 8px; font-size: 10.5px; color: var(--p-ink-3); }
.pv-bars span { height: 5px; border-radius: 4px; background: var(--p-brand); display: block; }
.pv-bars span.soft { background: color-mix(in srgb, var(--p-brand) 40%, transparent); }

.pv-levels {
  display: flex;
  gap: 0;
  border-top: 1px solid var(--p-line);
}

.pv-level { flex: 1; height: 18px; }

.pv-foot {
  margin-top: 16px;
  font-size: 12px;
  color: var(--ink-3);
  text-align: center;
}
</style>

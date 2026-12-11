/**
 * 平台主题（路线 A）：明暗模式 + 一套设计 token 色板。
 *
 * - 色板负责主色、Element Plus 主色、侧边栏和图表强调色；
 * - 明暗模式只决定底色/表面/文字等中性色，由 styles.css 的 token 负责；
 * - index.html 里有一段内联脚本负责首帧挂 `dark`，避免闪白。
 */

export type Theme = 'light' | 'dark'

export const THEME_STORAGE_KEY = 'layout.theme'
export const PALETTE_STORAGE_KEY = 'layout.palette'
export const CUSTOM_BRAND_KEY = 'layout.customBrand'

export type PaletteKey =
  | 'graphite'
  | 'ocean'
  | 'emerald'
  | 'amber'
  | 'rose'
  | 'violet'
  | 'slate'
  | 'custom'

export interface PalettePreset {
  key: PaletteKey
  labelKey: string
  brand: string
}

/** 7 套经过挑选的色板：每套只定义一个主色，其余色阶由它派生。 */
export const PALETTES: PalettePreset[] = [
  { key: 'graphite', labelKey: 'layout.paletteGraphite', brand: '#3b82f6' },
  { key: 'ocean', labelKey: 'layout.paletteOcean', brand: '#0ea5e9' },
  { key: 'emerald', labelKey: 'layout.paletteEmerald', brand: '#10b981' },
  { key: 'amber', labelKey: 'layout.paletteAmber', brand: '#f59e0b' },
  { key: 'rose', labelKey: 'layout.paletteRose', brand: '#f43f5e' },
  { key: 'violet', labelKey: 'layout.paletteViolet', brand: '#8b5cf6' },
  { key: 'slate', labelKey: 'layout.paletteSlate', brand: '#64748b' },
]

/** 兼容旧版皮肤键：升级后自动映射到新色板。 */
const LEGACY_SKIN_MAP: Record<string, PaletteKey> = {
  default: 'graphite',
  classic: 'graphite',
  gray: 'slate',
  dark: 'graphite',
  green: 'emerald',
  gem: 'ocean',
}

export function getTheme(): Theme {
  try {
    const saved = localStorage.getItem(THEME_STORAGE_KEY)
    if (saved === 'light' || saved === 'dark') return saved
  } catch {
    // ignore
  }
  return 'light'
}

export function getPalette(): PaletteKey {
  try {
    const saved = localStorage.getItem(PALETTE_STORAGE_KEY)
    if (saved && (saved === 'custom' || PALETTES.some((p) => p.key === saved))) {
      return saved as PaletteKey
    }
    const legacy = localStorage.getItem('layout.skin')
    if (legacy && LEGACY_SKIN_MAP[legacy]) return LEGACY_SKIN_MAP[legacy]
  } catch {
    // ignore
  }
  return 'graphite'
}

export function getCustomBrand(): string {
  try {
    return normalizeHex(localStorage.getItem(CUSTOM_BRAND_KEY) || '#3b82f6')
  } catch {
    return '#3b82f6'
  }
}

/**
 * 应用主题：同时落明暗模式、主色 token、Element Plus 色阶和侧边栏。
 * 必须在 DOM 已就绪时调用（main.ts / AppLayout onMounted）。
 */
export function applyPalette(
  palette: PaletteKey = getPalette(),
  theme: Theme = getTheme(),
  customBrand = getCustomBrand(),
) {
  const dark = theme === 'dark'
  const brand = palette === 'custom' ? normalizeHex(customBrand) : (PALETTES.find((p) => p.key === palette)?.brand ?? '#3b82f6')
  const soft = dark ? rgba(brand, 0.18) : mix(brand, '#ffffff', 0.9)

  document.documentElement.classList.toggle('dark', dark)

  const root = document.documentElement.style
  root.setProperty('--brand', brand)
  root.setProperty('--brand-soft', soft)
  root.setProperty('--el-color-primary', brand)
  root.setProperty('--el-color-primary-light-3', mix(brand, dark ? '#000000' : '#ffffff', 0.3))
  root.setProperty('--el-color-primary-light-5', mix(brand, dark ? '#000000' : '#ffffff', 0.5))
  root.setProperty('--el-color-primary-light-7', mix(brand, dark ? '#000000' : '#ffffff', 0.7))
  root.setProperty('--el-color-primary-light-8', mix(brand, dark ? '#000000' : '#ffffff', 0.8))
  root.setProperty('--el-color-primary-light-9', mix(brand, dark ? '#000000' : '#ffffff', 0.9))
  root.setProperty('--el-color-primary-dark-2', mix(brand, '#000000', 0.2))

  // 大屏页面（平台监控 / 业务观测）统一取这两个变量。
  root.setProperty('--skin-accent', brand)
  root.setProperty('--skin-accent-soft', soft)

  // 页面底色交给 styles.css 的明暗 token；这里不再用主色覆盖，避免整页偏色。
  root.removeProperty('--bg')

  applySidebar(brand, dark)

  try {
    localStorage.setItem(THEME_STORAGE_KEY, theme)
    localStorage.setItem(PALETTE_STORAGE_KEY, palette)
    localStorage.setItem(CUSTOM_BRAND_KEY, brand)
  } catch {
    // ignore
  }
}

/** 侧边栏配色全部走 CSS 变量（见 AppLayout.vue），JS 不再注入。 */
function applySidebar(_brand: string, _dark: boolean) {
  const sidebar = document.querySelector('.sidebar') as HTMLElement | null
  if (!sidebar) return
  const keys = [
    '--sb-bg', '--sb-border', '--sb-line', '--sb-hover', '--sb-active-bg', '--sb-active-text',
    '--sb-opened-bg', '--sb-opened-text', '--sb-text', '--sb-icon', '--sb-tool', '--sb-tool-hover',
    '--sb-tool-hover-bg', '--sb-tool-border', '--sb-trigger-bg', '--sb-trigger-hover',
    '--sb-trigger-border', '--sb-logo-bg', '--sb-logo-text', '--sb-logo-sub', '--sb-avatar-bg',
    '--sb-avatar-color',
  ]
  for (const key of keys) sidebar.style.removeProperty(key)
}

function normalizeHex(value: string): string {
  const hex = value.trim()
  return /^#[0-9a-fA-F]{6}$/.test(hex) ? hex : '#3b82f6'
}

function rgba(hex: string, alpha: number): string {
  const { r, g, b } = hexToRgb(hex)
  return `rgba(${r}, ${g}, ${b}, ${alpha})`
}

function mix(base: string, target: string, weight: number): string {
  const a = hexToRgb(base)
  const b = hexToRgb(target)
  const r = Math.round(a.r * (1 - weight) + b.r * weight)
  const g = Math.round(a.g * (1 - weight) + b.g * weight)
  const bl = Math.round(a.b * (1 - weight) + b.b * weight)
  return `#${[r, g, bl].map((v) => v.toString(16).padStart(2, '0')).join('')}`
}

function hexToRgb(hex: string): { r: number; g: number; b: number } {
  const value = normalizeHex(hex).slice(1)
  return {
    r: parseInt(value.slice(0, 2), 16),
    g: parseInt(value.slice(2, 4), 16),
    b: parseInt(value.slice(4, 6), 16),
  }
}

import { createI18n } from 'vue-i18n'
import zh from './zh'
import zhTW from './zh-TW'
import en from './en'

export const SUPPORTED_LOCALES = ['zh', 'zh-TW', 'en'] as const
export type Locale = (typeof SUPPORTED_LOCALES)[number]

/** localStorage 里的语言键；locale store 与启动初始化共用。 */
export const LOCALE_STORAGE_KEY = 'platform-locale'

/** 首屏就按已保存的语言渲染，避免英文用户先闪一下中文。 */
function initialLocale(): Locale {
  try {
    const saved = localStorage.getItem(LOCALE_STORAGE_KEY)
    if (saved === 'zh' || saved === 'zh-TW' || saved === 'en') return saved
  } catch {
    // localStorage 不可用（隐私模式等），退回中文。
  }
  return 'zh'
}

export const i18n = createI18n({
  legacy: false, // 使用 Composition API 模式
  locale: initialLocale(),
  fallbackLocale: 'zh',
  messages: { zh, 'zh-TW': zhTW, en },
})

/** 切换全局语言。Element Plus 组件文案在 main.ts 里跟随这个状态刷新。 */
export function setGlobalLocale(locale: Locale) {
  i18n.global.locale.value = locale
}

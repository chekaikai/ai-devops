import { createI18n } from 'vue-i18n'
import zh from './zh'
import en from './en'

export const SUPPORTED_LOCALES = ['zh', 'en'] as const
export type Locale = (typeof SUPPORTED_LOCALES)[number]

export const i18n = createI18n({
  legacy: false, // 使用 Composition API 模式
  locale: 'zh',
  fallbackLocale: 'zh',
  messages: { zh, en },
})

/** 切换全局语言。Element Plus 组件文案在 main.ts 里跟随这个状态刷新。 */
export function setGlobalLocale(locale: Locale) {
  i18n.global.locale.value = locale
}

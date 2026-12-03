import { defineStore } from 'pinia'
import { ref } from 'vue'
import { LOCALE_STORAGE_KEY, type Locale } from '@/i18n'

export type { Locale }

const STORAGE_KEY = LOCALE_STORAGE_KEY

/**
 * 界面语言状态。
 *
 * 语言持久化策略：localStorage 兜底（登录页也能用）+ 后端 settings 的 language 键优先。
 * 后端 language 值存「中文」/「English」，这里映射成 zh / en。
 */
export const useLocaleStore = defineStore('locale', () => {
  const locale = ref<Locale>(loadInitial())

  function loadInitial(): Locale {
    try {
      const saved = localStorage.getItem(STORAGE_KEY)
      if (saved === 'zh' || saved === 'zh-TW' || saved === 'en') return saved
    } catch {
      // localStorage 不可用（隐私模式等），退回中文。
    }
    return 'zh'
  }

  function setLocale(next: Locale) {
    locale.value = next
    try {
      localStorage.setItem(STORAGE_KEY, next)
    } catch {
      // 忽略存储失败，至少本次会话内生效。
    }
  }

  /** 从后端 settings 的 language 字段（「中文」/「English」）同步语言。 */
  function applyFromSetting(value: string) {
    const mapped: Locale =
      value === 'English' ? 'en' : (value === '繁體中文' || value === '繁体中文' ? 'zh-TW' : 'zh')
    setLocale(mapped)
  }

  return { locale, setLocale, applyFromSetting }
})

<script setup lang="ts">
import { computed, watch, watchEffect } from 'vue'
import { useI18n } from 'vue-i18n'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import en from 'element-plus/es/locale/lang/en'
import { useLocaleStore } from '@/stores/locale'
import { setGlobalLocale } from '@/i18n'
import { request } from '@/lib/api'
import { syncDocumentTitle } from '@/router'
import type { SettingsView } from '@/lib/types'

const { locale } = useI18n()
const localeStore = useLocaleStore()

// 让 vue-i18n 跟随 store 的语言。
watchEffect(() => {
  setGlobalLocale(localeStore.locale)
})

// Element Plus 组件文案跟随当前语言。
const elLocale = computed(() => (locale.value === 'en' ? en : zhCn))

// 切语言后浏览器标题也要跟着变，不必等下一次路由跳转。
watch(locale, () => syncDocumentTitle())

// 启动时尝试从后端 settings 读取语言（登录后 settings 接口才可访问），
// 读取成功则覆盖 localStorage 里的值，保证多端一致。
;(async () => {
  try {
    const data = await request<SettingsView>('/api/settings')
    const lang = data.groups
      .flatMap((g) => g.fields)
      .find((f) => f.key === 'language')?.value
    if (lang) localeStore.applyFromSetting(lang)
  } catch {
    // 未登录或接口不可用时忽略，沿用 localStorage 的语言。
  }
})()
</script>

<template>
  <el-config-provider :locale="elLocale">
    <router-view />
  </el-config-provider>
</template>

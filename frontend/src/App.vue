<script setup lang="ts">
import { computed, watch, watchEffect } from 'vue'
import { useI18n } from 'vue-i18n'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import zhTw from 'element-plus/es/locale/lang/zh-tw'
import en from 'element-plus/es/locale/lang/en'
import { useLocaleStore } from '@/stores/locale'
import { setGlobalLocale } from '@/i18n'
import { syncDocumentTitle } from '@/router'

const { locale } = useI18n()
const localeStore = useLocaleStore()

const HTML_LANG: Record<string, string> = { zh: 'zh-CN', 'zh-TW': 'zh-TW', en: 'en' }

// 让 vue-i18n 跟随 store 的语言，同时同步 <html lang>（无障碍 / SEO）。
watchEffect(() => {
  setGlobalLocale(localeStore.locale)
  document.documentElement.lang = HTML_LANG[localeStore.locale] ?? 'zh-CN'
})

// Element Plus 组件文案跟随当前语言。
const elLocale = computed(() => (locale.value === 'en' ? en : locale.value === 'zh-TW' ? zhTw : zhCn))

// 切语言后浏览器标题也要跟着变，不必等下一次路由跳转。
watch(locale, () => syncDocumentTitle())
</script>

<template>
  <el-config-provider :locale="elLocale">
    <router-view />
  </el-config-provider>
</template>

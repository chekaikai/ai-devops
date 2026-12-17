<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { ElMessage } from 'element-plus'
import { useAuthStore } from '@/stores/auth'

import { useLocaleStore } from '@/stores/locale'
import { User, Lock, ArrowRight, ArrowDown } from '@element-plus/icons-vue'

const languages = { zh: '简体中文', 'zh-TW': '繁體中文', en: 'English' }
const language = useLocaleStore()
const { t } = useI18n()
const router = useRouter()
const route = useRoute()
const auth = useAuthStore()

const REMEMBER_KEY = 'pcxx.remembered-account'

// 记住账号：只持久化账号名（明文），绝不存密码。密码仍由 httpOnly refresh cookie 兜底。
const form = reactive({
  account: localStorage.getItem(REMEMBER_KEY) ?? '',
  password: '',
  remember: !!localStorage.getItem(REMEMBER_KEY),
})
const loading = ref(false)
const error = ref('')
watch(() => language.locale, () => { error.value = '' })

async function submit() {
  if (loading.value) return
  error.value = ''
  if (!form.account.trim() || !form.password) {
    error.value = t('login.accountRequired')
    return
  }

  loading.value = true
  try {
    await auth.login(form.account.trim(), form.password)
    if (form.remember) {
      localStorage.setItem(REMEMBER_KEY, form.account.trim())
    } else {
      localStorage.removeItem(REMEMBER_KEY)
    }
    ElMessage.success(`${t('login.welcomeBack')}${auth.user?.name ?? ''}`)
    const redirect = (route.query.redirect as string | undefined) ?? '/'
    router.push(redirect)
  } catch (e) {
    error.value = e instanceof Error ? e.message : t('login.loginFailed')
  } finally {
    loading.value = false
  }
}
</script>

<template>
  <main class="login">
    <svg class="waves" viewBox="0 0 1440 900" preserveAspectRatio="none" aria-hidden="true">
      <defs>
        <linearGradient id="silk" x2="1" y2="0">
          <stop stop-color="#52cfff" />
          <stop offset=".23" stop-color="#307aff" />
          <stop offset=".5" stop-color="#425bff" stop-opacity=".26" />
          <stop offset=".76" stop-color="#7073ff" />
          <stop offset="1" stop-color="#97baff" />
        </linearGradient>
      </defs>
      <g fill="none" stroke="url(#silk)">
        <path v-for="i in 68" :key="i" :opacity=".58 - i * .0078"
          :d="`M-20 ${404+i*6} C260 ${465-i*1.8} 330 ${790+i*3} 730 ${786+i*1.6} S1210 ${310+i*7} 1460 ${365+i*3}`" />
        <path v-for="i in 42" :key="'back'+i" :opacity=".27 - i * .006"
          :d="`M-20 ${586-i*4} C270 ${310+i*8} 398 890 810 ${830+i*2} S1240 ${580-i*4} 1460 ${511+i*6}`" />
      </g>
    </svg>

    <header>
      <div class="brand">
        <svg width="36" height="36" viewBox="0 0 36 36" fill="none" aria-hidden="true">
          <path d="M1 30 15 5a3.5 3.5 0 0 1 6 0l4 7-10 18Z" fill="#5387ff"/>
          <path d="M15 5a3.5 3.5 0 0 1 6 0l14 25h-9L13.5 7.7Z" fill="#92dfff"/>
          <path d="M15 30h11l-5.5-10Z" fill="#2850c8"/>
        </svg>
        AI-DevOps
      </div>
      <el-dropdown trigger="click" @command="language.setLocale">
        <button class="language" type="button">
          <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" aria-hidden="true">
            <circle cx="12" cy="12" r="9.5"/><ellipse cx="12" cy="12" rx="4" ry="9.5"/><path d="M3 12h18"/>
          </svg>
          {{ languages[language.locale] }} <el-icon><ArrowDown /></el-icon>
        </button>
        <template #dropdown>
          <el-dropdown-menu>
            <el-dropdown-item v-for="(label, code) in languages" :key="code" :command="code">{{ label }}</el-dropdown-item>
          </el-dropdown-menu>
        </template>
      </el-dropdown>
    </header>

    <form @submit.prevent="submit">
      <h1>{{ t('login.greeting') }}</h1>
      <p>{{ t('login.signInTo') }}</p>
      <label for="account">{{ t('login.accountPlaceholder') }}</label>
      <el-input id="account" v-model="form.account" :prefix-icon="User" :placeholder="t('login.enterAccount')" autocomplete="username" />
      <label for="password">{{ t('login.password') }}</label>
      <el-input id="password" v-model="form.password" :prefix-icon="Lock" type="password" show-password
        :placeholder="t('login.enterPassword')" autocomplete="current-password" />
      <div class="options">
        <el-checkbox v-model="form.remember">{{ t('login.remember') }}</el-checkbox>
        <el-popover trigger="click" placement="top-end" :width="220" :content="t('login.resetHelp')">
          <template #reference><button type="button" class="help">{{ t('login.forgot') }}</button></template>
        </el-popover>
      </div>
      <div v-if="error" role="alert">{{ error }}</div>
      <el-button native-type="submit" class="submit" type="primary" :loading="loading">
        {{ t('login.submit') }} <el-icon v-if="!loading"><ArrowRight /></el-icon>
      </el-button>
    </form>
    <footer>© {{ new Date().getFullYear() }} AI-DevOps</footer>
  </main>
</template>

<style scoped>
.login {
  isolation: isolate;
  position: relative;
  display: grid;
  grid-template-rows: 1fr auto 1fr;
  min-height: 100vh;
  min-height: 100svh;
  color: #f8faff;
  background:
    radial-gradient(ellipse 42% 30% at 0 60%, #1353bf8a, transparent),
    radial-gradient(ellipse 38% 34% at 100% 57%, #3e44cba1, transparent),
    radial-gradient(ellipse 65% 68% at 50% 102%, #102969, transparent),
    #060d20;
}
.login::before, .login::after {
  content: "";
  position: absolute;
  inset: 0;
  z-index: -2;
  pointer-events: none;
}
.login::before {
  background:
    radial-gradient(ellipse 47% 43% at 32% -6%, #206bdb52, transparent),
    radial-gradient(ellipse 43% 40% at 77% 4%, #5542c737, transparent);
}
.login::after {
  background: url('../assets/login-sky.svg') center top repeat;
  mask-image: radial-gradient(ellipse 235px 270px at center, transparent 60%, black 100%),
    linear-gradient(black 32%, transparent 65%);
  mask-composite: intersect;
}
.waves { position: absolute; inset: 0; width: 100%; height: 100%; z-index: -1; pointer-events: none; }
header, .brand, .language, .options { display: flex; align-items: center; }
header, .options { justify-content: space-between; }
header { align-self: start; padding: 32px 4%; }
.brand { gap: 10px; font-size: 21px; letter-spacing: -.7px; font-weight: 650; }
button { cursor: pointer; font: inherit; background: transparent; border: 0; padding: 6px 0; }
.language { color: #c1cde4; gap: 8px; font-size: 13px; }
.language:hover, .help:hover { color: white; }
form { width: min(376px, 86vw); margin: 24px auto; }
h1 { margin: 0; font-size: 36px; font-weight: 600; line-height: 1.3; letter-spacing: .02em; text-align: center; }
p { margin: 12px 0 38px; text-align: center; color: #a0aec9; font-size: 15px; }
label { display: block; margin: 22px 0 10px; font-size: 14px; color: #dee6f7; }
form :deep(.el-input__wrapper) {
  padding: 0 16px;
  height: 50px;
  border-radius: 10px;
  background: #121d35;
  box-shadow: inset 0 0 0 1px #31405e;
}
form :deep(.el-input__wrapper:hover) { box-shadow: inset 0 0 0 1px #516589; }
form :deep(.el-input__wrapper.is-focus) { box-shadow: inset 0 0 0 1px #719dff, 0 0 0 3px #407eff24; }
form :deep(.el-input__inner) { color: white; caret-color: #80aeff; }
form :deep(.el-input__inner::placeholder) { color: #8594b1; }
form :deep(.el-input__icon) { color: #9aaac7; font-size: 17px; }
.options { margin: 14px 0 24px; }
.options :deep(.el-checkbox__label) { color: #c0cce2; font-size: 13px; }
.options :deep(.el-checkbox__inner) { border-radius: 4px; }
.options :deep(.el-checkbox__input:not(.is-checked) .el-checkbox__inner) { background: transparent; border-color: #74839e; }
.help { color: #8fb5ff; font-size: 13px; }
[role=alert] { color: #ffabab; margin-bottom: 16px; overflow-wrap: anywhere; }
.submit.el-button {
  width: 100%; height: 50px; border: 0; border-radius: 10px; color: white;
  background: #386df1; font-size: 16px; font-weight: 600; box-shadow: 0 8px 28px #1746bf38;
}
.submit.el-button:hover { background: #487dfc; }
.submit .el-icon { margin-left: 10px; }
footer { align-self: end; text-align: center; padding: 28px; font-size: 12px; color: #96a8ca; }
@media (max-width: 760px) {
  header { padding: 20px 6%; }
  .brand { font-size: 18px; gap: 6px; }
  .brand svg { width: 29px; }
  h1 { font-size: 30px; }
  .login::after { background-position: -60px top; mask-image: linear-gradient(black, transparent 40%); }
  .waves { top: auto; height: 32%; opacity: .55; }
  .login { background: linear-gradient(#060d20 56%, #0d2151); }
}
</style>

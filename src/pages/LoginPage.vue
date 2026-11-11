<script setup lang="ts">
import { reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { ElMessage } from 'element-plus'
import { useAuthStore } from '@/stores/auth'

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

async function submit() {
  error.value = ''
  if (!form.account || !form.password) {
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
  <div class="login">
    <!-- 背景装饰：网格 + 发光粒子 -->
    <div class="bg-decor">
      <span class="grid"></span>
      <span class="particle p1"></span>
      <span class="particle p2"></span>
      <span class="particle p3"></span>
      <span class="particle p4"></span>
      <span class="particle p5"></span>
      <span class="particle p6"></span>
      <span class="particle p7"></span>
      <span class="particle p8"></span>
      <span class="glow g1"></span>
      <span class="glow g2"></span>
    </div>

    <!-- 左上角品牌标识 -->
    <header class="brand">
      <div class="brand-logo">
        <svg viewBox="0 0 24 24" width="22" height="22" fill="none" aria-hidden="true">
          <path d="M3 7h11v3H3zM3 11h7v3H3zM14 7h7v7h-7z" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round"/>
          <path d="M5 14h3v6H5zM10 14h4v6h-4zM16 14h3v6h-3z" fill="currentColor"/>
        </svg>
      </div>
      <div class="brand-text">
        <span class="brand-name">{{ t('login.brandName') }}</span>
        <span class="brand-sub">{{ t('login.hint') }}</span>
      </div>
    </header>

    <main class="wrap">
      <!-- 左侧：等距数据中心插画 -->
      <section class="scene">
        <svg viewBox="0 0 640 460" class="scene-svg" fill="none" aria-hidden="true">
          <defs>
            <linearGradient id="dbTop" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stop-color="#00e5cc"/>
              <stop offset="1" stop-color="#00b8a8"/>
            </linearGradient>
            <linearGradient id="dbSide" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stop-color="#00b8a8"/>
              <stop offset="1" stop-color="#03887e"/>
            </linearGradient>
            <linearGradient id="rackFace" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0" stop-color="#16324f"/>
              <stop offset="1" stop-color="#0e2340"/>
            </linearGradient>
            <linearGradient id="rackSide" x1="0" y1="0" x2="1" y2="0">
              <stop offset="0" stop-color="#0d1d38"/>
              <stop offset="1" stop-color="#0a1830"/>
            </linearGradient>
          </defs>

          <!-- 发光云图标（顶部中央偏左） -->
          <g transform="translate(220 40)">
            <path d="M46 40a14 14 0 0 0-27-6 11 11 0 0 0-17 8 11 11 0 0 0 1 22h43a10 10 0 0 0 0-24Z"
                  fill="rgba(0,229,204,0.12)" stroke="#00e5cc" stroke-width="2"/>
            <path d="M22 44l3 3 6-6" stroke="#00e5cc" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/>
          </g>

          <!-- 服务器机柜（左侧，等距） -->
          <g transform="translate(70 180)">
            <path d="M0 40 L30 55 L30 175 L0 160 Z" fill="url(#rackSide)"/>
            <rect x="30" y="55" width="70" height="120" rx="4" fill="url(#rackFace)" stroke="rgba(0,229,204,0.25)" stroke-width="1.5"/>
            <path d="M0 40 L30 55 L100 55 L70 40 Z" fill="#1a3a5c" stroke="rgba(0,229,204,0.3)" stroke-width="1.5"/>
            <circle cx="42" cy="72" r="2.4" fill="#00c853"/><circle cx="52" cy="72" r="2.4" fill="#00e5cc"/><circle cx="62" cy="72" r="2.4" fill="#00c853"/>
            <circle cx="42" cy="86" r="2.4" fill="#00e5cc"/><circle cx="52" cy="86" r="2.4" fill="#00c853"/><circle cx="62" cy="86" r="2.4" fill="#00e5cc"/>
            <rect x="74" y="70" width="18" height="18" rx="3" fill="rgba(0,229,204,0.15)" stroke="rgba(0,229,204,0.4)" stroke-width="1"/>
            <rect x="74" y="96" width="18" height="18" rx="3" fill="rgba(0,229,204,0.15)" stroke="rgba(0,229,204,0.4)" stroke-width="1"/>
            <rect x="74" y="122" width="18" height="18" rx="3" fill="rgba(0,229,204,0.15)" stroke="rgba(0,229,204,0.4)" stroke-width="1"/>
          </g>

          <!-- 大数据库（中央，圆柱） -->
          <g transform="translate(280 200)">
            <ellipse cx="0" cy="0" rx="58" ry="16" fill="url(#dbTop)" opacity="0.95"/>
            <path d="M-58 0 L-58 90 A58 16 0 0 0 58 90 L58 0" fill="url(#dbSide)"/>
            <ellipse cx="0" cy="90" rx="58" ry="16" fill="#03887e"/>
            <ellipse cx="0" cy="30" rx="58" ry="16" stroke="rgba(0,229,204,0.35)" stroke-width="1.5" fill="none"/>
            <ellipse cx="0" cy="60" rx="58" ry="16" stroke="rgba(0,229,204,0.25)" stroke-width="1.5" fill="none"/>
            <circle cx="-20" cy="38" r="3" fill="#00e5cc" opacity="0.9"/>
            <circle cx="12" cy="64" r="3" fill="#00e5cc" opacity="0.7"/>
          </g>

          <!-- 小数据库（右侧） -->
          <g transform="translate(470 250)">
            <ellipse cx="0" cy="0" rx="34" ry="10" fill="#0f4a5a" stroke="rgba(0,229,204,0.4)" stroke-width="1.5"/>
            <path d="M-34 0 L-34 56 A34 10 0 0 0 34 56 L34 0" fill="#0d3a48"/>
            <ellipse cx="0" cy="56" rx="34" ry="10" fill="#0a2f3a"/>
            <ellipse cx="0" cy="28" rx="34" ry="10" stroke="rgba(0,229,204,0.25)" stroke-width="1" fill="none"/>
          </g>

          <!-- 上升折线图（右上方） -->
          <g transform="translate(430 70)">
            <rect x="0" y="0" width="120" height="74" rx="6" fill="rgba(0,229,204,0.06)" stroke="rgba(0,229,204,0.3)" stroke-width="1.5"/>
            <polyline points="12,58 40,46 64,50 90,26 108,14" stroke="#00c853" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"/>
            <circle cx="12" cy="58" r="3" fill="#00c853"/>
            <circle cx="40" cy="46" r="3" fill="#00c853"/>
            <circle cx="64" cy="50" r="3" fill="#00c853"/>
            <circle cx="90" cy="26" r="3" fill="#00c853"/>
            <circle cx="108" cy="14" r="3.5" fill="#00e5cc"/>
          </g>

          <!-- 流程图节点（右下） -->
          <g transform="translate(150 340)">
            <rect x="0" y="0" width="34" height="34" rx="6" fill="rgba(0,229,204,0.1)" stroke="#00e5cc" stroke-width="1.5"/>
            <rect x="52" y="0" width="34" height="34" rx="6" fill="rgba(0,229,204,0.1)" stroke="#00e5cc" stroke-width="1.5"/>
            <rect x="52" y="44" width="34" height="34" rx="6" fill="rgba(0,229,204,0.08)" stroke="#00e5cc" stroke-width="1.2"/>
            <path d="M34 17 H52" stroke="#00e5cc" stroke-width="1.5"/>
            <path d="M69 34 V44" stroke="#00e5cc" stroke-width="1.5"/>
            <path d="M69 17 H86" stroke="#00e5cc" stroke-width="1.5"/>
            <path d="M83 12 L86 17 L83 22" stroke="#00e5cc" stroke-width="1.5" fill="none"/>
            <path d="M12 10 h10 M12 17 h10 M12 24 h6" stroke="#00e5cc" stroke-width="1.6" stroke-linecap="round"/>
            <path d="M60 12 l6 5-6 5z" fill="#00e5cc"/>
          </g>

          <!-- 警示灯 -->
          <g transform="translate(120 250)">
            <circle cx="0" cy="0" r="7" fill="#f59e0b"/>
            <circle cx="0" cy="0" r="12" fill="rgba(245,158,11,0.25)"/>
          </g>
          <g transform="translate(560 330)">
            <circle cx="0" cy="0" r="7" fill="#ef4444"/>
            <circle cx="0" cy="0" r="12" fill="rgba(239,68,68,0.25)"/>
          </g>

          <!-- 连接主线（青绿折线，串联各元素） -->
          <path d="M150 240 L200 240 L200 300 L280 300"
                stroke="rgba(0,229,204,0.4)" stroke-width="1.5" fill="none"/>
          <path d="M340 300 L460 300 L460 150"
                stroke="rgba(0,229,204,0.4)" stroke-width="1.5" fill="none"/>
          <circle cx="200" cy="240" r="3" fill="#00e5cc"/>
          <circle cx="200" cy="300" r="3" fill="#00e5cc"/>
          <circle cx="460" cy="300" r="3" fill="#00e5cc"/>

          <!-- 底部基座与光池 -->
          <ellipse cx="320" cy="430" rx="240" ry="26" fill="rgba(0,229,204,0.06)"/>
          <ellipse cx="320" cy="430" rx="150" ry="14" fill="rgba(0,229,204,0.10)"/>
        </svg>
      </section>

      <!-- 右侧登录卡片 -->
      <section class="form-side">
        <div class="form-card">
          <h2>{{ t('login.title') }}</h2>
          <p class="hint">{{ t('login.hint') }}</p>

          <el-alert v-if="error" :title="error" type="error" show-icon :closable="false" class="alert" />

          <el-form @submit.prevent="submit">
            <el-form-item>
              <el-input
                v-model="form.account"
                size="large"
                :placeholder="t('login.accountPlaceholder')"
                autocomplete="username"
              >
                <template #prefix><el-icon><User /></el-icon></template>
              </el-input>
            </el-form-item>

            <el-form-item>
              <el-input
                v-model="form.password"
                size="large"
                type="password"
                show-password
                :placeholder="t('login.passwordPlaceholder')"
                autocomplete="current-password"
                @keyup.enter="submit"
              >
                <template #prefix><el-icon><Lock /></el-icon></template>
              </el-input>
            </el-form-item>

            <div class="row">
              <el-checkbox v-model="form.remember">{{ t('login.remember') }}</el-checkbox>
            </div>

            <el-button type="primary" size="large" :loading="loading" class="submit" @click="submit">
              {{ t('login.submit') }}
            </el-button>

            <div class="forgot">
              <el-icon><InfoFilled /></el-icon>
              <span>{{ t('login.forgot') }}</span>
            </div>
          </el-form>
        </div>
      </section>
    </main>
  </div>
</template>

<style scoped>
.login {
  position: relative;
  height: 100vh;
  overflow: hidden;
  background: radial-gradient(1200px 700px at 78% 20%, rgba(14, 42, 38, 0.9), transparent 60%),
              radial-gradient(900px 600px at 20% 80%, rgba(13, 31, 51, 0.95), transparent 65%),
              linear-gradient(135deg, #0a1628 0%, #0c1b30 45%, #0d1f33 100%);
  color: #dbe9f7;
  font-family: -apple-system, BlinkMacSystemFont, 'PingFang SC', 'Microsoft YaHei', 'Segoe UI', sans-serif;
}

/* ── 背景装饰 ── */
.bg-decor { position: absolute; inset: 0; pointer-events: none; }
.grid {
  position: absolute; inset: 0;
  background-image:
    linear-gradient(rgba(0,229,204,0.025) 1px, transparent 1px),
    linear-gradient(90deg, rgba(0,229,204,0.025) 1px, transparent 1px);
  background-size: 48px 48px;
  mask-image: radial-gradient(ellipse at 45% 50%, #000 25%, transparent 72%);
}
.particle {
  position: absolute; width: 4px; height: 4px; border-radius: 50%;
  background: #00e5cc; box-shadow: 0 0 8px #00e5cc; opacity: 0.7;
}
.p1 { top: 14%; left: 12%; }
.p2 { top: 28%; left: 32%; width: 3px; height: 3px; opacity: 0.5; }
.p3 { top: 60%; left: 8%; width: 3px; height: 3px; opacity: 0.45; }
.p4 { top: 22%; right: 30%; width: 3px; height: 3px; opacity: 0.55; }
.p5 { top: 46%; right: 12%; }
.p6 { top: 72%; right: 24%; width: 3px; height: 3px; opacity: 0.5; }
.p7 { top: 82%; left: 40%; width: 3px; height: 3px; opacity: 0.4; }
.p8 { top: 10%; left: 52%; width: 3px; height: 3px; opacity: 0.5; }
.glow {
  position: absolute; border-radius: 50%; filter: blur(80px);
}
.g1 { width: 360px; height: 360px; background: rgba(0,229,204,0.14); top: -100px; right: 6%; }
.g2 { width: 420px; height: 420px; background: rgba(5,150,105,0.12); bottom: -160px; left: 18%; }

/* ── 品牌标识 ── */
.brand {
  position: absolute; top: 28px; left: 38px; display: flex; align-items: center; gap: 12px;
  z-index: 2;
}
.brand-logo {
  width: 42px; height: 42px; border-radius: 10px;
  background: linear-gradient(135deg, #00e5cc, #059669);
  display: flex; align-items: center; justify-content: center; color: #04231c;
  box-shadow: 0 6px 20px rgba(0,229,204,0.28);
}
.brand-text { display: flex; flex-direction: column; line-height: 1.25; }
.brand-name { font-size: 20px; font-weight: 700; letter-spacing: 0.01em; }
.brand-sub { font-size: 12px; color: rgba(0,229,204,0.7); letter-spacing: 0.08em; }

/* ── 主区 ── */
.wrap {
  position: relative; z-index: 1;
  height: 100%;
  display: grid; grid-template-columns: 1.05fr 0.95fr;
  align-items: center;
  padding: 0 6vw;
}
.scene { display: flex; align-items: center; justify-content: center; }
.scene-svg {
  width: min(640px, 100%); height: auto;
  filter: drop-shadow(0 16px 36px rgba(0,0,0,0.4));
}

/* ── 表单卡片 ── */
.form-side { display: flex; align-items: center; justify-content: center; }
.form-card {
  width: 360px;
  padding: 40px 38px;
  background: rgba(10, 25, 45, 0.82);
  backdrop-filter: blur(14px);
  -webkit-backdrop-filter: blur(14px);
  border: 1px solid rgba(0,229,204,0.16);
  border-radius: 14px;
  box-shadow: 0 24px 60px rgba(0,0,0,0.45), inset 0 0 40px rgba(0,229,204,0.03);
}
h2 { margin: 0 0 8px; font-size: 24px; font-weight: 700; text-align: center; letter-spacing: 0.02em; }
.hint { margin: 0 0 22px; color: rgba(0,229,204,0.65); font-size: 12px; text-align: center; letter-spacing: 0.04em; }
.alert { margin-bottom: 16px; }

/* 深色输入框 */
.form-card :deep(.el-input__wrapper) {
  background: rgba(8, 20, 38, 0.9);
  box-shadow: 0 0 0 1px rgba(0,229,204,0.16) inset !important;
  border-radius: 8px;
  padding: 2px 12px;
  height: 44px;
}
.form-card :deep(.el-input__wrapper.is-focus) {
  box-shadow: 0 0 0 1px #00e5cc inset !important;
}
.form-card :deep(.el-input__inner) { color: #dbe9f7; }
.form-card :deep(.el-input__inner::placeholder) { color: rgba(140,170,200,0.55); }
.form-card :deep(.el-input__prefix) { color: rgba(0,229,204,0.7); }
.form-card :deep(.el-input__suffix) { color: rgba(0,229,204,0.7); }
.form-card :deep(.el-form-item) { margin-bottom: 18px; }

.row { display: flex; align-items: center; margin: 2px 0 20px; }
.form-card :deep(.el-checkbox__label) { color: rgba(200,220,235,0.85); font-size: 13px; }
.form-card :deep(.el-checkbox__inner) { border-radius: 50%; background: transparent; border-color: rgba(0,229,204,0.5); }
.form-card :deep(.el-checkbox__input.is-checked .el-checkbox__inner) {
  background: #00e5cc; border-color: #00e5cc;
}
.form-card :deep(.el-checkbox__input.is-checked .el-checkbox__inner::after) {
  border-color: #04231c;
}

.submit {
  width: 100%;
  height: 46px;
  font-size: 15px;
  font-weight: 700;
  letter-spacing: 0.06em;
  background: linear-gradient(90deg, #34d399, #059669);
  border: none;
  border-radius: 8px;
  box-shadow: 0 8px 22px rgba(5, 150, 105, 0.4);
}
.submit:hover { background: linear-gradient(90deg, #3ce0a8, #06a676); }

.forgot {
  display: flex; align-items: center; justify-content: flex-end; gap: 4px;
  margin-top: 16px; font-size: 12px; color: rgba(140,170,200,0.75); cursor: pointer;
}
.forgot:hover { color: #00e5cc; }

@media (max-width: 900px) {
  .wrap { grid-template-columns: 1fr; padding: 0 24px; }
  .scene { display: none; }
}
</style>

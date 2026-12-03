<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useQuery } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { ElMessage } from 'element-plus'
import { useAuthStore } from '@/stores/auth'
import { useLocaleStore } from '@/stores/locale'
import { applyPalette, getCustomBrand, getPalette, getTheme, PALETTES, type PaletteKey, type Theme } from '@/lib/theme'
import { request } from '@/lib/api'
import type { ApprovalList } from '@/lib/types'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const localeStore = useLocaleStore()

// 主题皮肤：默认深色，可在右上角账户菜单的「主题皮肤」抽屉里切换并持久化。

const COLLAPSE_KEY = 'layout.sidebarCollapsed'

const collapsed = ref(false)
try {
  collapsed.value = localStorage.getItem(COLLAPSE_KEY) === '1'
} catch {
  // localStorage 不可用时保持展开，不影响使用。
}

function toggleCollapsed() {
  collapsed.value = !collapsed.value
  try {
    localStorage.setItem(COLLAPSE_KEY, collapsed.value ? '1' : '0')
  } catch {
    // ignore
  }
}

// 待办角标：只有审批人和管理员需要看，viewer/operator 不发这个请求。
const { data: approvals } = useQuery({
  queryKey: ['approvals', 'pending-badge'],
  queryFn: () => request<ApprovalList>('/api/approvals?status=pending'),
  enabled: computed(() => auth.canApprove),
  refetchInterval: 30_000,
})

const pendingCount = computed(() => approvals.value?.pendingCount ?? 0)

interface MenuChild {
  path: string
  icon: string
  label: string
  badge?: number
}

interface MenuItem {
  key: string
  icon: string
  label: string
  path?: string
  children?: MenuChild[]
}

// 菜单结构对齐参考项目的「模块分组 + 二级菜单」形态：
// 系统态势单列，基础设施 / 容器管理 / 服务发布 / 系统管理各自成组。
const menuItems = computed<MenuItem[]>(() => {
  const items: MenuItem[] = [
    { key: 'overview', icon: 'Odometer', label: t('menu.dashboard'), path: '/' },
    {
      key: 'infrastructure',
      icon: 'Monitor',
      label: t('menu.infrastructure'),
      children: [
        { path: '/hosts', icon: 'Monitor', label: t('menu.hosts') },
        { path: '/monitor', icon: 'DataLine', label: t('menu.monitor') },
        { path: '/observability', icon: 'DataBoard', label: t('menu.observability') },
        { path: '/monitor-config', icon: 'TrendCharts', label: t('menu.monitorConfig') },
      ],
    },
    {
      key: 'containers',
      icon: 'Box',
      label: t('menu.containers'),
      children: [
        { path: '/k8s', icon: 'Connection', label: t('menu.k8s') },
        { path: '/docker', icon: 'Platform', label: t('menu.docker') },
      ],
    },
    {
      key: 'release',
      icon: 'Promotion',
      label: t('menu.releaseGroup'),
      children: [
        { path: '/services', icon: 'Grid', label: t('menu.services') },
        { path: '/releases', icon: 'Promotion', label: t('menu.releases') },
        { path: '/approvals', icon: 'Stamp', label: t('menu.approvals'), badge: pendingCount.value },
        { path: '/configs', icon: 'Document', label: t('menu.configs') },
        { path: '/integrations', icon: 'Link', label: t('menu.integrations') },
        { path: '/registries', icon: 'Box', label: t('menu.registries') },
      ],
    },
    {
      key: 'aiops',
      icon: 'MagicStick',
      label: t('menu.aiopsGroup'),
      children: [
        { path: '/aiops', icon: 'DataAnalysis', label: t('menu.aiops') },
        { path: '/assistant', icon: 'ChatDotRound', label: t('menu.assistant') },
        { path: '/aiops/agents', icon: 'Setting', label: t('aiops.agentConfig') },
      ],
    },
  ]

  if (auth.isAdmin) {
    items.push({ key: 'notifications', path: '/notifications', icon: 'Bell', label: t('menu.notifications') })
    items.push({
      key: 'system',
      icon: 'Setting',
      label: t('menu.systemGroup'),
      children: [
        { path: '/users', icon: 'UserFilled', label: t('menu.users') },
        { path: '/audit', icon: 'Tickets', label: t('menu.audit') },
        { path: '/theme-preview', icon: 'Brush', label: t('menu.themePreview') },
      ],
    })
  }
  return items
})

// 当前路由对应的菜单项：/releases/:id 高亮到「服务发布」。
const activeMenu = computed(() => {
  if (route.path.startsWith('/releases/')) return '/releases'
  return route.path
})

const roleLabel = computed<Record<string, string>>(() => ({
  admin: t('layout.userRole.admin'),
  operator: t('layout.userRole.operator'),
  approver: t('layout.userRole.approver'),
  viewer: t('layout.userRole.viewer'),
}))

const brandName = computed(() => t('layout.brandName'))

const passwordVisible = ref(false)
const pwSaving = ref(false)
const pwForm = reactive({ oldPassword: '', newPassword: '', confirm: '' })

// 右上角账户菜单：内容对齐参考站点的「用户名 / 基本信息 / 修改密码 /
// 选择语言 / 主题皮肤 / 新功能 / 新手引导 / 功能价值 / 授权信息 / 更多 / 退出登录」。
const profileVisible = ref(false)
const skinVisible = ref(false)
const infoVisible = ref(false)
const infoTitle = ref('')
const infoBody = ref('')
const accountRoot = ref<HTMLElement | null>(null)
const accountOpen = ref(false)
const openSub = ref<'' | 'language' | 'more'>('')

function toggleAccount() {
  accountOpen.value = !accountOpen.value
  if (!accountOpen.value) openSub.value = ''
}

function closeAccount() {
  accountOpen.value = false
  openSub.value = ''
}

/** 账户菜单里打开独立页面（API 文档 / 下载中心）。 */
function openAccountPage(name: string) {
  closeAccount()
  router.push({ name })
}

function onDocumentMouseDown(event: MouseEvent) {
  if (!accountOpen.value) return
  const root = accountRoot.value
  if (root && event.target instanceof Node && root.contains(event.target)) return
  closeAccount()
}
const modeDraft = ref<Theme>(getTheme())
const paletteDraft = ref<PaletteKey>(getPalette())
const customDraft = ref(getCustomBrand())
// 顶栏明暗切换按钮的状态，与皮肤抽屉保持同步。
const themeMode = ref<Theme>(getTheme())

function toggleTheme() {
  const next: Theme = themeMode.value === 'dark' ? 'light' : 'dark'
  themeMode.value = next
  applyPalette(getPalette(), next, getCustomBrand())
}

const languageOptions: { value: 'zh' | 'zh-TW' | 'en'; label: string }[] = [
  { value: 'zh', label: '简体中文' },
  { value: 'zh-TW', label: '繁體中文' },
  { value: 'en', label: 'English' },
]

function selectLanguage(value: 'zh' | 'zh-TW' | 'en') {
  localeStore.setLocale(value)
  closeAccount()
}

function openSkin() {
  closeAccount()
  modeDraft.value = getTheme()
  paletteDraft.value = getPalette()
  customDraft.value = getCustomBrand()
  skinVisible.value = true
}

function confirmSkin() {
  applyPalette(paletteDraft.value, modeDraft.value, customDraft.value)
  themeMode.value = modeDraft.value
  const preset = PALETTES.find((item) => item.key === paletteDraft.value)
  const name = paletteDraft.value === 'custom' ? t('layout.customColor') : t(preset?.labelKey ?? 'layout.paletteGraphite')
  const mode = modeDraft.value === 'dark' ? t('layout.themeDark') : t('layout.themeLight')
  ElMessage.success(t('layout.themeApplied', { name, mode }))
  skinVisible.value = false
}

onMounted(() => {
  // 首帧由 index.html 负责深浅色，这里补上色板主色与侧边栏。
  applyPalette(getPalette(), getTheme(), getCustomBrand())
  themeMode.value = getTheme()
  document.addEventListener('mousedown', onDocumentMouseDown)
})

onBeforeUnmount(() => {
  document.removeEventListener('mousedown', onDocumentMouseDown)
})

function openInfo(title: string, body: string) {
  infoTitle.value = title
  infoBody.value = body
  infoVisible.value = true
}

async function handleAccountAction(action: string) {
  closeAccount()
  if (action === 'logout') {
    await auth.logout()
    ElMessage.success(t('layout.loggedOut'))
    router.push({ name: 'login' })
    return
  }
  if (action === 'profile') {
    profileVisible.value = true
    return
  }
  if (action === 'password') {
    Object.assign(pwForm, { oldPassword: '', newPassword: '', confirm: '' })
    passwordVisible.value = true
    return
  }
  if (action === 'theme') {
    openSkin()
    return
  }
  if (action === 'features') {
    openInfo(t('layout.newFeatures'), t('layout.newFeaturesBody'))
    return
  }
  if (action === 'guide') {
    openInfo(t('layout.beginnerGuide'), t('layout.guideBody'))
    return
  }
  if (action === 'value') {
    openInfo(t('layout.functionalValue'), t('layout.valueBody'))
    return
  }
  if (action === 'license') {
    openInfo(t('layout.licenseInfo'), t('layout.licenseBody'))
  }
}

/** 改密后服务端会撤销全部会话（含当前），因此这里主动退出并回到登录页。 */
async function submitPassword() {
  if (!pwForm.oldPassword) { ElMessage.warning(t('layout.pwRequired')); return }
  if (pwForm.newPassword.length < 8) { ElMessage.warning(t('layout.pwTooShort')); return }
  if (pwForm.newPassword !== pwForm.confirm) { ElMessage.warning(t('layout.pwMismatch')); return }
  pwSaving.value = true
  try {
    await request('/api/auth/password', {
      method: 'POST',
      body: { oldPassword: pwForm.oldPassword, newPassword: pwForm.newPassword },
    })
    passwordVisible.value = false
    ElMessage.success(t('layout.pwChanged'))
    await auth.logout()
    router.push({ name: 'login' })
  } catch (e) {
    toastError(e, t('layout.changeFailed'))
  } finally {
    pwSaving.value = false
  }
}
</script>

<template>
  <div class="app-layout">
    <aside class="sidebar" :class="{ collapsed }">
      <div class="sidebar-logo">
        <div class="logo-icon">OP</div>
        <div class="logo-copy">
          <span class="logo-text" :title="brandName">{{ brandName }}</span>
          <span class="logo-subtext">DevOps</span>
        </div>
      </div>

      <el-menu
        class="sidebar-nav"
        :default-active="activeMenu"
        :collapse="collapsed"
        :collapse-transition="false"
        :unique-opened="false"
        router
      >
        <template v-for="item in menuItems" :key="item.key">
          <el-sub-menu v-if="item.children" :index="item.key">
            <template #title>
              <el-icon><component :is="item.icon" /></el-icon>
              <span class="menu-title">{{ item.label }}</span>
            </template>
            <el-menu-item v-for="child in item.children" :key="child.path" :index="child.path">
              <el-icon><component :is="child.icon" /></el-icon>
              <template #title>
                <span class="menu-title">
                  {{ child.label }}
                  <span v-if="child.badge" class="menu-badge">{{ child.badge > 99 ? '99+' : child.badge }}</span>
                </span>
              </template>
            </el-menu-item>
          </el-sub-menu>

          <el-menu-item v-else :index="item.path">
            <el-icon><component :is="item.icon" /></el-icon>
            <template #title>{{ item.label }}</template>
          </el-menu-item>
        </template>
      </el-menu>

    </aside>

    <div class="main-area">
      <header class="topbar">
        <div class="topbar-left">
          <el-tooltip :content="collapsed ? t('layout.expandSidebar') : t('layout.collapseSidebar')" placement="bottom">
            <button class="topbar-tool" type="button" @click="toggleCollapsed">
              <el-icon :size="17"><Expand v-if="collapsed" /><Fold v-else /></el-icon>
            </button>
          </el-tooltip>
        </div>

        <div class="topbar-right">
          <el-tooltip :content="themeMode === 'dark' ? t('layout.switchToLight') : t('layout.switchToDark')" placement="bottom">
            <button class="topbar-tool" type="button" @click="toggleTheme">
              <el-icon :size="17"><Sunny v-if="themeMode === 'dark'" /><Moon v-else /></el-icon>
            </button>
          </el-tooltip>
          <div ref="accountRoot" class="account-wrap">
            <button class="account-trigger" type="button" @click="toggleAccount">
              <el-avatar :size="30" class="account-avatar">{{ auth.user?.name?.slice(0, 1) || '?' }}</el-avatar>
              <span class="account-meta">
                <span class="account-name">{{ auth.user?.name || t('layout.notLoggedIn') }}</span>
                <span class="account-role">{{ roleLabel[auth.user?.role ?? 'viewer'] }}</span>
              </span>
              <el-icon class="account-arrow" :class="{ open: accountOpen }"><ArrowDown /></el-icon>
            </button>

            <div v-if="accountOpen" class="account-panel">
              <div class="account-panel-head">
                <span class="account-menu-label">{{ t('layout.userName') }}</span>
                <span class="account-menu-value">{{ auth.user?.name || '-' }}</span>
              </div>

              <button type="button" class="account-item" @click="handleAccountAction('profile')">{{ t('layout.basicInfo') }}</button>
              <button type="button" class="account-item" @click="handleAccountAction('password')">{{ t('layout.changePassword') }}</button>

              <div class="submenu-wrap" @mouseenter="openSub = 'language'" @mouseleave="openSub = ''">
                <button
                  type="button"
                  class="account-item has-arrow"
                  @click="openSub = 'language'"
                >
                  <span>{{ t('layout.selectLanguage') }}</span>
                  <el-icon class="submenu-arrow"><ArrowRight /></el-icon>
                </button>
                <div v-show="openSub === 'language'" class="submenu-panel">
                  <button
                    v-for="opt in languageOptions"
                    :key="opt.value"
                    type="button"
                    class="submenu-item"
                    :class="{ active: localeStore.locale === opt.value }"
                    @click="selectLanguage(opt.value)"
                  >
                    <span>{{ opt.label }}</span>
                    <el-icon v-if="localeStore.locale === opt.value"><Check /></el-icon>
                  </button>
                </div>
              </div>

              <button type="button" class="account-item" @click="handleAccountAction('theme')">{{ t('layout.themeSkin') }}</button>
              <button type="button" class="account-item account-divider" @click="handleAccountAction('features')">{{ t('layout.newFeatures') }}</button>
              <button type="button" class="account-item" @click="handleAccountAction('guide')">{{ t('layout.beginnerGuide') }}</button>
              <button type="button" class="account-item" @click="handleAccountAction('value')">{{ t('layout.functionalValue') }}</button>
              <button type="button" class="account-item account-divider" @click="handleAccountAction('license')">{{ t('layout.licenseInfo') }}</button>

              <div class="submenu-wrap" @mouseenter="openSub = 'more'" @mouseleave="openSub = ''">
                <button
                  type="button"
                  class="account-item has-arrow"
                  @click="openSub = 'more'"
                >
                  <span>{{ t('layout.more') }}</span>
                  <el-icon class="submenu-arrow"><ArrowRight /></el-icon>
                </button>
                <div v-show="openSub === 'more'" class="submenu-panel">
                  <button type="button" class="submenu-item" @click="openAccountPage('api-docs')">
                    {{ t('layout.apiDocs') }}
                  </button>
                  <button type="button" class="submenu-item" @click="openAccountPage('downloads')">
                    {{ t('layout.downloadCenter') }}
                  </button>
                </div>
              </div>

              <button type="button" class="account-item account-divider" @click="handleAccountAction('logout')">{{ t('layout.logout') }}</button>
            </div>
          </div>
        </div>
      </header>

      <main class="content">
        <router-view v-slot="{ Component }">
          <transition name="fade" mode="out-in">
            <component :is="Component" />
          </transition>
        </router-view>
      </main>
    </div>
  </div>

  <el-dialog v-model="passwordVisible" :title="t('layout.changePassword')" width="420px" append-to-body>
    <p class="pw-tip">{{ t('layout.pwTip') }}</p>
    <el-form label-width="92px" @submit.prevent="submitPassword">
      <el-form-item :label="t('layout.oldPassword')">
        <el-input v-model="pwForm.oldPassword" type="password" show-password autocomplete="current-password" />
      </el-form-item>
      <el-form-item :label="t('layout.newPassword')">
        <el-input v-model="pwForm.newPassword" type="password" show-password autocomplete="new-password" :placeholder="t('layout.pwPlaceholder')" />
      </el-form-item>
      <el-form-item :label="t('layout.confirmPassword')">
        <el-input v-model="pwForm.confirm" type="password" show-password autocomplete="new-password" />
      </el-form-item>
    </el-form>
    <template #footer>
      <el-button @click="passwordVisible = false">{{ t('common.cancel') }}</el-button>
      <el-button type="primary" :loading="pwSaving" @click="submitPassword">{{ t('layout.confirmChange') }}</el-button>
    </template>
  </el-dialog>

  <el-dialog v-model="profileVisible" :title="t('layout.basicInfo')" width="420px" append-to-body>
    <div class="profile-list">
      <div><span>{{ t('layout.userName') }}</span><strong>{{ auth.user?.name || '-' }}</strong></div>
      <div><span>{{ t('layout.profileEmail') }}</span><strong>{{ auth.user?.email || '-' }}</strong></div>
      <div><span>{{ t('layout.profileRole') }}</span><strong>{{ roleLabel[auth.user?.role ?? 'viewer'] }}</strong></div>
    </div>
    <template #footer>
      <el-button type="primary" @click="profileVisible = false">{{ t('common.close') }}</el-button>
    </template>
  </el-dialog>

  <el-drawer v-model="skinVisible" :title="t('layout.themeSkin')" direction="rtl" size="380px" append-to-body>
    <div class="theme-mode-row">
      <span>{{ t('layout.themeMode') }}</span>
      <el-radio-group v-model="modeDraft" size="small">
        <el-radio-button value="light">{{ t('layout.themeLight') }}</el-radio-button>
        <el-radio-button value="dark">{{ t('layout.themeDark') }}</el-radio-button>
      </el-radio-group>
    </div>

    <div class="skin-grid">
      <button
        v-for="opt in PALETTES"
        :key="opt.key"
        type="button"
        class="skin-item"
        :class="{ active: paletteDraft === opt.key }"
        @click="paletteDraft = opt.key"
      >
        <span class="skin-dot" :style="{ background: opt.brand }"></span>
        <span>{{ t(opt.labelKey) }}</span>
        <el-icon v-if="paletteDraft === opt.key" class="skin-check"><Check /></el-icon>
      </button>
      <button
        type="button"
        class="skin-item"
        :class="{ active: paletteDraft === 'custom' }"
        @click="paletteDraft = 'custom'"
      >
        <span class="skin-dot" :style="{ background: customDraft }"></span>
        <span>{{ t('layout.customColor') }}</span>
        <el-icon v-if="paletteDraft === 'custom'" class="skin-check"><Check /></el-icon>
      </button>
    </div>
    <div v-if="paletteDraft === 'custom'" class="skin-custom">
      <span>{{ t('layout.customColor') }}</span>
      <el-color-picker v-model="customDraft" />
    </div>
    <template #footer>
      <el-button type="primary" @click="confirmSkin">{{ t('common.confirm') }}</el-button>
      <el-button @click="skinVisible = false">{{ t('common.cancel') }}</el-button>
    </template>
  </el-drawer>

  <el-dialog v-model="infoVisible" :title="infoTitle" width="520px" append-to-body>
    <p class="info-body">{{ infoBody }}</p>
    <template #footer>
      <el-button type="primary" @click="infoVisible = false">{{ t('common.close') }}</el-button>
    </template>
  </el-dialog>

</template>

<style scoped>
/* 侧边栏视觉对齐参考项目：浅色渐变底、右圆角、分组子菜单、底部账户区。 */
.app-layout {
  display: flex;
  min-height: 100vh;
  width: 100%;
  overflow: hidden;
}

.sidebar {
  width: 200px;
  flex: 0 0 200px;
  display: flex;
  flex-direction: column;
  /* 侧栏取色全部走变量：浅色是原来的蓝白渐变，深色在下方 html.dark 里覆盖。 */
  --sb-bg: linear-gradient(180deg, #f3f6fc 0%, #f8faff 55%, #f4f7fc 100%);
  --sb-border: rgba(36, 91, 219, 0.09);
  --sb-line: rgba(36, 91, 219, 0.07);
  --sb-logo-bg: linear-gradient(135deg, #fbfdff 0%, #f7faff 52%, #f9fbfd 100%);
  --sb-logo-text: #263b5c;
  --sb-logo-sub: #6b7c96;
  --sb-text: #5f6b7a;
  --sb-icon: #7b8794;
  --sb-hover: #edf2fb;
  --sb-active-bg: #e8f0ff;
  --sb-active-text: #2563eb;
  --sb-opened-bg: rgba(241, 245, 249, 0.72);
  --sb-opened-text: #334155;
  --sb-tool: #64748b;
  --sb-tool-hover: #245bdb;
  --sb-tool-hover-bg: #ffffff;
  --sb-tool-border: rgba(96, 165, 250, 0.3);
  --sb-trigger-bg: rgba(255, 255, 255, 0.7);
  --sb-trigger-hover: #ffffff;
  --sb-trigger-border: rgba(148, 163, 184, 0.26);
  --sb-user-name: #1e293b;
  --sb-user-role: #8492a6;
  --sb-avatar-bg: #e8f0ff;
  --sb-avatar-color: #2563eb;
  background: var(--sb-bg);
  border: 1px solid var(--sb-border);
  border-left: 0;
  border-radius: 0 18px 18px 0;
  box-shadow: 0 4px 14px rgba(15, 23, 42, 0.03);
  transition: width 0.26s cubic-bezier(0.22, 1, 0.36, 1), flex-basis 0.26s cubic-bezier(0.22, 1, 0.36, 1);
  overflow: hidden;
  z-index: 20;
}

.sidebar.collapsed {
  width: 76px;
  flex-basis: 76px;
}

.sidebar-logo {
  height: 64px;
  display: flex;
  align-items: center;
  gap: 9px;
  padding: 10px 14px;
  flex-shrink: 0;
  border-bottom: 1px solid var(--sb-line);
  background: var(--sb-logo-bg);
}

.sidebar.collapsed .sidebar-logo {
  justify-content: center;
  padding: 10px 0;
}

.logo-icon {
  width: 34px;
  height: 34px;
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  border-radius: 11px;
  border: 1px solid rgba(36, 91, 219, 0.14);
  background: linear-gradient(135deg, #2f6fed, #22b8cf);
  color: #fff;
  font-size: 12px;
  font-weight: 750;
  letter-spacing: 0.04em;
}

.logo-copy {
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.sidebar.collapsed .logo-copy {
  display: none;
}

.logo-text {
  font-size: 15px;
  font-weight: 750;
  color: var(--sb-logo-text);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.logo-subtext {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 10px;
  font-weight: 600;
  letter-spacing: 0.14em;
  text-transform: uppercase;
  color: var(--sb-logo-sub);
  white-space: nowrap;
}

.logo-subtext::before {
  content: '';
  width: 5px;
  height: 5px;
  border-radius: 50%;
  background: var(--sb-logo-sub);
}

.sidebar-nav {
  flex: 1;
  min-height: 0;
  padding: 10px 8px 14px;
  overflow-x: hidden;
  overflow-y: auto;
  border-right: none;
  background: transparent;
  --el-menu-bg-color: transparent;
  --el-menu-text-color: var(--sb-text);
  --el-menu-active-color: var(--sb-active-text);
  --el-menu-hover-bg-color: transparent;
  --el-menu-item-height: 40px;
}

.sidebar-nav::-webkit-scrollbar {
  width: 4px;
}

.sidebar-nav::-webkit-scrollbar-thumb {
  background: rgba(148, 163, 184, 0.35);
  border-radius: 4px;
}

.sidebar-nav :deep(.el-menu-item),
.sidebar-nav :deep(.el-sub-menu__title) {
  height: 40px;
  line-height: 40px;
  margin: 2px 0;
  padding: 0 10px !important;
  border: 1px solid transparent;
  border-radius: 10px;
  color: var(--sb-text);
  font-size: 13px;
  font-weight: 500;
  transition: background 0.16s ease, color 0.16s ease, border-color 0.16s ease;
}

.sidebar-nav :deep(.el-menu-item:hover),
.sidebar-nav :deep(.el-sub-menu__title:hover) {
  background: var(--sb-hover) !important;
  color: var(--sb-opened-text);
  border-color: rgba(148, 163, 184, 0.12);
}

.sidebar-nav :deep(.el-menu-item.is-active) {
  background: var(--sb-active-bg) !important;
  color: var(--sb-active-text);
  font-weight: 600;
  border-color: rgba(96, 165, 250, 0.2);
}

.sidebar-nav :deep(.el-sub-menu.is-opened > .el-sub-menu__title) {
  background: var(--sb-opened-bg);
  color: var(--sb-opened-text);
}

.sidebar-nav :deep(.el-menu-item .el-icon),
.sidebar-nav :deep(.el-sub-menu__title .el-icon) {
  margin-right: 8px;
  color: var(--sb-icon);
  font-size: 16px;
}

.sidebar-nav :deep(.el-menu-item.is-active .el-icon),
.sidebar-nav :deep(.el-sub-menu.is-opened > .el-sub-menu__title .el-icon) {
  color: var(--sb-active-text);
}

.sidebar-nav :deep(.el-sub-menu .el-menu) {
  background: transparent !important;
}

.sidebar-nav :deep(.el-menu--inline .el-menu-item) {
  height: 36px;
  line-height: 36px;
  margin: 1px 0 1px 4px;
  padding-left: 30px !important;
  border-radius: 9px;
  font-size: 13px;
}

.sidebar-nav :deep(.el-sub-menu__icon-arrow) {
  color: var(--sb-icon);
}

.menu-title {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
}

.menu-badge {
  min-width: 18px;
  height: 18px;
  padding: 0 5px;
  border-radius: 9px;
  background: #f56c6c;
  color: #fff;
  font-size: 11px;
  font-weight: 600;
  line-height: 18px;
  text-align: center;
}

.sidebar-footer {
  flex: 0 0 auto;
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 10px 10px 12px;
  border-top: 1px solid var(--sb-line);
}

.sidebar-shortcuts {
  display: flex;
  align-items: center;
  justify-content: space-around;
  gap: 4px;
}

.sidebar-tool {
  flex: 0 0 32px;
  width: 32px;
  height: 32px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border: 1px solid transparent;
  border-radius: 10px;
  background: transparent;
  color: var(--sb-tool);
  cursor: pointer;
  transition: background 0.18s ease, border-color 0.18s ease, color 0.18s ease;
}

.sidebar-tool:hover {
  color: var(--sb-tool-hover);
  border-color: var(--sb-tool-border);
  background: var(--sb-tool-hover-bg);
}

.locale-label {
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.02em;
}

.sidebar.collapsed .sidebar-shortcuts {
  flex-direction: column;
}

.sidebar-account {
  display: block;
  width: 100%;
}

.user-trigger {
  width: 100%;
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: 42px;
  padding: 6px;
  border: 1px solid transparent;
  border-radius: 12px;
  background: var(--sb-trigger-bg);
  cursor: pointer;
  text-align: left;
  transition: background 0.18s ease, border-color 0.18s ease;
}

.user-trigger:hover {
  background: var(--sb-trigger-hover);
  border-color: var(--sb-trigger-border);
}

.user-avatar {
  background: var(--sb-avatar-bg);
  color: var(--sb-avatar-color);
  font-weight: 600;
  flex-shrink: 0;
}

.user-meta {
  min-width: 0;
  flex: 1;
  display: flex;
  flex-direction: column;
  line-height: 1.3;
}

.user-name {
  font-size: 13px;
  font-weight: 600;
  color: var(--sb-user-name);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.user-role {
  font-size: 11px;
  color: var(--sb-user-role);
}

.user-arrow {
  color: #94a3b8;
  font-size: 13px;
}

.sidebar.collapsed .user-trigger {
  justify-content: center;
  padding: 6px 0;
}

.sidebar.collapsed .user-meta,
.sidebar.collapsed .user-arrow {
  display: none;
}

html.dark .sidebar {
  --sb-bg: linear-gradient(180deg, #0f1a2c 0%, #0b1526 55%, #0a1220 100%);
  --sb-border: rgba(255, 255, 255, 0.07);
  --sb-line: rgba(255, 255, 255, 0.07);
  --sb-logo-bg: linear-gradient(135deg, #101c30 0%, #0d1728 52%, #0c1524 100%);
  --sb-logo-text: #e8eef9;
  --sb-logo-sub: #7f92ad;
  --sb-text: #9fb0c7;
  --sb-icon: #7f90a9;
  --sb-hover: rgba(255, 255, 255, 0.055);
  --sb-active-bg: rgba(47, 111, 237, 0.2);
  --sb-active-text: #8ab4ff;
  --sb-opened-bg: rgba(255, 255, 255, 0.04);
  --sb-opened-text: #dbe6f5;
  --sb-tool: #8fa0b8;
  --sb-tool-hover: #cfe0ff;
  --sb-tool-hover-bg: rgba(255, 255, 255, 0.07);
  --sb-tool-border: rgba(255, 255, 255, 0.1);
  --sb-trigger-bg: rgba(255, 255, 255, 0.04);
  --sb-trigger-hover: rgba(255, 255, 255, 0.08);
  --sb-trigger-border: rgba(255, 255, 255, 0.1);
  --sb-user-name: #e8eef9;
  --sb-user-role: #8394ad;
  --sb-avatar-bg: rgba(75, 139, 255, 0.18);
  --sb-avatar-color: #8ab4ff;
}

.main-area {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  height: 100vh;
  overflow: hidden;
}

.content {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  overflow-x: hidden;
  background: var(--bg);
}

.topbar {
  height: 56px;
  flex: 0 0 56px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 0 18px 0 10px;
  border-bottom: none;
  background: transparent;
}

.topbar-left {
  display: flex;
  align-items: center;
}

.topbar-tool {
  width: 34px;
  height: 34px;
  display: flex;
  align-items: center;
  justify-content: center;
  border: 1px solid var(--line);
  border-radius: 999px;
  background: var(--surface);
  color: var(--ink-2);
  cursor: pointer;
  box-shadow: var(--shadow-soft);
  transition: background 0.16s ease, color 0.16s ease, border-color 0.16s ease;
}

.topbar-tool:hover {
  background: var(--ink);
  border-color: var(--ink);
  color: #fff;
}

.topbar-right {
  display: flex;
  align-items: center;
  gap: 10px;
}

.account-wrap {
  position: relative;
}

.account-panel {
  position: absolute;
  right: 0;
  top: calc(100% + 8px);
  width: 200px;
  padding: 6px;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: 10px;
  box-shadow: 0 12px 32px rgba(15, 23, 42, 0.22);
  z-index: 3000;
}

.account-panel-head {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 8px 10px 10px;
  border-bottom: 1px solid var(--line);
  margin-bottom: 4px;
}

.account-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  width: 100%;
  padding: 8px 10px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--ink-2);
  font-size: 13px;
  text-align: left;
  cursor: pointer;
}

.account-item:hover {
  background: var(--surface-2);
  color: var(--brand);
}

.account-item.account-divider {
  margin-top: 4px;
  padding-top: 10px;
  border-top: 1px solid var(--line);
  border-radius: 0 0 6px 6px;
}

.account-arrow.open {
  transform: rotate(180deg);
}

.account-trigger {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 5px 8px;
  border: 1px solid transparent;
  border-radius: 10px;
  background: transparent;
  cursor: pointer;
}

.account-trigger:hover {
  background: var(--surface-2);
  border-color: var(--line);
}

.account-avatar {
  background: var(--brand-soft);
  color: var(--brand);
  font-weight: 600;
  flex-shrink: 0;
}

.account-meta {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  line-height: 1.25;
}

.account-name {
  font-size: 13px;
  font-weight: 600;
  color: var(--ink);
}

.account-role {
  font-size: 11px;
  color: var(--ink-3);
}

.account-arrow {
  color: var(--ink-3);
}

.choice-group {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.pw-tip {
  margin: 0 0 16px;
  color: var(--ink-3);
  font-size: 13px;
  line-height: 1.6;
}

.fade-enter-active,
.fade-leave-active {
  transition: opacity 0.12s ease;
}

.fade-enter-from,
.fade-leave-to {
  opacity: 0;
}
</style>

<style>
/* 账户下拉与弹窗会被 teleport 到 body，scoped 样式覆盖不到，这里用全局样式。 */
.account-menu-head {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 10px 16px;
  height: auto;
  line-height: 1.4;
  cursor: default;
}

.account-menu-head.is-disabled {
  opacity: 1;
}

.account-menu-label {
  font-size: 11px;
  color: var(--ink-3);
}

.account-menu-value {
  font-size: 13px;
  font-weight: 600;
  color: var(--ink);
}

.profile-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.profile-list > div {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 16px;
  font-size: 13px;
}

.profile-list span {
  color: var(--ink-3);
}

.info-body {
  margin: 0;
  white-space: pre-line;
  line-height: 1.8;
  color: var(--ink-2);
}

.more-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.account-menu {
  overflow: visible;
}

.submenu-wrap {
  position: relative;
}

.submenu-panel {
  position: absolute;
  right: calc(100% + 6px);
  top: -6px;
  min-width: 140px;
  padding: 6px;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: 8px;
  box-shadow: 0 8px 24px rgba(15, 23, 42, 0.18);
  z-index: 3000;
}

.account-menu .el-dropdown-menu__item.menu-divided {
  border-top: 1px solid var(--line);
  margin-top: 4px;
  padding-top: 9px;
}

.submenu-list {
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.submenu-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 7px 10px;
  border: none;
  border-radius: 6px;
  background: transparent;
  color: var(--ink-2);
  font-size: 13px;
  cursor: pointer;
}

.submenu-item:hover {
  background: var(--surface-2);
  color: var(--brand);
}

.submenu-item.active {
  color: var(--brand);
  font-weight: 600;
}

.submenu-arrow {
  margin-left: auto;
  color: var(--ink-3);
}

.theme-mode-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 16px;
  padding-bottom: 14px;
  border-bottom: 1px solid var(--line);
  font-size: 13px;
  color: var(--ink-2);
}

.skin-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}

.skin-item {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 10px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--surface);
  color: var(--ink);
  font-size: 13px;
  cursor: pointer;
}

.skin-item.active {
  border-color: var(--brand);
  box-shadow: 0 0 0 1px var(--brand);
}

.skin-dot {
  width: 18px;
  height: 18px;
  border-radius: 50%;
  border: 1px solid rgba(0, 0, 0, 0.08);
  flex-shrink: 0;
}

.skin-check {
  margin-left: auto;
  color: var(--brand);
}

.skin-custom {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-top: 18px;
  font-size: 13px;
  color: var(--ink-2);
}

.more-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 10px 12px;
  border: 1px solid var(--line);
  border-radius: 8px;
}
</style>

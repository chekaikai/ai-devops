<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useQuery } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { ElMessage } from 'element-plus'
import { useAuthStore } from '@/stores/auth'
import { request } from '@/lib/api'
import type { ApprovalList } from '@/lib/types'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const collapsed = ref(false)

// 待办角标：只有审批人和管理员需要看，viewer/operator 不发这个请求。
const { data: approvals } = useQuery({
  queryKey: ['approvals', 'pending-badge'],
  queryFn: () => request<ApprovalList>('/api/approvals?status=pending'),
  enabled: computed(() => auth.canApprove),
  refetchInterval: 30_000,
})

const pendingCount = computed(() => approvals.value?.pendingCount ?? 0)

// 深色页面（监控大屏）：顶部栏背景跟随页面变深，保持一致、不突兀。
const isDarkPage = computed(() => route.name === 'monitor')

const roleLabel = computed<Record<string, string>>(() => ({
  admin: t('layout.userRole.admin'),
  operator: t('layout.userRole.operator'),
  approver: t('layout.userRole.approver'),
  viewer: t('layout.userRole.viewer'),
}))

const passwordVisible = ref(false)
const pwSaving = ref(false)
const pwForm = reactive({ oldPassword: '', newPassword: '', confirm: '' })

async function handleCommand(command: string) {
  if (command === 'logout') {
    await auth.logout()
    ElMessage.success(t('layout.loggedOut'))
    router.push({ name: 'login' })
    return
  }
  if (command === 'password') {
    Object.assign(pwForm, { oldPassword: '', newPassword: '', confirm: '' })
    passwordVisible.value = true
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
    ElMessage.error(e instanceof Error ? e.message : t('layout.changeFailed'))
  } finally {
    pwSaving.value = false
  }
}
</script>

<template>
  <el-container class="shell">
    <el-aside :width="collapsed ? '64px' : '212px'" class="side">
      <div class="brand" :class="{ compact: collapsed }">
        <div class="logo">OP</div>
        <div v-if="!collapsed" class="brand-text">
          <div class="brand-name">{{ t('layout.brandName') }}</div>
          <div class="brand-sub">{{ t('layout.brandSub') }}</div>
        </div>
      </div>

      <el-menu
        :default-active="route.path"
        :collapse="collapsed"
        :collapse-transition="false"
        background-color="transparent"
        text-color="#a9b6c9"
        active-text-color="#ffffff"
        router
        class="nav"
      >
        <el-menu-item index="/">
          <el-icon><Odometer /></el-icon>
          <template #title>{{ t('menu.dashboard') }}</template>
        </el-menu-item>

        <el-menu-item-group :title="t('menu.infrastructure')">
          <el-menu-item index="/hosts">
            <el-icon><Monitor /></el-icon>
            <template #title>{{ t('menu.hosts') }}</template>
          </el-menu-item>
          <el-menu-item index="/k8s">
            <el-icon><Connection /></el-icon>
            <template #title>{{ t('menu.k8s') }}</template>
          </el-menu-item>
          <el-menu-item index="/monitor">
            <el-icon><DataLine /></el-icon>
            <template #title>{{ t('menu.monitor') }}</template>
          </el-menu-item>
          <el-menu-item index="/monitor-config">
            <el-icon><TrendCharts /></el-icon>
            <template #title>{{ t('menu.monitorConfig') }}</template>
          </el-menu-item>
        </el-menu-item-group>

        <el-menu-item-group :title="t('menu.releaseGroup')">
          <el-menu-item index="/services">
            <el-icon><Grid /></el-icon>
            <template #title>{{ t('menu.services') }}</template>
          </el-menu-item>
          <el-menu-item index="/releases">
            <el-icon><Promotion /></el-icon>
            <template #title>{{ t('menu.releases') }}</template>
          </el-menu-item>
          <el-menu-item index="/approvals">
            <el-icon><Stamp /></el-icon>
            <template #title>
              <span class="nav-row">
                <span>{{ t('menu.approvals') }}</span>
                <el-badge v-if="pendingCount > 0" :value="pendingCount" class="nav-badge" />
              </span>
            </template>
          </el-menu-item>
          <el-menu-item index="/configs">
            <el-icon><Document /></el-icon>
            <template #title>{{ t('menu.configs') }}</template>
          </el-menu-item>
          <el-menu-item index="/integrations">
            <el-icon><Link /></el-icon>
            <template #title>{{ t('menu.integrations') }}</template>
          </el-menu-item>
          <el-menu-item index="/registries">
            <el-icon><Box /></el-icon>
            <template #title>{{ t('menu.registries') }}</template>
          </el-menu-item>
        </el-menu-item-group>

        <el-menu-item-group :title="t('menu.aiopsGroup')">
          <el-menu-item index="/aiops">
            <el-icon><MagicStick /></el-icon>
            <template #title>{{ t('menu.aiops') }}</template>
          </el-menu-item>
        </el-menu-item-group>

        <el-menu-item-group v-if="auth.isAdmin" :title="t('menu.systemGroup')">
          <el-menu-item index="/users">
            <el-icon><UserFilled /></el-icon>
            <template #title>{{ t('menu.users') }}</template>
          </el-menu-item>
          <el-menu-item index="/audit">
            <el-icon><Tickets /></el-icon>
            <template #title>{{ t('menu.audit') }}</template>
          </el-menu-item>
          <el-menu-item index="/settings">
            <el-icon><Setting /></el-icon>
            <template #title>{{ t('menu.settings') }}</template>
          </el-menu-item>
        </el-menu-item-group>
      </el-menu>

      <div class="side-foot">
        <el-button text class="collapse-btn" @click="collapsed = !collapsed">
          <el-icon><component :is="collapsed ? 'Expand' : 'Fold'" /></el-icon>
        </el-button>
      </div>
    </el-aside>

    <el-container class="content">
      <el-header class="topbar" :class="{ dark: isDarkPage }">
        <div class="topbar-right">
          <el-tag
            v-if="pendingCount > 0"
            type="danger"
            effect="light"
            round
            size="small"
            class="pending-tag"
            @click="router.push('/approvals')"
          >
            {{ pendingCount }} {{ t('layout.pendingApprovals') }}
          </el-tag>

          <el-dropdown trigger="click" @command="handleCommand">
            <div class="user">
              <el-avatar :size="28" class="avatar">{{ auth.user?.name?.slice(0, 1) }}</el-avatar>
              <div class="user-meta">
                <div class="user-name">{{ auth.user?.name }}</div>
                <div class="user-role">{{ roleLabel[auth.user?.role ?? 'viewer'] }}</div>
              </div>
              <el-icon class="chev"><ArrowDown /></el-icon>
            </div>
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item disabled>{{ auth.user?.email }}</el-dropdown-item>
                <el-dropdown-item divided command="password">{{ t('layout.changePassword') }}</el-dropdown-item>
                <el-dropdown-item command="logout">{{ t('layout.logout') }}</el-dropdown-item>
              </el-dropdown-menu>
            </template>
          </el-dropdown>
        </div>
      </el-header>

      <el-main class="main">
        <router-view v-slot="{ Component }">
          <transition name="fade" mode="out-in">
            <component :is="Component" />
          </transition>
        </router-view>
      </el-main>
    </el-container>
  </el-container>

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
</template>

<style scoped>
.pw-tip {
  margin: 0 0 16px;
  color: var(--ink-3, #8a94a6);
  font-size: 13px;
  line-height: 1.6;
}

.shell {
  height: 100vh;
}

.side {
  background: #0d1626;
  display: flex;
  flex-direction: column;
  transition: width 0.16s ease;
  overflow: hidden;
}

.brand {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 18px 18px 14px;
}

.brand.compact {
  justify-content: center;
  padding-left: 0;
  padding-right: 0;
}

.logo {
  width: 30px;
  height: 30px;
  border-radius: 8px;
  background: linear-gradient(135deg, #2f6fed, #22b8cf);
  color: #fff;
  font-weight: 700;
  font-size: 12px;
  display: flex;
  align-items: center;
  justify-content: center;
  letter-spacing: 0.04em;
}

.brand-name {
  color: #fff;
  font-weight: 650;
  font-size: 14px;
  letter-spacing: 0.01em;
}

.brand-sub {
  color: #64748b;
  font-size: 11px;
  margin-top: 2px;
}

.nav {
  border-right: none;
  flex: 1;
  overflow-y: auto;
  overflow-x: hidden;
}

.nav::-webkit-scrollbar {
  width: 4px;
}

.nav::-webkit-scrollbar-thumb {
  background: rgba(255, 255, 255, 0.12);
  border-radius: 4px;
}

.nav :deep(.el-menu-item-group__title) {
  padding: 12px 18px 4px;
  font-size: 10px;
  letter-spacing: 0.1em;
  color: #4d6280;
  text-transform: uppercase;
}

.nav :deep(.el-menu-item) {
  height: 42px;
  line-height: 42px;
  margin: 2px 8px;
  border-radius: 8px;
}

.nav :deep(.el-menu-item.is-active) {
  background: rgba(47, 111, 237, 0.22);
}

.nav :deep(.el-menu-item:hover) {
  background: rgba(255, 255, 255, 0.06);
}

.nav-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  width: 100%;
}

.nav-badge {
  margin-left: 8px;
  display: inline-flex;
  align-items: center;
  line-height: 1;
  /* 覆盖 el-badge 默认的上标 sup 定位：让数字徽标与文字基线垂直居中对齐。 */
  vertical-align: middle;
}

.nav-badge :deep(.el-badge__content) {
  position: static;
  transform: none;
  height: 18px;
  min-width: 18px;
  padding: 0 5px;
  line-height: 18px;
  font-size: 11px;
  border-radius: 9px;
  background: #f56c6c;
  border: none;
}

.side-foot {
  padding: 8px 12px 14px;
  display: flex;
  justify-content: flex-end;
}

.collapse-btn {
  color: #64748b;
}

.content {
  flex-direction: column;
}

.topbar {
  height: 56px;
  background: var(--surface);
  border-bottom: 1px solid #eef1f6;
  display: flex;
  align-items: center;
  justify-content: flex-end;
  padding: 0 22px;
  flex-shrink: 0;
}

/* 深色页面（监控大屏）：顶部栏与页面背景同色，视觉一体。 */
.topbar.dark {
  background: #080f1e;
  border-bottom: 1px solid #1b2c47;
}

.topbar.dark .user-name {
  color: #e6ecf5;
}

.topbar.dark .user-role,
.topbar.dark .chev {
  color: #64748b;
}

.topbar.dark .user:hover {
  background: rgba(255, 255, 255, 0.06);
}

.topbar-right {
  display: flex;
  align-items: center;
  gap: 14px;
}

.pending-tag {
  cursor: pointer;
}

.pending-tag:hover {
  opacity: 0.85;
}

.user {
  display: flex;
  align-items: center;
  gap: 9px;
  cursor: pointer;
  padding: 4px 6px;
  border-radius: 8px;
}

.user:hover {
  background: #f3f5f9;
}

.avatar {
  background: var(--brand-soft);
  color: var(--brand);
  font-weight: 600;
}

.user-meta {
  line-height: 1.25;
}

.user-name {
  font-size: 13px;
  font-weight: 600;
}

.user-role {
  font-size: 11px;
  color: var(--ink-3);
}

.chev {
  color: var(--ink-3);
}

.main {
  position: relative;
  padding: 0;
  overflow-y: auto;
  background: var(--bg);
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

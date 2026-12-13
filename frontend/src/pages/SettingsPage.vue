<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useMutation, useQuery } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { ElMessage } from 'element-plus'
import { request } from '@/lib/api'
import type { SettingField, SettingGroup, SettingsView } from '@/lib/types'
import { toastError } from '@/lib/toast'

const { t, te } = useI18n()

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['settings'],
  queryFn: () => request<SettingsView>('/api/settings'),
})

const groups = computed(() => data.value?.groups ?? [])

// 编辑态：把后端返回的值拷贝到本地；敏感项不回传明文，只记录是否已配置。
const values = reactive<Record<string, string>>({})
const original = reactive<Record<string, string>>({})
const configuredSecrets = reactive<Record<string, boolean>>({})

function syncFromServer() {
  for (const group of groups.value) {
    for (const field of group.fields) {
      if (field.secret) {
        values[field.key] = ''
        original[field.key] = ''
        configuredSecrets[field.key] = field.configured
      } else {
        values[field.key] = field.value
        original[field.key] = field.value
      }
    }
  }
}

watch(groups, () => syncFromServer(), { immediate: true })

// ── 脏值判断：只提交改动过的字段 ─────────────────────────────

function isDirty(field: SettingField): boolean {
  if (field.secret) {
    // 敏感项留空 = 保持原值；填了才提交。
    return (values[field.key] ?? '').trim() !== ''
  }
  // 数字输入会被 el-input-number 归一化成 number，比较时统一转字符串。
  return String(values[field.key] ?? '') !== String(original[field.key] ?? '')
}

function groupDirty(group: SettingGroup): boolean {
  return group.fields.some(isDirty)
}

const dirtyCount = computed(() => groups.value
  .flatMap((group) => group.fields)
  .filter(isDirty).length)

// ── 搜索与分组导航 ──────────────────────────────────────────

const keyword = ref('')
const activeGroup = ref('')

const visibleGroups = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  // 自动巡检开关已移到 AIOps 页面，这里不再展示。
  const base = groups.value.filter((group) => group.key !== 'inspection')
  if (!kw) return base
  return base
    .map((group) => ({
      ...group,
      fields: group.fields.filter((field) => [field.label, field.description, field.key]
        .some((value) => (value ?? '').toLowerCase().includes(kw))),
    }))
    .filter((group) => group.fields.length > 0)
})

const GROUP_ICONS: Record<string, string> = {
  runtime: 'Cpu',
  platform: 'OfficeBuilding',
  security: 'Lock',
  notify: 'Bell',
  email: 'Message',
  wecom: 'ChatDotRound',
  dingtalk: 'Bell',
  feishu: 'Promotion',
  webhook: 'Link',
  inspection: 'Timer',
  assistant: 'MagicStick',
}

function groupIcon(key: string): string {
  return GROUP_ICONS[key] ?? 'Setting'
}

function groupLabel(group: SettingGroup): string {
  const key = `settings.group.${group.key}`
  return te(key) ? t(key) : group.label
}

let observer: IntersectionObserver | null = null

function observeCards() {
  if (!observer) return
  observer.disconnect()
  document.querySelectorAll<HTMLElement>('.settings-card[data-group]').forEach((el) => observer?.observe(el))
}

function scrollToGroup(key: string) {
  activeGroup.value = key
  document.getElementById(`settings-group-${key}`)?.scrollIntoView({ behavior: 'smooth', block: 'start' })
}

onMounted(() => {
  observer = new IntersectionObserver((entries) => {
    const visible = entries
      .filter((entry) => entry.isIntersecting)
      .sort((a, b) => a.boundingClientRect.top - b.boundingClientRect.top)
    const first = visible[0]?.target as HTMLElement | undefined
    if (first?.dataset.group) activeGroup.value = first.dataset.group
  }, { rootMargin: '-100px 0px -55% 0px', threshold: 0 })
})

onBeforeUnmount(() => {
  observer?.disconnect()
  observer = null
})

watch([visibleGroups, isLoading], async () => {
  await nextTick()
  if (!activeGroup.value && visibleGroups.value.length) activeGroup.value = visibleGroups.value[0].key
  observeCards()
}, { immediate: true })

// ── 保存 / 重置 ─────────────────────────────────────────────

const save = useMutation({
  mutationFn: () => {
    const payload: Record<string, string> = {}
    for (const field of groups.value.flatMap((group) => group.fields)) {
      if (!isDirty(field)) continue
      const raw = String(values[field.key] ?? '')
      payload[field.key] = field.secret ? raw.trim() : raw
    }
    return request('/api/settings', { method: 'PATCH', body: { values: payload } })
  },
  onSuccess: async () => {
    ElMessage.success(t('settings.saved'))
    await refetch()
    syncFromServer()
  },
  onError: (e) => toastError(e, t('common.failed')),
})

function resetAll() {
  for (const group of groups.value) {
    for (const field of group.fields) {
      values[field.key] = field.secret ? '' : (original[field.key] ?? '')
    }
  }
  ElMessage.info(t('settings.resetDone'))
}

// ── 通知渠道测试 ────────────────────────────────────────────

const testing = reactive<Record<string, boolean>>({})

// 渠道字段 → 渠道标识：只有这三项旁边显示「发送测试」。
const channelKey: Record<string, string> = {
  webhook_url: 'webhook',
  wecom_bot_key: 'wecom',
  wecom_webhook: 'wecom',
  smtp_host: 'smtp',
  dingtalk_webhook: 'dingtalk',
  dingtalk_secret: 'dingtalk',
  feishu_webhook: 'feishu',
}

async function testChannel(channel: string) {
  if (testing[channel]) return
  testing[channel] = true
  try {
    await request('/api/settings/test-notify', { method: 'POST', body: { channel } })
    ElMessage.success(t('settings.testSuccess'))
  } catch (e) {
    toastError(e, t('settings.testFailed'))
  } finally {
    testing[channel] = false
  }
}

function controlPlaceholder(field: SettingField): string {
  if (field.secret) {
    return configuredSecrets[field.key] ? t('settings.configuredPlaceholder') : t('settings.notConfigured')
  }
  return ''
}
</script>

<template>
  <div class="page settings-page" v-loading="isLoading">
    <section class="hero">
      <div class="hero-main">
        <span class="hero-icon"><el-icon><Setting /></el-icon></span>
        <div>
          <h1 class="hero-title">{{ t('settings.title') }}</h1>
          <p class="hero-desc">{{ t('settings.desc') }}</p>
        </div>
      </div>
      <div class="hero-actions">
        <span v-if="dirtyCount" class="dirty-hint">{{ t('settings.unsaved', { n: dirtyCount }) }}</span>
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>{{ t('settings.reload') }}
        </el-button>
        <el-button :disabled="!dirtyCount || save.isPending.value" @click="resetAll">
          {{ t('settings.reset') }}
        </el-button>
        <el-button type="primary" :disabled="!dirtyCount" :loading="save.isPending.value" @click="save.mutate()">
          <el-icon><Check /></el-icon>{{ t('settings.saveChanges') }}
        </el-button>
      </div>
    </section>

    <div class="settings-layout">
      <aside class="settings-nav">
        <el-input v-model="keyword" clearable :placeholder="t('settings.search')" class="nav-search">
          <template #prefix><el-icon><Search /></el-icon></template>
        </el-input>

        <button
          v-for="group in visibleGroups"
          :key="group.key"
          type="button"
          class="nav-item"
          :class="{ active: activeGroup === group.key }"
          @click="scrollToGroup(group.key)"
        >
          <el-icon><component :is="groupIcon(group.key)" /></el-icon>
          <span class="nav-label">{{ groupLabel(group) }}</span>
          <span v-if="groupDirty(group)" class="nav-dirty" :title="t('settings.dirty')"></span>
          <span class="nav-count">{{ group.fields.length }}</span>
        </button>

        <div v-if="!visibleGroups.length && !isLoading" class="nav-empty tiny muted">
          {{ t('settings.noMatch') }}
        </div>

        <div class="nav-foot tiny muted">
          <el-icon><InfoFilled /></el-icon>
          <span>{{ t('settings.footHint') }}</span>
        </div>
      </aside>

      <div class="settings-content">
        <section
          v-for="group in visibleGroups"
          :id="`settings-group-${group.key}`"
          :key="group.key"
          class="settings-card"
          :data-group="group.key"
        >
          <header class="card-head">
            <div class="card-title">
              <span class="card-icon"><el-icon><component :is="groupIcon(group.key)" /></el-icon></span>
              <div>
                <h2>{{ groupLabel(group) }}</h2>
                <p class="card-sub">{{ t('settings.fieldCount', { n: group.fields.length }) }}</p>
              </div>
            </div>
            <el-tag v-if="groupDirty(group)" type="warning" effect="plain" size="small">
              {{ t('settings.dirty') }}
            </el-tag>
          </header>

          <div class="setting-rows">
            <div v-for="field in group.fields" :key="field.key" class="setting-row">
              <div class="row-meta">
                <div class="row-label">
                  <span>{{ field.label }}</span>
                  <el-tag v-if="field.secret && configuredSecrets[field.key]" size="small" type="success" effect="plain">
                    {{ t('settings.configured') }}
                  </el-tag>
                </div>
                <div class="row-desc">{{ field.description }}</div>
                <div class="row-key mono">{{ field.key }}</div>
              </div>

              <div class="row-control">
                <el-select
                  v-if="field.kind === 'select'"
                  v-model="values[field.key]"
                  class="control-select"
                >
                  <el-option v-for="option in field.options ?? []" :key="option" :label="option" :value="option" />
                </el-select>

                <el-switch
                  v-else-if="field.kind === 'switch'"
                  :model-value="values[field.key] === 'true'"
                  @update:model-value="(v: boolean) => (values[field.key] = String(v))"
                />

                <el-input-number
                  v-else-if="field.kind === 'number'"
                  v-model="values[field.key]"
                  :min="0"
                  controls-position="right"
                  class="control-number"
                />

                <el-input
                  v-else-if="field.kind === 'password'"
                  v-model="values[field.key]"
                  type="password"
                  show-password
                  autocomplete="new-password"
                  class="control-input"
                  :placeholder="controlPlaceholder(field)"
                />

                <el-input
                  v-else
                  v-model="values[field.key]"
                  class="control-input"
                  :placeholder="controlPlaceholder(field)"
                />

                <el-tooltip v-if="channelKey[field.key]" :content="t('settings.testHint')" placement="top">
                  <el-button
                    size="small"
                    :loading="testing[channelKey[field.key]]"
                    @click="testChannel(channelKey[field.key])"
                  >
                    {{ t('common.test') }}
                  </el-button>
                </el-tooltip>
              </div>
            </div>
          </div>
        </section>

        <el-empty v-if="!groups.length && !isLoading" :description="t('settings.empty')" />

        <transition name="save-bar">
          <div v-if="dirtyCount" class="save-bar">
            <span class="save-bar-text">
              <el-icon><WarningFilled /></el-icon>
              {{ t('settings.unsaved', { n: dirtyCount }) }}
            </span>
            <div class="save-bar-actions">
              <el-button size="small" :disabled="save.isPending.value" @click="resetAll">{{ t('settings.reset') }}</el-button>
              <el-button size="small" type="primary" :loading="save.isPending.value" @click="save.mutate()">
                {{ t('settings.saveChanges') }}
              </el-button>
            </div>
          </div>
        </transition>
      </div>
    </div>
  </div>
</template>

<style scoped>
.settings-layout {
  display: grid;
  grid-template-columns: 226px minmax(0, 1fr);
  gap: 16px;
  align-items: start;
}

/* ── 左侧分组导航 ─────────────────────────────────────────── */

.settings-nav {
  position: sticky;
  top: 4px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding: 12px;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: 14px;
}

.nav-search {
  margin-bottom: 6px;
}

.nav-item {
  display: flex;
  align-items: center;
  gap: 9px;
  width: 100%;
  height: 38px;
  padding: 0 10px;
  border: 1px solid transparent;
  border-radius: 9px;
  background: transparent;
  color: var(--ink-2);
  font-size: 13px;
  text-align: left;
  cursor: pointer;
  transition: background 0.16s ease, color 0.16s ease, border-color 0.16s ease;
}

.nav-item:hover {
  background: var(--surface-2);
  color: var(--ink);
}

.nav-item.active {
  background: var(--brand-soft);
  border-color: rgba(75, 139, 255, 0.3);
  color: var(--brand);
  font-weight: 600;
}

.nav-item :deep(.el-icon) {
  font-size: 15px;
}

.nav-label {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.nav-count {
  min-width: 18px;
  height: 18px;
  padding: 0 5px;
  border-radius: 9px;
  background: var(--surface-3);
  color: var(--ink-3);
  font-size: 11px;
  line-height: 18px;
  text-align: center;
}

.nav-dirty {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--warn);
  flex-shrink: 0;
}

.nav-foot {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  margin-top: 8px;
  padding: 10px 4px 2px;
  border-top: 1px solid var(--line);
  line-height: 1.5;
}

.nav-empty {
  padding: 12px 4px;
}

/* ── 右侧设置卡片 ─────────────────────────────────────────── */

.settings-content {
  min-width: 0;
}

.settings-card {
  margin-bottom: 14px;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: 14px;
  overflow: hidden;
  scroll-margin-top: 12px;
}

.card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 14px 18px;
  border-bottom: 1px solid var(--line);
  background: linear-gradient(180deg, var(--surface-2) 0%, var(--surface) 100%);
}

.card-title {
  display: flex;
  align-items: center;
  gap: 11px;
}

.card-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 32px;
  height: 32px;
  border-radius: 9px;
  background: var(--brand-soft);
  color: var(--brand);
  font-size: 16px;
}

.card-title h2 {
  margin: 0;
  font-size: 14.5px;
  font-weight: 650;
  color: var(--ink);
}

.card-sub {
  margin: 2px 0 0;
  font-size: 11.5px;
  color: var(--ink-3);
}

.setting-row {
  display: grid;
  grid-template-columns: minmax(200px, 1fr) minmax(240px, 400px);
  gap: 20px;
  align-items: center;
  padding: 14px 18px;
  border-bottom: 1px solid var(--line);
}

.setting-row:last-child {
  border-bottom: none;
}

.row-meta {
  min-width: 0;
}

.row-label {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 13px;
  font-weight: 600;
  color: var(--ink);
}

.row-desc {
  margin-top: 3px;
  font-size: 12px;
  line-height: 1.55;
  color: var(--ink-3);
}

.row-key {
  margin-top: 4px;
  font-size: 10.5px;
  color: var(--ink-3);
  opacity: 0.65;
}

.row-control {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  min-width: 0;
}

.control-input,
.control-select {
  width: 100%;
  max-width: 360px;
}

.control-number {
  width: 160px;
}

.dirty-hint {
  font-size: 12px;
  color: var(--warn);
}

/* ── 底部保存条 ───────────────────────────────────────────── */

.save-bar {
  position: sticky;
  bottom: 8px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-top: 4px;
  padding: 12px 16px;
  background: var(--surface);
  border: 1px solid rgba(75, 139, 255, 0.35);
  border-radius: 12px;
  box-shadow: 0 10px 28px rgba(0, 0, 0, 0.28);
}

.save-bar-text {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  font-size: 12.5px;
  color: var(--warn);
}

.save-bar-actions {
  display: flex;
  gap: 8px;
}

.save-bar-enter-active,
.save-bar-leave-active {
  transition: opacity 0.18s ease, transform 0.18s ease;
}

.save-bar-enter-from,
.save-bar-leave-to {
  opacity: 0;
  transform: translateY(8px);
}

@media (max-width: 1080px) {
  .settings-layout {
    grid-template-columns: minmax(0, 1fr);
  }

  .settings-nav {
    position: static;
    flex-direction: row;
    flex-wrap: wrap;
  }

  .nav-search {
    width: 100%;
    margin-bottom: 2px;
  }

  .nav-item {
    width: auto;
    flex: 0 0 auto;
  }

  .nav-foot {
    display: none;
  }

  .setting-row {
    grid-template-columns: minmax(0, 1fr);
    gap: 10px;
  }

  .row-control {
    justify-content: flex-start;
  }
}
</style>

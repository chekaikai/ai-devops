<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { ElMessage, ElMessageBox } from 'element-plus'
import { request } from '@/lib/api'
import { useAuthStore } from '@/stores/auth'
import ReleaseStatusTag from '@/components/ReleaseStatusTag.vue'
import type {
  AiopsModel,
  AssistantActionProposal,
  AssistantActionResult,
  AssistantActionResponse,
  AssistantChatResponse,
  AssistantModel,
  AssistantStatus,
  AssistantToolTrace,
} from '@/lib/types'

const { t, te } = useI18n()
const router = useRouter()
const auth = useAuthStore()

const STORAGE_KEY = 'assistant.history.v1'

interface ChatMessage {
  role: 'user' | 'assistant'
  content: string
  tools?: AssistantToolTrace[]
  actions?: AssistantActionProposal[]
  error?: boolean
  model?: string
}

/** 单个提案的执行状态：执行中 / 成功结果 / 失败原因 / 用户主动收起。 */
interface ActionState {
  running?: boolean
  result?: AssistantActionResult
  error?: string
  dismissed?: boolean
}

const actionStates = ref<Record<string, ActionState>>({})

function actionState(token: string): ActionState {
  return actionStates.value[token] ?? {}
}

const statusQuery = useQuery({
  queryKey: ['assistant-status'],
  queryFn: () => request<{ status: AssistantStatus }>('/api/assistant/status'),
  staleTime: 0,
  retry: false,
})

const status = computed<AssistantStatus | null>(() => statusQuery.data.value?.status ?? null)

const modelsQuery = useQuery({
  queryKey: ['assistant-models'],
  queryFn: () => request<{ items: AssistantModel[] }>('/api/assistant/models'),
  staleTime: 0,
  retry: false,
})

const models = computed(() => modelsQuery.data.value?.items ?? [])

// 没有可用模型时，再看一眼全量配置：区分「完全没配」和「配了但被停用」。
const allModelsQuery = useQuery({
  queryKey: ['aiops-models'],
  queryFn: () => request<{ items: AiopsModel[] }>('/api/aiops/models'),
  staleTime: 0,
  retry: false,
  enabled: computed(() => !models.value.length),
})

const disabledModels = computed(() =>
  models.value.length ? [] : (allModelsQuery.data.value?.items ?? []).filter((m) => !m.enabled),
)

const MODEL_KEY = 'assistant.modelId'
const selectedModelId = ref('')
try {
  selectedModelId.value = localStorage.getItem(MODEL_KEY) ?? ''
} catch {
  selectedModelId.value = ''
}

watch(models, (list) => {
  if (!list.length) return
  if (!selectedModelId.value || !list.some((m) => m.id === selectedModelId.value)) {
    selectedModelId.value = (list.find((m) => m.isDefault) ?? list[0]).id
  }
}, { immediate: true })

watch(selectedModelId, (value) => {
  try {
    if (value) localStorage.setItem(MODEL_KEY, value)
  } catch {
    // ignore
  }
})

function loadHistory(): ChatMessage[] {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (!raw) return []
    const parsed = JSON.parse(raw) as ChatMessage[]
    if (!Array.isArray(parsed)) return []
    return parsed.filter((m) => (m.role === 'user' || m.role === 'assistant') && typeof m.content === 'string').slice(-40)
  } catch {
    return []
  }
}

const messages = ref<ChatMessage[]>(loadHistory())
const input = ref('')
const sending = ref(false)
const scrollEl = ref<HTMLElement | null>(null)
const expanded = ref<Record<number, boolean>>({})

watch(messages, () => {
  try {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(messages.value.slice(-40)))
  } catch {
    // 存储不可用不影响对话。
  }
}, { deep: true })

const suggestions = computed(() => [1, 2, 3, 4, 5, 6].map((i) => t(`assistant.suggest${i}`)))

function toolLabel(name: string): string {
  const key = `assistant.tools.${name}`
  return te(key) ? t(key) : name
}

function scrollToBottom() {
  nextTick(() => {
    const el = scrollEl.value
    if (el) el.scrollTop = el.scrollHeight
  })
}

async function send() {
  const text = input.value.trim()
  if (!text || sending.value) return
  if (!models.value.length) {
    ElMessage.warning(status.value?.error || t('assistant.notConfigured'))
    return
  }

  messages.value.push({ role: 'user', content: text })
  input.value = ''
  sending.value = true
  scrollToBottom()

  try {
    const history = messages.value
      .filter((m) => !m.error)
      .map((m) => ({ role: m.role, content: m.content }))
    const res = await request<AssistantChatResponse>('/api/assistant/chat', {
      method: 'POST',
      body: { messages: history, modelId: selectedModelId.value || undefined },
    })
    messages.value.push({
      role: 'assistant',
      content: res.reply.answer,
      tools: res.reply.tools,
      actions: res.reply.actions?.length ? res.reply.actions : undefined,
      model: res.reply.model,
    })
  } catch (e) {
    messages.value.push({
      role: 'assistant',
      content: e instanceof Error ? e.message : t('assistant.error'),
      error: true,
    })
  } finally {
    sending.value = false
    scrollToBottom()
  }
}

function onKeydown(event: KeyboardEvent) {
  // 输入法组合中的回车不能当成发送。
  if (event.key !== 'Enter' || event.shiftKey || event.isComposing) return
  event.preventDefault()
  send()
}

function useSuggestion(text: string) {
  input.value = text
  send()
}

function toggleTools(index: number) {
  expanded.value[index] = !expanded.value[index]
}

async function clearChat() {
  try {
    await ElMessageBox.confirm(t('assistant.clearConfirm'), t('assistant.clear'), { type: 'warning' })
  } catch {
    return
  }
  messages.value = []
  expanded.value = {}
  try {
    localStorage.removeItem(STORAGE_KEY)
  } catch {
    // ignore
  }
  ElMessage.success(t('assistant.cleared'))
}

async function copyAnswer(content: string) {
  try {
    await navigator.clipboard.writeText(content)
    ElMessage.success(t('assistant.copied'))
  } catch {
    ElMessage.warning(t('terminal.clipboardDenied'))
  }
}

function goConfig() {
  router.push('/aiops/agents')
}

// ── 变更提案 ────────────────────────────────────────────────

// 只有「开关打开 + 当前账号有写权限」时才能确认执行，其余情况只展示卡片。
const canExecute = computed(() => !!status.value?.writeEnabled && !!status.value?.canWrite)

function actionTitle(action: AssistantActionProposal): string {
  const key = `assistant.actions.type.${action.type}`
  return te(key) ? t(key) : action.title
}

async function confirmAction(action: AssistantActionProposal) {
  const current = actionState(action.token)
  if (current.running) return
  if (!canExecute.value) {
    ElMessage.warning(t('assistant.actions.needPermission'))
    return
  }
  try {
    await ElMessageBox.confirm(
      action.type === 'rollback'
        ? t('assistant.actions.rollbackConfirm')
        : t('assistant.actions.confirmTip', { title: actionTitle(action) }),
      actionTitle(action),
      { type: action.type === 'rollback' ? 'warning' : 'info' },
    )
  } catch {
    return
  }

  actionStates.value = { ...actionStates.value, [action.token]: { running: true } }
  try {
    const res = await request<AssistantActionResponse>('/api/assistant/actions', {
      method: 'POST',
      body: { token: action.token },
    })
    actionStates.value = { ...actionStates.value, [action.token]: { result: res.result } }
    ElMessage.success(res.result.message)
  } catch (e) {
    actionStates.value = {
      ...actionStates.value,
      [action.token]: { error: e instanceof Error ? e.message : t('assistant.error') },
    }
  }
}

function dismissAction(token: string) {
  actionStates.value = { ...actionStates.value, [token]: { ...actionState(token), dismissed: true } }
}

function openRelease(id: string) {
  router.push(`/releases/${id}`)
}

// 页头直接开关「允许助手发起变更」：不用再跳去设置页，
// 开关值就是 settings 里的 assistant_write_enabled。
const savingWrite = ref(false)

async function onWriteChange(value: string | number | boolean) {
  const enabled = Boolean(value)
  savingWrite.value = true
  try {
    await request('/api/settings', {
      method: 'PATCH',
      body: { values: { assistant_write_enabled: enabled ? 'true' : 'false' } },
    })
    await statusQuery.refetch()
    ElMessage.success(enabled ? t('assistant.writeOn') : t('assistant.writeOff'))
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('assistant.error'))
  } finally {
    savingWrite.value = false
  }
}
</script>

<template>
  <div class="page assistant-page">
    <section class="chat-shell">
      <header class="chat-head">
        <div class="head-copy">
          <span class="chat-logo"><el-icon><ChatDotRound /></el-icon></span>
          <div class="head-text">
            <h1>{{ t('assistant.title') }}</h1>
            <p class="head-desc">{{ t('assistant.desc') }}</p>
          </div>
        </div>
        <div class="head-actions">
          <el-tooltip v-if="auth.isAdmin" :content="t('assistant.writeHint')" placement="bottom">
            <span class="write-switch">
              <span class="write-label">{{ t('assistant.writeToggle') }}</span>
              <el-switch
                :model-value="!!status?.writeEnabled"
                size="small"
                :loading="savingWrite"
                @change="onWriteChange"
              />
            </span>
          </el-tooltip>
          <el-select
            v-if="models.length"
            v-model="selectedModelId"
            size="small"
            class="model-select"
            :placeholder="t('assistant.modelSelect')"
            :disabled="sending"
          >
            <el-option
              v-for="item in models"
              :key="item.id"
              :label="`${item.name} · ${item.model}`"
              :value="item.id"
            >
              <span class="model-option">
                <span>{{ item.name }}</span>
                <span class="model-option-sub mono">{{ item.model }}</span>
                <el-tag v-if="item.isDefault" size="small" effect="plain">{{ t('aiops.default') }}</el-tag>
              </span>
            </el-option>
          </el-select>
          <el-tag v-else-if="status" size="small" effect="plain" type="warning">
            {{ t('settings.notConfigured') }}
          </el-tag>
          <el-button size="small" :disabled="!messages.length" @click="clearChat">
            <el-icon><Delete /></el-icon>{{ t('assistant.clear') }}
          </el-button>
        </div>
      </header>

      <el-alert v-if="!models.length && status && !status.configured" type="warning" :closable="false" show-icon class="config-alert">
        <template #title>
          <div class="config-alert-body">
            <span v-if="disabledModels.length">{{ t('assistant.modelDisabled', { name: disabledModels[0].name }) }}</span>
            <span v-else>{{ status.error || t('assistant.notConfigured') }}</span>
            <el-button size="small" type="primary" plain @click="goConfig">
              {{ disabledModels.length ? t('assistant.goEnable') : t('assistant.goConfig') }}
            </el-button>
          </div>
        </template>
      </el-alert>

      <div ref="scrollEl" class="chat-body">
        <div v-if="!messages.length" class="chat-empty">
          <div class="empty-icon"><el-icon><MagicStick /></el-icon></div>
          <h2>{{ t('assistant.emptyTitle') }}</h2>
          <p class="empty-desc">{{ t('assistant.emptyDesc') }}</p>
          <div class="suggestions">
            <button v-for="s in suggestions" :key="s" type="button" class="suggestion" @click="useSuggestion(s)">
              <el-icon><Search /></el-icon>
              <span>{{ s }}</span>
            </button>
          </div>
        </div>

        <div v-for="(message, index) in messages" :key="index" class="msg" :class="message.role">
          <div class="avatar">
            <el-icon><User v-if="message.role === 'user'" /><MagicStick v-else /></el-icon>
          </div>
          <div class="msg-main">
            <div class="bubble" :class="{ error: message.error }">
              <span class="bubble-text">{{ message.content }}</span>
            </div>

            <div v-if="message.tools?.length" class="tools">
              <button type="button" class="tools-toggle" @click="toggleTools(index)">
                <el-icon><Search /></el-icon>
                <span>{{ t('assistant.toolsUsed', { n: message.tools.length }) }}</span>
                <el-icon class="caret" :class="{ open: expanded[index] }"><ArrowDown /></el-icon>
              </button>
              <div v-show="expanded[index]" class="tools-list">
                <div class="tools-hint">{{ t('assistant.toolHint') }}</div>
                <div v-for="tool in message.tools" :key="tool.name + tool.summary" class="tool-item" :title="tool.summary">
                  <span class="tool-name">{{ toolLabel(tool.name) }}</span>
                  <span class="tool-summary mono">{{ tool.name }}</span>
                </div>
              </div>
            </div>

            <div v-if="message.actions?.length" class="actions">
              <div
                v-for="action in message.actions"
                :key="action.token"
                class="action-card"
                :class="{ danger: action.type === 'rollback' }"
              >
                <div class="action-head">
                  <span class="action-icon">
                    <el-icon><WarningFilled v-if="action.type === 'rollback'" /><Promotion v-else /></el-icon>
                  </span>
                  <div class="action-title-block">
                    <span class="action-title">{{ actionTitle(action) }}</span>
                    <span class="action-sub">{{ t('assistant.actions.subtitle') }}</span>
                  </div>
                  <el-tag
                    v-if="!actionState(action.token).result"
                    size="small"
                    effect="plain"
                    :type="action.type === 'rollback' ? 'danger' : 'warning'"
                  >
                    {{ t('assistant.actions.pending') }}
                  </el-tag>
                </div>

                <div class="action-params">
                  <div v-if="action.service" class="param">
                    <span class="param-label">{{ t('assistant.actions.service') }}</span>
                    <span class="param-value">{{ action.service }}</span>
                  </div>
                  <div v-if="action.env" class="param">
                    <span class="param-label">{{ t('assistant.actions.env') }}</span>
                    <span class="param-value mono">{{ action.env }}</span>
                  </div>
                  <div v-if="action.version" class="param">
                    <span class="param-label">{{ t('assistant.actions.version') }}</span>
                    <span class="param-value mono">{{ action.version }}</span>
                  </div>
                  <div v-if="action.releaseId" class="param">
                    <span class="param-label">{{ t('assistant.actions.release') }}</span>
                    <span class="param-value mono action-id" :title="action.releaseId">{{ action.releaseId }}</span>
                  </div>
                </div>

                <p v-if="action.note" class="action-note">
                  <el-icon><InfoFilled /></el-icon>
                  <span>{{ action.note }}</span>
                </p>

                <div v-if="actionState(action.token).result" class="action-result">
                  <ReleaseStatusTag :status="actionState(action.token).result!.status" />
                  <span class="result-text">{{ actionState(action.token).result!.message }}</span>
                  <el-button link size="small" type="primary" @click="openRelease(actionState(action.token).result!.releaseId)">
                    {{ t('assistant.actions.viewRelease') }}
                  </el-button>
                </div>
                <div v-else-if="actionState(action.token).error" class="action-result error">
                  <el-icon><WarningFilled /></el-icon>
                  <span class="result-text">{{ actionState(action.token).error }}</span>
                </div>
                <div v-else-if="!actionState(action.token).dismissed" class="action-foot">
                  <template v-if="canExecute">
                    <el-button size="small" :disabled="actionState(action.token).running" @click="dismissAction(action.token)">
                      {{ t('assistant.actions.cancel') }}
                    </el-button>
                    <el-button
                      size="small"
                      :type="action.type === 'rollback' ? 'danger' : 'primary'"
                      :loading="actionState(action.token).running"
                      @click="confirmAction(action)"
                    >
                      {{ t('assistant.actions.confirm') }}
                    </el-button>
                  </template>
                  <span v-else class="tiny muted">{{ t('assistant.actions.needPermission') }}</span>
                </div>
              </div>
            </div>

            <div v-if="message.role === 'assistant' && !message.error" class="msg-foot">
              <el-button link size="small" @click="copyAnswer(message.content)">{{ t('assistant.copy') }}</el-button>
            </div>
          </div>
        </div>

        <div v-if="sending" class="msg assistant">
          <div class="avatar"><el-icon><MagicStick /></el-icon></div>
          <div class="msg-main">
            <div class="bubble thinking">
              <span class="pulse-dot"></span>
              <span>{{ t('assistant.thinking') }}</span>
            </div>
          </div>
        </div>
      </div>

      <footer class="chat-foot">
        <el-input
          v-model="input"
          type="textarea"
          :rows="2"
          resize="none"
          :placeholder="t('assistant.placeholder')"
          :disabled="sending"
          @keydown="onKeydown"
        />
        <div class="foot-actions">
          <span class="tiny muted">{{ t('assistant.hint') }}</span>
          <el-button type="primary" :loading="sending" :disabled="!input.trim() || sending" @click="send">
            <el-icon><Position /></el-icon>{{ t('assistant.send') }}
          </el-button>
        </div>
      </footer>
    </section>
  </div>
</template>

<style scoped>
.assistant-page {
  height: 100%;
  max-width: 1180px;
  padding: 16px 20px 18px;
  display: flex;
  flex-direction: column;
  min-height: 0;
}

.chat-shell {
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: 16px;
  overflow: hidden;
}

/* ── 头部 ─────────────────────────────────────────────────── */

.chat-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 14px 18px;
  border-bottom: 1px solid var(--line);
  background: linear-gradient(120deg, var(--surface) 0%, var(--surface-2) 100%);
  flex-shrink: 0;
}

.head-copy {
  display: flex;
  align-items: center;
  gap: 12px;
  min-width: 0;
}

.chat-logo {
  width: 38px;
  height: 38px;
  flex-shrink: 0;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 12px;
  background: linear-gradient(135deg, #2f6fed, #22b8cf);
  color: #fff;
  font-size: 19px;
  box-shadow: 0 6px 16px rgba(47, 111, 237, 0.25);
}

.head-text {
  min-width: 0;
}

.head-text h1 {
  margin: 0;
  font-size: 16px;
  font-weight: 700;
  color: var(--ink);
}

.head-desc {
  margin: 3px 0 0;
  font-size: 12px;
  color: var(--ink-3);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.head-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}

.model-select {
  width: 240px;
}

.write-switch {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 0 8px;
  height: 24px;
  border: 1px solid var(--line);
  border-radius: 999px;
  background: var(--surface-2);
  color: var(--ink-2);
  font-size: 11.5px;
  flex-shrink: 0;
}

.write-label {
  white-space: nowrap;
}

.model-option {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

.model-option-sub {
  color: var(--ink-3);
  font-size: 11px;
}

.config-alert {
  border-radius: 0;
  flex-shrink: 0;
}

.config-alert-body {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
}

/* ── 消息区 ───────────────────────────────────────────────── */

.chat-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding: 20px 22px;
  display: flex;
  flex-direction: column;
  gap: 16px;
  background:
    radial-gradient(circle at 12% 0%, rgba(47, 111, 237, 0.08), transparent 42%),
    var(--surface);
}

.chat-empty {
  margin: auto;
  max-width: 720px;
  text-align: center;
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 8px;
  padding: 12px;
}

.empty-icon {
  width: 52px;
  height: 52px;
  display: grid;
  place-items: center;
  border-radius: 16px;
  background: var(--brand-soft);
  color: var(--brand);
  font-size: 24px;
  margin-bottom: 4px;
}

.chat-empty h2 {
  margin: 0;
  font-size: 16px;
  font-weight: 700;
  color: var(--ink);
}

.empty-desc {
  margin: 0 0 10px;
  font-size: 12.5px;
  color: var(--ink-3);
}

.suggestions {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
  width: 100%;
}

.suggestion {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 10px 12px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--surface-2);
  color: var(--ink-2);
  font-size: 12.5px;
  text-align: left;
  cursor: pointer;
  transition: border-color 0.16s ease, background 0.16s ease, color 0.16s ease;
}

.suggestion:hover {
  border-color: rgba(75, 139, 255, 0.45);
  background: var(--surface-3);
  color: var(--ink);
}

.suggestion :deep(.el-icon) {
  color: var(--brand);
  flex-shrink: 0;
}

.msg {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  max-width: 100%;
}

.msg.user {
  flex-direction: row-reverse;
}

.avatar {
  width: 30px;
  height: 30px;
  flex-shrink: 0;
  display: grid;
  place-items: center;
  border-radius: 9px;
  background: var(--surface-3);
  color: var(--ink-2);
  font-size: 15px;
}

.msg.assistant .avatar {
  background: var(--brand-soft);
  color: var(--brand);
}

.msg-main {
  max-width: 78%;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.msg.user .msg-main {
  align-items: flex-end;
}

.bubble {
  padding: 11px 14px;
  border-radius: 12px;
  border: 1px solid var(--line);
  background: var(--surface-2);
  color: var(--ink);
  font-size: 13.5px;
  line-height: 1.75;
  white-space: pre-wrap;
  word-break: break-word;
}

.msg.user .bubble {
  background: var(--brand-soft);
  border-color: rgba(75, 139, 255, 0.32);
}

.bubble.error {
  border-color: rgba(248, 113, 113, 0.45);
  color: var(--danger);
  background: rgba(248, 113, 113, 0.08);
}

.bubble.thinking {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  color: var(--ink-3);
}

.pulse-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--brand);
  animation: pulse 1.1s ease-in-out infinite;
}

@keyframes pulse {
  0%, 100% { opacity: 0.35; transform: scale(0.85); }
  50% { opacity: 1; transform: scale(1); }
}

.msg-foot {
  display: flex;
  justify-content: flex-end;
}

/* ── 工具痕迹 ─────────────────────────────────────────────── */

.tools {
  max-width: 640px;
}

.tools-toggle {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 3px 9px;
  border: 1px solid var(--line);
  border-radius: 999px;
  background: var(--surface-2);
  color: var(--ink-3);
  font-size: 11.5px;
  cursor: pointer;
}

.tools-toggle:hover {
  color: var(--brand);
  border-color: rgba(75, 139, 255, 0.35);
}

.caret {
  transition: transform 0.16s ease;
}

.caret.open {
  transform: rotate(180deg);
}

.tools-list {
  margin-top: 7px;
  padding: 9px 11px;
  border: 1px dashed var(--line);
  border-radius: 9px;
  background: var(--surface-2);
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.tools-hint {
  font-size: 10.5px;
  color: var(--ink-3);
  margin-bottom: 2px;
}

.tool-item {
  display: flex;
  align-items: baseline;
  gap: 8px;
  font-size: 11.5px;
  min-width: 0;
}

.tool-name {
  flex-shrink: 0;
  color: var(--brand);
}

.tool-summary {
  color: var(--ink-3);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

/* ── 变更提案卡片 ─────────────────────────────────────────── */

.actions {
  display: flex;
  flex-direction: column;
  gap: 10px;
  max-width: 640px;
}

.action-card {
  border: 1px solid rgba(75, 139, 255, 0.35);
  background: var(--surface-2);
  border-radius: 12px;
  padding: 12px 14px;
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.action-card.danger {
  border-color: rgba(248, 113, 113, 0.45);
  background: rgba(248, 113, 113, 0.06);
}

.action-head {
  display: flex;
  align-items: center;
  gap: 9px;
}

.action-icon {
  width: 28px;
  height: 28px;
  flex-shrink: 0;
  display: grid;
  place-items: center;
  border-radius: 8px;
  background: var(--brand-soft);
  color: var(--brand);
  font-size: 15px;
}

.action-card.danger .action-icon {
  background: rgba(248, 113, 113, 0.14);
  color: var(--danger);
}

.action-title-block {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
}

.action-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--ink);
}

.action-sub {
  font-size: 11px;
  color: var(--ink-3);
}

.action-params {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 6px 14px;
}

.param {
  display: flex;
  align-items: baseline;
  gap: 8px;
  min-width: 0;
  font-size: 12px;
}

.param-label {
  flex-shrink: 0;
  color: var(--ink-3);
}

.param-value {
  color: var(--ink);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.action-id {
  font-size: 11px;
  color: var(--ink-2);
}

.action-note {
  display: flex;
  align-items: flex-start;
  gap: 6px;
  margin: 0;
  font-size: 11.5px;
  line-height: 1.6;
  color: var(--ink-3);
}

.action-card.danger .action-note {
  color: var(--danger);
}

.action-foot {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
}

.action-result {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  font-size: 12px;
  color: var(--ink-2);
}

.action-result.error {
  color: var(--danger);
}

.result-text {
  font-size: 12px;
}

/* ── 输入区 ───────────────────────────────────────────────── */

.chat-foot {
  flex-shrink: 0;
  padding: 12px 16px 14px;
  border-top: 1px solid var(--line);
  background: var(--surface);
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.chat-foot :deep(.el-textarea__inner) {
  border-radius: 10px;
  font-size: 13px;
  line-height: 1.6;
}

.foot-actions {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

@media (max-width: 900px) {
  .suggestions {
    grid-template-columns: minmax(0, 1fr);
  }

  .msg-main {
    max-width: 88%;
  }

  .head-desc {
    display: none;
  }
}
</style>

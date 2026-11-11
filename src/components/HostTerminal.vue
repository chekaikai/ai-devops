<script setup lang="ts">
import { nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { request } from '@/lib/api'
import type { TerminalTicket } from '@/lib/types'

const { t } = useI18n()

const props = defineProps<{
  modelValue: boolean
  host: { id: string; name: string; ip: string } | null
}>()

const emit = defineEmits<{ 'update:modelValue': [value: boolean] }>()

const wrap = ref<HTMLDivElement | null>(null)
const state = ref<'connecting' | 'open' | 'closed' | 'error'>('connecting')
const message = ref('')
const shell = ref('')
const latency = ref<number | null>(null)
const reconnectable = ref(true)

let term: Terminal | null = null
let fit: FitAddon | null = null
let socket: WebSocket | null = null
let resizeObserver: ResizeObserver | null = null
let openedAt = 0
let disposed = false

function close() {
  emit('update:modelValue', false)
}

watch(
  () => props.modelValue,
  async (visible) => {
    if (visible) {
      await nextTick()
      connect()
    } else {
      teardown()
    }
  },
)

onBeforeUnmount(teardown)

function teardown() {
  disposed = true

  if (resizeObserver) {
    resizeObserver.disconnect()
    resizeObserver = null
  }
  if (socket) {
    try {
      socket.close()
    } catch {
      /* 已断开 */
    }
    socket = null
  }
  if (term) {
    term.dispose()
    term = null
  }
  fit = null
  state.value = 'closed'
  message.value = ''
}

async function connect() {
  if (!props.host || !wrap.value) return
  disposed = false
  state.value = 'connecting'
  message.value = ''
  latency.value = null

  if (!term) {
    term = new Terminal({
      fontSize: 14,
      fontFamily: "ui-monospace, 'SFMono-Regular', Menlo, Consolas, monospace",
      cursorBlink: true,
      convertEol: true,
      scrollback: 4000,
      theme: {
        background: '#0b1220',
        foreground: '#d7e0ee',
        cursor: '#5b9bff',
        selectionBackground: '#25406b',
        black: '#0b1220',
        brightBlack: '#64748b',
      },
    })
    fit = new FitAddon()
    term.loadAddon(fit)
    term.open(wrap.value)
    fit.fit()
  }

  if (!socket || socket.readyState === WebSocket.CLOSED) {
    try {
      const ticket = await request<TerminalTicket>(`/api/hosts/${props.host.id}/terminal-ticket`, { method: 'POST' })
      openSocket(ticket)
    } catch (e) {
      state.value = 'error'
      message.value = e instanceof Error ? e.message : t('terminal.ticketFailed')
    }
  }
}

function openSocket(ticket: TerminalTicket) {
  const proto = location.protocol === 'https:' ? 'wss' : 'ws'
  const url = `${proto}://${location.host}${ticket.path}?ticket=${encodeURIComponent(ticket.ticket)}`
  const ws = new WebSocket(url)
  socket = ws
  openedAt = performance.now()

  ws.onopen = () => {
    state.value = 'open'
    message.value = t('terminal.connectedTo', { name: ticket.host.name, ip: ticket.host.ip })
    latency.value = Math.round(performance.now() - openedAt)
    fit?.fit()
    sendResize()
  }

  ws.onmessage = (payload) => {
    try {
      const msg = JSON.parse(payload.data as string)
      if (msg.type === 'data') {
        term?.write(msg.data as string)
      } else if (msg.type === 'status') {
        const text = typeof msg.message === 'string' ? msg.message : ''
        if (text) term?.writeln(`\r\n\x1b[38;5;245m[${text}]\x1b[0m`)
        if (msg.state === 'closed') {
          state.value = 'closed'
          message.value = text || t('terminal.sessionEnded')
        }
      } else if (msg.type === 'error') {
        state.value = 'error'
        message.value = typeof msg.message === 'string' ? msg.message : t('terminal.terminalError')
        term?.writeln(`\r\n\x1b[38;5;203m[${t('terminal.error')}] ${message.value}\x1b[0m`)
      }
    } catch {
      term?.write(payload.data as string)
    }
  }

  ws.onerror = () => {
    state.value = 'error'
    message.value = t('terminal.wsFailed')
  }

  ws.onclose = () => {
    if (state.value === 'open') state.value = 'closed'
    message.value = message.value || t('terminal.connectionClosed')
    socket = null
  }

  // 键盘输入 → 服务端
  term?.onData((data) => {
    if (ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify({ type: 'input', data }))
    }
  })

  if (wrap.value && !resizeObserver) {
    resizeObserver = new ResizeObserver(() => {
      fit?.fit()
      sendResize()
    })
    resizeObserver.observe(wrap.value)
  }
}

function sendResize() {
  if (!term || !socket || socket.readyState !== WebSocket.OPEN) return
  socket.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows }))
}

async function reconnect() {
  if (!props.host) return

  // 重连需要新票据：旧票据是一次性的，消费后即失效。
  socket?.close()
  socket = null
  state.value = 'connecting'
  try {
    const ticket = await request<TerminalTicket>(`/api/hosts/${props.host.id}/terminal-ticket`, { method: 'POST' })
    openSocket(ticket)
  } catch (e) {
    state.value = 'error'
    message.value = e instanceof Error ? e.message : t('terminal.reconnectFailed')
  }
}

async function copyCommand() {
  const cmd = `ssh ${props.host?.ip ?? ''}`
  try {
    await navigator.clipboard.writeText(cmd)
    ElMessage.success(t('terminal.copiedCommand'))
  } catch {
    ElMessage.warning(t('terminal.clipboardDenied'))
  }
}
</script>

<template>
  <el-dialog
    :model-value="modelValue"
    width="96vw"
    top="2vh"
    :close-on-click-modal="false"
    destroy-on-close
    append-to-body
    class="term-dialog"
    @update:model-value="emit('update:modelValue', $event)"
    @closed="teardown"
  >
    <template #header>
      <div class="term-head">
        <div>
          <div class="term-title">{{ t('terminal.titleWith', { name: host?.name }) }}</div>
          <div class="term-sub mono">{{ host?.ip }}</div>
        </div>
        <div class="term-status">
          <span
            class="dot"
            :class="state === 'open' ? 'dot-ok' : state === 'error' ? 'dot-bad' : state === 'connecting' ? 'dot-warn' : 'dot-idle'"
          ></span>
          <span class="tiny muted">
            {{ state === 'open' ? t('terminal.connected') : state === 'connecting' ? t('terminal.connecting') : state === 'error' ? t('terminal.error') : t('terminal.closed') }}
            <template v-if="latency !== null && state === 'open'"> · {{ t('terminal.handshake') }} {{ latency }}ms</template>
          </span>
        </div>
      </div>
    </template>

    <div ref="wrap" class="term-body"></div>

    <template #footer>
      <div class="term-foot">
        <span class="tiny muted term-msg">{{ message || t('terminal.shortcutHint') }}</span>
        <div class="term-actions">
          <el-button size="small" @click="copyCommand">{{ t('terminal.copySsh') }}</el-button>
          <el-button size="small" :disabled="!host" @click="reconnect">
            <el-icon><RefreshRight /></el-icon>
            <span>{{ t('terminal.reconnect') }}</span>
          </el-button>
          <el-button size="small" type="primary" @click="close">{{ t('terminal.close') }}</el-button>
        </div>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
.term-head {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
}

.term-title {
  font-weight: 600;
  font-size: 15px;
}

.term-sub {
  color: var(--ink-3);
  font-size: 12px;
  margin-top: 2px;
}

.term-status {
  display: flex;
  align-items: center;
}

.term-body {
  /* 弹窗 body 的内边距已在下面的全局样式里清零，这里只保留黑底内衬，
     让字符不贴死边缘，但不会出现任何白色留边。 */
  height: calc(100vh - 176px);
  min-height: 420px;
  background: #0b1220;
  border-radius: 0;
  padding: 8px 0 8px 10px;
  overflow: hidden;
}

.term-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
}

.term-msg {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.term-actions {
  display: flex;
  gap: 8px;
  flex-shrink: 0;
}
</style>

<!-- el-dialog 外壳由 Teleport 渲染到 body 下，scoped 选择器够不到；
     用 .term-dialog 前缀做全局覆盖，只影响终端弹窗。 -->
<style>
.term-dialog.el-dialog {
  max-width: none;
  margin-bottom: 0;
  display: flex;
  flex-direction: column;
  overflow: hidden;
}
.term-dialog .el-dialog__header {
  padding: 12px 18px;
  margin-right: 0;
  border-bottom: 1px solid #e9eef5;
  flex-shrink: 0;
}
.term-dialog .el-dialog__body {
  padding: 0;
  flex: 1 1 auto;
  min-height: 0;
}
.term-dialog .el-dialog__footer {
  padding: 10px 16px;
  border-top: 1px solid #e9eef5;
  flex-shrink: 0;
}
</style>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import { request } from '@/lib/api'

const { t } = useI18n()

const props = defineProps<{
  modelValue: boolean
  hostId: string
  container: { id: string; name: string } | null
}>()

const emit = defineEmits<{ 'update:modelValue': [value: boolean] }>()

interface ExecTicket {
  ticket: string
  path: string
  expiresInSec: number
  container: { id: string; host: string }
}

const wrap = ref<HTMLDivElement | null>(null)
const state = ref<'connecting' | 'open' | 'closed' | 'error'>('connecting')
const message = ref('')

let term: Terminal | null = null
let fit: FitAddon | null = null
let socket: WebSocket | null = null
let resizeObserver: ResizeObserver | null = null
let disposed = false

const containerLabel = computed(() => props.container?.name ?? '')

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
  resizeObserver?.disconnect()
  resizeObserver = null
  if (socket) {
    try {
      socket.close()
    } catch {
      /* 已断开 */
    }
    socket = null
  }
  term?.dispose()
  term = null
  fit = null
  state.value = 'closed'
  message.value = ''
}

async function connect() {
  if (!props.container || !wrap.value || !props.hostId) return
  disposed = false
  state.value = 'connecting'
  message.value = ''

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
      const res = await request<{ ticket: ExecTicket }>(
        `/api/docker/hosts/${props.hostId}/containers/${encodeURIComponent(props.container.id)}/exec-ticket`,
        { method: 'POST' },
      )
      if (disposed) return
      openSocket(res.ticket)
    } catch (e) {
      state.value = 'error'
      message.value = e instanceof Error ? e.message : t('terminal.ticketFailed')
    }
  }
}

function openSocket(ticket: ExecTicket) {
  const proto = location.protocol === 'https:' ? 'wss' : 'ws'
  const url = `${proto}://${location.host}${ticket.path}?ticket=${encodeURIComponent(ticket.ticket)}`
  const ws = new WebSocket(url)
  socket = ws

  ws.onopen = () => {
    state.value = 'open'
    message.value = t('docker.execHint')
    fit?.fit()
    sendResize()
  }

  ws.onmessage = (payload) => {
    try {
      const msg = JSON.parse(payload.data as string)
      if (msg.type === 'data') {
        term?.write(msg.data as string)
      } else if (msg.type === 'status') {
        if (msg.state === 'closed') {
          state.value = 'closed'
          message.value = t('terminal.sessionEnded')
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
  if (!props.container) return
  socket?.close()
  socket = null
  state.value = 'connecting'
  await connect()
}
</script>

<template>
  <el-dialog
    :model-value="modelValue"
    width="94vw"
    top="3vh"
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
          <div class="term-title">{{ t('docker.execTitle', { name: containerLabel }) }}</div>
          <div class="term-sub mono">{{ container?.id?.slice(0, 12) }}</div>
        </div>
        <div class="term-status">
          <span
            class="dot"
            :class="state === 'open' ? 'dot-ok' : state === 'error' ? 'dot-bad' : state === 'connecting' ? 'dot-warn' : 'dot-idle'"
          ></span>
          <span class="tiny muted">
            {{ state === 'open' ? t('terminal.connected') : state === 'connecting' ? t('terminal.connecting') : state === 'error' ? t('terminal.error') : t('terminal.closed') }}
          </span>
        </div>
      </div>
    </template>

    <div ref="wrap" class="term-body"></div>

    <template #footer>
      <div class="term-foot">
        <span class="tiny muted term-msg">{{ message || t('docker.execHint') }}</span>
        <div class="term-actions">
          <el-button size="small" :disabled="!container" @click="reconnect">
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
  height: calc(100vh - 176px);
  min-height: 420px;
  background: #0b1220;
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

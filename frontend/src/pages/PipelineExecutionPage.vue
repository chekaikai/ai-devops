<script setup lang="ts">
/**
 * 流水线执行详情页。
 *
 * 信息密度按「一眼看出卡在哪」来排：
 *   1. 顶部：状态 / 版本 / 触发人 / 耗时 / 操作（取消、重跑、审批）；
 *   2. 中部：阶段时间线（复用发布模块的组件，保持平台内一致）；
 *   3. 步骤表：每个步骤的状态、次数、耗时、错误；
 *   4. 底部：实时日志，SSE 断线自动用 Last-Event-ID 续传。
 *
 * 日志用事件流而不是轮询执行详情，原因很实际：
 * 一个步骤可能刷几百行输出，轮询只能看到最终状态，看不到过程。
 */
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { downloadFile, openStream, request } from '@/lib/api'
import type { PipelineEvent, PipelineExecutionDetail } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import PipelineExecutionGraph from '@/components/pipeline/PipelineExecutionGraph.vue'
import PipelineStatusTag from '@/components/pipeline/PipelineStatusTag.vue'
import PipelineStages from '@/components/PipelineStages.vue'
import { formatDateTime } from '@/lib/format'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const queryClient = useQueryClient()

const executionId = computed(() => route.params.id as string)

async function downloadLogs(stepKey = '') {
  const id = executionId.value
  try {
    const query = stepKey ? `?step=${encodeURIComponent(stepKey)}` : ''
    const suffix = stepKey ? `-${stepKey}` : ''
    await downloadFile(`/api/pipeline-executions/${encodeURIComponent(id)}/logs${query}`, `pipeline-${id}${suffix}.log`)
  } catch (error) {
    toastError(error, t('pipelineExecution.downloadFailed'))
  }
}

const { data, isLoading, refetch } = useQuery({
  queryKey: ['pipeline-execution', executionId],
  queryFn: () =>
    request<{ execution: PipelineExecutionDetail }>(`/api/pipeline-executions/${executionId.value}`).then(
      (r) => r.execution,
    ),
})

const execution = computed(() => data.value ?? null)

const ACTIVE_STATUSES = ['queued', 'running', 'waiting_approval']
const TERMINAL_EVENTS = ['execution.succeeded', 'execution.failed', 'execution.canceled', 'execution.timeout']
const isActive = computed(() => ACTIVE_STATUSES.includes(execution.value?.status ?? ''))
const terminal = computed(() => Boolean(execution.value && !isActive.value))

// ── 阶段时间线 ──────────────────────────────────────────────

const tick = ref(Date.now())
let tickTimer: number | null = null

const stageItems = computed(() =>
  (execution.value?.stages ?? []).map((stage) => ({
    name: stage.name || stage.stageKey,
    status: stage.status,
    startedAt: stage.startedAt,
    finishedAt: stage.finishedAt,
  })),
)

/** 步骤行按「阶段顺序 + 阶段内顺序」排：后端已按快照顺序返回，这里只补阶段名。 */
const stepRows = computed(() =>
  (execution.value?.steps ?? []).map((step) => {
    const stage = execution.value?.stages.find((s) => s.stageKey === step.stageKey)
    return { ...step, stageName: stage?.name || step.stageKey }
  }),
)

// 执行取消/结束后审批面板必须消失：取消等待中的执行时 approval 行仍是 pending，
// 而后端对终态执行的审批会直接拒绝。审批统一在「审批中心」处理，这里只提示。
const pendingApprovals = computed(() =>
  terminal.value
    ? []
    : (execution.value?.approvals ?? []).filter((item) => item.status === 'pending'),
)

function duration(start: string, end: string) {
  if (!start) return '—'
  const from = new Date(start).getTime()
  if (Number.isNaN(from)) return '—'
  const to = end ? new Date(end).getTime() : tick.value
  const ms = Math.max(0, to - from)
  if (ms < 1000) return `${ms}ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`
  return `${Math.floor(ms / 60_000)}m${Math.round((ms % 60_000) / 1000)}s`
}

// ── 实时日志 ────────────────────────────────────────────────

interface LogLine {
  id: number
  text: string
  kind: 'info' | 'dim' | 'err' | 'ok' | 'warn'
  stepKey: string
  at: string
}

const logs = ref<LogLine[]>([])
const selectedStep = ref('')
const selectedRow = computed(() => stepRows.value.find((step) => step.stepKey === selectedStep.value))
const visibleLogs = computed(() => selectedStep.value ? logs.value.filter((line) => line.stepKey === selectedStep.value) : logs.value)

function selectGraphStep(stepKey: string) {
  selectedStep.value = selectedStep.value === stepKey ? '' : stepKey
  showLogs.value = true
  void jumpToLatest()
}

const streaming = ref(false)
const priming = ref(true)
let historyGeneration = 0
const lastEventId = ref(0)
const autoScroll = ref(true)
const logBox = ref<HTMLElement | null>(null)
const showLogs = ref(true)

let controller: AbortController | null = null
let reconnectTimer: number | null = null
let manualStop = false

function pushLog(event: PipelineEvent, text: string, kind: LogLine['kind']) {
  logs.value.push({
    id: event.id,
    text,
    kind,
    stepKey: event.stepKey ?? '',
    at: event.createdAt,
  })
  // 一个执行可能刷上万行；只保留最近 2000 行，历史仍可在 API 里分页取。
  if (logs.value.length > 2000) logs.value.splice(0, logs.value.length - 2000)
}

async function scrollToEnd(force = false) {
  if (!force && !autoScroll.value) return
  await nextTick()
  if (logBox.value) logBox.value.scrollTop = logBox.value.scrollHeight
}

function onLogScroll() {
  const el = logBox.value
  if (!el) return
  autoScroll.value = el.scrollHeight - el.scrollTop - el.clientHeight < 40
}

async function jumpToLatest() {
  autoScroll.value = true
  await scrollToEnd(true)
}

function stepLabel(stepKey?: string) {
  if (!stepKey) return ''
  const step = execution.value?.steps.find((s) => s.stepKey === stepKey)
  return step?.name || stepKey
}

/** 把事件翻译成一行日志；无法映射为日志的事件只更新状态。 */
function handleEvent(event: PipelineEvent, replay = false) {
  if (event.id <= lastEventId.value) return
  lastEventId.value = event.id
  const refresh = () => { if (!replay) void refetch() }
  const name = stepLabel(event.stepKey)
  switch (event.type) {
    case 'step.log':
      pushLog(event, event.message ?? '', 'dim')
      if (!replay) void scrollToEnd()
      return
    case 'step.started':
      pushLog(event, t('pipelineExecution.log.stepStarted', { step: name }), 'info')
      refresh()
      return
    case 'step.succeeded':
      pushLog(event, t('pipelineExecution.log.stepSucceeded', { step: name }), 'ok')
      refresh()
      return
    case 'step.failed':
      pushLog(event, t('pipelineExecution.log.stepFailed', { step: name, detail: event.message ?? '' }), 'err')
      refresh()
      return
    case 'step.timeout':
      pushLog(event, t('pipelineExecution.log.stepTimeout', { step: name }), 'err')
      refresh()
      return
    case 'step.canceled':
      pushLog(event, t('pipelineExecution.log.stepCanceled', { step: name }), 'warn')
      refresh()
      return
    case 'step.skipped':
      pushLog(event, t('pipelineExecution.log.stepSkipped', { step: name }), 'dim')
      refresh()
      return
    case 'step.retrying':
      pushLog(event, t('pipelineExecution.log.stepRetrying', { step: name, attempt: event.data?.attempt ?? '' }), 'warn')
      refresh()
      return
    case 'stage.started':
      pushLog(event, t('pipelineExecution.log.stageStarted', { stage: event.message ?? '' }), 'info')
      refresh()
      return
    case 'stage.finished':
      pushLog(event, t('pipelineExecution.log.stageFinished', { stage: event.message ?? '', status: event.status ?? '' }), 'info')
      refresh()
      return
    case 'approval.requested':
      pushLog(event, t('pipelineExecution.log.approvalRequested', { step: name }), 'warn')
      refresh()
      return
    case 'approval.approved':
      pushLog(event, t('pipelineExecution.log.approvalApproved', { step: name }), 'ok')
      refresh()
      return
    case 'approval.rejected':
      pushLog(event, t('pipelineExecution.log.approvalRejected', { step: name }), 'err')
      refresh()
      return
    case 'execution.started':
      pushLog(event, t('pipelineExecution.log.executionStarted'), 'info')
      refresh()
      return
    case 'execution.waiting_approval':
      pushLog(event, t('pipelineExecution.log.waitingApproval'), 'warn')
      refresh()
      return
    case 'execution.succeeded':
      pushLog(event, t('pipelineExecution.log.succeeded'), 'ok')
      refresh()
      if (!replay) void queryClient.invalidateQueries({ queryKey: ['pipelines'] })
      return
    case 'execution.failed':
      pushLog(event, t('pipelineExecution.log.failed', { detail: event.message ?? '' }), 'err')
      refresh()
      if (!replay) void queryClient.invalidateQueries({ queryKey: ['pipelines'] })
      return
    case 'execution.canceled':
      pushLog(event, t('pipelineExecution.log.canceled'), 'warn')
      refresh()
      if (!replay) void queryClient.invalidateQueries({ queryKey: ['pipelines'] })
      return
    case 'execution.timeout':
      pushLog(event, t('pipelineExecution.log.timeout'), 'err')
      refresh()
      return
    case 'artifact.created':
      pushLog(event, t('pipelineExecution.log.artifact', { name: event.message ?? '' }), 'dim')
      refresh()
      return
    default:
      refresh()
  }
}

function stopStream() {
  manualStop = true
  streaming.value = false
  if (reconnectTimer !== null) {
    window.clearTimeout(reconnectTimer)
    reconnectTimer = null
  }
  controller?.abort()
}

async function startStream() {
  if (!execution.value || priming.value || streaming.value) return
  // 已经结束的执行不再开流：SSE 循环本身是长连接，
  // 对终态执行开流会一直挂到客户端离开页面，白白占一个连接。
  if (terminal.value) return

  controller?.abort()
  const current = new AbortController()
  controller = current
  streaming.value = true
  manualStop = false

  try {
    await openStream(
      `/api/pipeline-executions/${executionId.value}/stream`,
      (event) => {
        if (controller !== current || current.signal.aborted) return false
        const payload = event.data as unknown as PipelineEvent
        // SSE 的 id 行已经有值；JSON 里也有 id，两者取其一即可。
        if (typeof event.id === 'number') payload.id = event.id
        handleEvent(payload)
        if (TERMINAL_EVENTS.includes(payload.type)) {
          stopStream()
          return false
        }
        return true
      },
      { signal: current.signal, lastEventId: lastEventId.value },
    )
  } catch {
    // SSE reconnects below after transport errors.
  } finally {
    if (controller === current) {
      streaming.value = false
      if (!current.signal.aborted && !manualStop && isActive.value) {
        reconnectTimer = window.setTimeout(startStream, 2000)
      }
    }
  }
}

/** Replay every page before subscribing, so terminal executions show their latest retained lines. */
async function primeLogs(id: string, generation: number) {
  let after = 0
  const limit = 500
  try {
    while (generation === historyGeneration) {
      const res = await request<{ items: PipelineEvent[] }>(
        `/api/pipeline-executions/${encodeURIComponent(id)}/events?after=${after}&limit=${limit}`,
      )
      if (generation !== historyGeneration) return
      for (const event of res.items) handleEvent(event, true)
      if (res.items.length < limit) break
      after = res.items[res.items.length - 1].id
    }
  } catch {
    // An active execution can resume from the last successfully loaded page.
  }
}

// ── 操作 ────────────────────────────────────────────────────

const acting = ref(false)

async function cancel() {
  try {
    await ElMessageBox.confirm(t('pipelineExecution.cancelConfirm'), t('pipelineExecution.cancelTitle'), {
      type: 'warning',
      confirmButtonText: t('pipelineExecution.cancel'),
      cancelButtonText: t('common.cancel'),
    })
  } catch {
    return
  }
  acting.value = true
  try {
    await request(`/api/pipeline-executions/${executionId.value}/cancel`, { method: 'POST' })
    ElMessage.success(t('pipelineExecution.cancelRequested'))
    void refetch()
  } catch (e) {
    toastError(e, t('pipelineExecution.cancelFailed'))
  } finally {
    acting.value = false
  }
}

async function rollback(row: typeof stepRows.value[number]) {
  if (acting.value || !row.output?.previousImage) return
  const source = executionId.value
  const message = t('pipelineExecution.restorePrompt', {
    target: [row.output.clusterId, row.output.namespace, row.output.deployment].join(' / '),
    image: row.output.previousImage, replicas: row.output.previousReplicas,
  })
  if (!await ElMessageBox.confirm(message, t('pipelineExecution.restore'), { type: 'warning' }).then(() => true, () => false)) return
  acting.value = true
  try {
    const res = await request<{ execution: { id: string } }>(`/api/pipeline-executions/${source}/rollback`,
      { method: 'POST', body: { stepKey: row.stepKey } })
    await router.push(`/pipeline-executions/${res.execution.id}`)
  } catch (error) {
    toastError(error, t('common.requestFailed'))
  } finally {
    acting.value = false
  }
}

async function retry() {
  acting.value = true
  try {
    const res = await request<{ execution: { id: string } }>(
      `/api/pipeline-executions/${executionId.value}/retry`,
      { method: 'POST' },
    )
    ElMessage.success(t('pipelineExecution.retried'))
    void router.push(`/pipeline-executions/${res.execution.id}`)
  } catch (e) {
    toastError(e, t('pipelineExecution.retryFailed'))
  } finally {
    acting.value = false
  }
}

interface DiagnosisResult {
  source: 'llm' | 'rules'
  model?: string
  failedSteps: string[]
  summary: string
  rootCause: string
  suggestions: string[]
}

const diagnosing = ref(false)
const diagnosis = ref<DiagnosisResult | null>(null)
const canDiagnose = computed(() => {
  const s = execution.value?.status
  return s === 'failed' || s === 'timeout'
})

async function runDiagnose() {
  diagnosing.value = true
  try {
    diagnosis.value = await request<DiagnosisResult>(
      `/api/pipeline-executions/${executionId.value}/diagnose`,
      { method: 'POST' },
    )
  } catch (e) {
    toastError(e, t('pipelines.aiDiagnose'))
  } finally {
    diagnosing.value = false
  }
}

function copyExecutionId() {
  void navigator.clipboard?.writeText(executionId.value)
  ElMessage.success(t('common.copied'))
}

// ── 生命周期 ────────────────────────────────────────────────

watch(
  () => execution.value?.status,
  (status, previous) => {
    if (!status) return
    // 审批通过后同一执行会继续跑：从 waiting_approval 回到 running 时重新接流。
    if (ACTIVE_STATUSES.includes(status) && status !== previous && !streaming.value) {
      void startStream()
      return
    }
  },
)

watch(executionId, async (id) => {
  const generation = ++historyGeneration
  stopStream()
  controller = null
  priming.value = true
  selectedStep.value = ''
  logs.value = []
  diagnosis.value = null
  lastEventId.value = 0
  await primeLogs(id, generation)
  if (generation !== historyGeneration) return
  priming.value = false
  void scrollToEnd(true)
  void startStream()
}, { immediate: true })

onMounted(() => {
  tickTimer = window.setInterval(() => (tick.value = Date.now()), 1000)
})

onBeforeUnmount(() => {
  ++historyGeneration
  if (tickTimer !== null) window.clearInterval(tickTimer)
  stopStream()
})

const metaRows = computed(() => {
  const ex = execution.value
  if (!ex) return []
  return [
    { label: t('pipelineExecution.metaPipeline'), value: ex.pipelineName || ex.pipelineId },
    { label: t('pipelineExecution.metaVersion'), value: `v${ex.version}` },
    { label: t('pipelineExecution.metaTrigger'), value: ex.trigger },
    { label: t('pipelineExecution.metaActor'), value: ex.actor || '—' },
    { label: t('pipelineExecution.metaCreated'), value: formatDateTime(ex.createdAt) },
    { label: t('pipelineExecution.metaDuration'), value: duration(ex.startedAt, ex.finishedAt) },
  ]
})
</script>

<template>
  <div class="page" v-loading="isLoading">
    <div class="page-head">
      <div>
        <div class="crumb">
          <el-button text size="small" @click="router.push('/pipelines')">
            ← {{ t('pipelines.title') }}
          </el-button>
        </div>
        <h1 class="page-title">
          {{ execution?.pipelineName || t('pipelineExecution.title') }}
          <PipelineStatusTag v-if="execution" :status="execution.status" class="title-tag" />
        </h1>
        <p class="page-desc">
          <span class="mono">{{ executionId }}</span>
          <el-button text size="small" class="copy" @click="copyExecutionId">
            <el-icon><Files /></el-icon>
          </el-button>
          <span v-if="execution && execution.cancelRequested" class="tiny danger-text">
            · {{ t('pipelineExecution.cancelRequested') }}
          </span>
        </p>
      </div>
      <div class="page-actions">
        <el-button v-if="execution" @click="downloadLogs()">{{ t('pipelineExecution.downloadLogs') }}</el-button>
        <el-button
          v-if="canDiagnose"
          :loading="diagnosing"
          type="warning"
          plain
          @click="runDiagnose"
        >
          {{ diagnosing ? t('pipelines.aiDiagnosing') : t('pipelines.aiDiagnose') }}
        </el-button>
        <el-button :loading="isLoading" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
        <template v-if="execution">
          <el-button v-if="auth.canWrite && isActive" :loading="acting" @click="cancel">
            {{ t('pipelineExecution.cancel') }}
          </el-button>
          <el-button v-if="auth.canWrite && terminal && execution?.trigger !== 'rollback'" :loading="acting" type="primary" @click="retry">
            {{ t('pipelineExecution.retry') }}
          </el-button>
        </template>
      </div>
    </div>

    <!-- 待审批：这里只展示卡点，审批统一在「审批中心」处理 -->
    <div v-if="pendingApprovals.length" class="panel approve-panel">
      <div class="panel-title">
        <span>{{ t('pipelineExecution.pendingApprovalTitle') }}</span>
        <span class="tiny muted">{{ t('pipelineExecution.pendingApprovalHint') }}</span>
      </div>
      <div class="approve-list">
        <div v-for="item in pendingApprovals" :key="item.id" class="approve-item">
          <div>
            <div class="cell-main">{{ stepLabel(item.stepKey) }}</div>
            <div class="cell-sub mono">{{ item.stepKey }} · {{ formatDateTime(item.requestedAt) }}</div>
          </div>
          <div class="approve-actions">
            <el-button size="small" type="primary" plain @click="router.push('/approvals')">
              {{ t('pipelineExecution.goApprovalCenter') }}
            </el-button>
          </div>
        </div>
      </div>
    </div>

    <!-- 失败原因 -->
    <el-alert
      v-if="execution?.error"
      type="error"
      :title="t('pipelineExecution.errorTitle')"
      :description="execution.error"
      class="error-alert"
      show-icon
      :closable="false"
    />

    <!-- AI 失败诊断结果 -->
    <div v-if="diagnosis" class="panel diag-panel">
      <div class="panel-title">
        <span>{{ t('pipelines.aiDiagnoseTitle') }}</span>
        <el-tag size="small" :type="diagnosis.source === 'llm' ? 'success' : 'info'" effect="plain">
          {{ diagnosis.source === 'llm' ? (diagnosis.model || 'LLM') : 'Rules' }}
        </el-tag>
      </div>
      <div class="diag-summary">{{ diagnosis.summary }}</div>
      <div class="diag-block">
        <div class="diag-label">{{ t('pipelines.aiDiagnoseRootCause') }}</div>
        <div class="diag-text">{{ diagnosis.rootCause }}</div>
      </div>
      <div v-if="diagnosis.suggestions?.length" class="diag-block">
        <div class="diag-label">{{ t('pipelines.aiDiagnoseSuggestions') }}</div>
        <ul class="diag-list">
          <li v-for="(item, idx) in diagnosis.suggestions" :key="idx">{{ item }}</li>
        </ul>
      </div>
    </div>

    <!-- 元信息 -->
    <div class="panel meta-panel">
      <div v-for="row in metaRows" :key="row.label" class="meta-cell">
        <div class="meta-label">{{ row.label }}</div>
        <div class="meta-value">{{ row.value }}</div>
      </div>
    </div>

    <!-- 阶段时间线 -->
    <div class="panel panel-pad">
      <div class="section-title">{{ t('pipelineExecution.stagesTitle') }}</div>
      <PipelineStages v-if="stageItems.length" :steps="stageItems" :now="tick" />
      <div v-else class="empty">{{ t('pipelineExecution.noStages') }}</div>
    </div>

    <section v-if="execution?.snapshot?.stages?.length" class="panel panel-pad">
      <div class="section-title">{{ t('pipelineExecution.graphTitle') }}</div>
      <PipelineExecutionGraph
        :snapshot="execution.snapshot"
        :steps="execution.steps"
        :selected="selectedStep"
        @select="selectGraphStep"
      />
      <el-alert v-if="selectedRow?.error" class="error-alert" type="error" :title="selectedRow.name || selectedRow.stepKey"
        :description="selectedRow.error" :closable="false" show-icon />
    </section>

    <!-- 步骤 -->
    <div class="panel">
      <div class="panel-title">
        <span>{{ t('pipelineExecution.stepsTitle') }}</span>
        <span class="tiny muted">{{ t('pipelineExecution.stepCount', { n: stepRows.length }) }}</span>
      </div>
      <el-table :data="stepRows" row-key="stepKey" size="small">
        <el-table-column :label="t('pipelineExecution.colStep')" min-width="200">
          <template #default="{ row }">
            <div class="cell-main">{{ row.name || row.stepKey }}</div>
            <div class="cell-sub mono">{{ row.stepKey }}</div>
            <el-button v-if="auth.canWrite && terminal && row.status === 'success' && ['deploy-rolling','deploy-canary'].includes(row.plugin) && row.output?.previousImage && row.output?.uid"
              size="small" text type="warning" :disabled="acting" @click="rollback(row)">{{ t('pipelineExecution.restore') }}</el-button>
          </template>
        </el-table-column>
        <el-table-column :label="t('pipelineExecution.colStage')" width="140">
          <template #default="{ row }">
            <span class="tiny">{{ row.stageName }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="t('pipelineExecution.colPlugin')" width="130">
          <template #default="{ row }">
            <span v-if="row.plugin" class="mono tiny">{{ row.plugin }}</span>
            <span v-else class="tiny muted">{{ t('pipelineExecution.approvalOnly') }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="t('common.status')" width="120">
          <template #default="{ row }"><PipelineStatusTag :status="row.status" /></template>
        </el-table-column>
        <el-table-column :label="t('pipelineExecution.colAttempts')" width="90">
          <template #default="{ row }">
            <span class="mono tiny">{{ row.attempts }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="t('pipelineExecution.colDuration')" width="110">
          <template #default="{ row }">
            <span class="mono tiny">{{ duration(row.startedAt, row.finishedAt) }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="t('pipelineExecution.colError')" min-width="200">
          <template #default="{ row }">
            <span v-if="row.error" class="tiny danger-text">{{ row.error }}</span>
            <span v-else class="tiny muted">—</span>
          </template>
        </el-table-column>
        <template #empty>
          <div class="empty">{{ t('pipelineExecution.noSteps') }}</div>
        </template>
      </el-table>
    </div>

    <!-- 实时日志 -->
    <div class="panel">
      <div class="panel-title">
        <span>
          {{ t('pipelineExecution.logTitle') }}
          <span class="dot" :class="streaming ? 'dot-ok' : 'dot-idle'"></span>
          <span class="tiny muted log-state">
            {{ streaming ? t('pipelineExecution.receiving') : t('pipelineExecution.ended') }}
          </span>
        </span>
        <span class="log-tools">
          <template v-if="selectedStep">
            <el-tag closable @close="selectedStep = ''">{{ stepLabel(selectedStep) }}</el-tag>
            <el-button size="small" text @click="downloadLogs(selectedStep)">{{ t('pipelineExecution.downloadStepLogs') }}</el-button>
          </template>
          <el-button v-if="!autoScroll && visibleLogs.length" size="small" text type="primary" @click="jumpToLatest">
            {{ t('pipelineExecution.backToLatest') }}
          </el-button>
          <el-button size="small" text @click="showLogs = !showLogs">
            {{ showLogs ? t('common.collapse') : t('common.expand') }}
          </el-button>
        </span>
      </div>
      <div v-if="showLogs" class="panel-pad log-pad">
        <div v-if="visibleLogs.length === 0" class="empty log-empty">
          {{ streaming ? t('pipelineExecution.waitingLogs') : t('pipelineExecution.noLogs') }}
        </div>
        <div v-else ref="logBox" class="log-view" @scroll.passive="onLogScroll">
          <span v-for="line in visibleLogs" :key="line.id" class="log-line" :class="line.kind">{{ line.text }}</span>
        </div>
      </div>
    </div>

    <!-- 制品 -->
    <div v-if="execution?.artifacts?.length" class="panel">
      <div class="panel-title">{{ t('pipelineExecution.artifactsTitle') }}</div>
      <el-table :data="execution.artifacts" size="small" row-key="id">
        <el-table-column prop="name" :label="t('pipelineExecution.colArtifact')" min-width="180" />
        <el-table-column prop="kind" :label="t('pipelineExecution.colKind')" width="110" />
        <el-table-column :label="t('pipelineExecution.colRef')" min-width="220">
          <template #default="{ row }"><span class="mono tiny">{{ row.ref }}</span></template>
        </el-table-column>
        <el-table-column :label="t('pipelineExecution.colDigest')" min-width="180">
          <template #default="{ row }"><span class="mono tiny">{{ row.digest }}</span></template>
        </el-table-column>
      </el-table>
    </div>
  </div>
</template>

<style scoped>
.crumb {
  margin-bottom: 4px;
}

.crumb .el-button {
  padding: 0;
}

.title-tag {
  margin-left: 8px;
  vertical-align: middle;
}

.copy {
  padding: 0 4px;
}

.danger-text {
  color: var(--danger);
}

.cell-main {
  font-weight: 550;
}

.cell-sub {
  font-size: 12px;
  color: var(--ink-3);
}

.page-actions {
  display: flex;
  gap: 8px;
}

.error-alert {
  margin-bottom: 14px;
}

.diag-panel {
  margin-bottom: 14px;
  border-color: var(--warning, #d97706);
}

.diag-summary {
  font-weight: 600;
  margin-bottom: 10px;
}

.diag-block {
  margin-top: 8px;
}

.diag-label {
  font-size: 12px;
  color: var(--ink-3);
  margin-bottom: 4px;
}

.diag-text {
  font-size: 13px;
  line-height: 1.6;
  white-space: pre-wrap;
}

.diag-list {
  margin: 0;
  padding-left: 18px;
  font-size: 13px;
  line-height: 1.7;
}

.approve-panel {
  margin-bottom: 14px;
}

.approve-list {
  display: flex;
  flex-direction: column;
}

.approve-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 18px;
  border-top: 1px solid var(--line);
}

.approve-item:first-child {
  border-top: none;
}

.approve-actions {
  display: flex;
  gap: 8px;
}

.meta-panel {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(160px, 1fr));
  gap: 0;
  margin-bottom: 14px;
}

.meta-cell {
  padding: 12px 18px;
}

.meta-label {
  font-size: 11px;
  color: var(--ink-3);
  margin-bottom: 3px;
}

.meta-value {
  font-size: 13px;
  font-weight: 550;
}

.section-title {
  margin-bottom: 10px;
  font-weight: 600;
}

.panel + .panel {
  margin-top: 14px;
}

.log-state {
  margin-left: 6px;
}

.log-tools {
  display: flex;
  gap: 6px;
}

.log-pad .log-view,
.log-pad .log-empty {
  height: clamp(300px, calc(100vh - 620px), 760px);
}

.log-pad .log-view {
  max-height: none;
  font-size: 12.5px;
  line-height: 1.7;
}

.log-pad .log-empty {
  display: flex;
  align-items: center;
  justify-content: center;
}

.dot {
  display: inline-block;
  width: 6px;
  height: 6px;
  border-radius: 50%;
  margin: 0 4px;
  vertical-align: middle;
  background: var(--dot-idle);
}

.dot-ok {
  background: var(--ok);
}

.log-line.err {
  color: var(--danger);
}

.log-line.ok {
  color: var(--ok);
}

.log-line.warn {
  color: var(--warn);
}

.log-line.info {
  color: var(--brand);
}
</style>

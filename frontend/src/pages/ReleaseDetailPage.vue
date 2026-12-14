<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { openStream, request } from '@/lib/api'
import type { Approval, ApprovalList, Release, Service } from '@/lib/types'
import ReleaseStatusTag from '@/components/ReleaseStatusTag.vue'
import PipelineStages from '@/components/PipelineStages.vue'
import PublishDialog from '@/components/PublishDialog.vue'
import QuickReleaseDialog from '@/components/QuickReleaseDialog.vue'
import { useAuthStore } from '@/stores/auth'
import { formatDateTime } from '@/lib/format'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const queryClient = useQueryClient()

const releaseId = computed(() => route.params.id as string)

const { data, isLoading, refetch } = useQuery({
  queryKey: ['release', releaseId],
  queryFn: () => request<{ release: Release }>(`/api/releases/${releaseId.value}`).then((r) => r.release),
  refetchInterval: (query) => {
    const status = query.state.data?.status
    return status === 'deploying' || status === 'approved' ? 4000 : false
  },
})

const release = computed(() => data.value ?? null)

// 审批人打开待审批的单时，需要拿到审批单 id 才能操作
const { data: approvals } = useQuery({
  queryKey: ['approvals', 'pending', releaseId],
  queryFn: () => request<ApprovalList>('/api/approvals?status=pending'),
  enabled: computed(() => release.value?.status === 'pending_approval' && auth.canApprove),
})

const pendingApproval = computed<Approval | undefined>(() =>
  approvals.value?.items.find((item) => item.releaseId === releaseId.value),
)

// ── 流水线进度 ──────────────────────────────────────────────

// 阶段视图直接用后端落库的步骤：执行中的阶段耗时需要每 4 秒重算一次。
const tick = ref(Date.now())
let tickTimer: number | null = null

const stageSteps = computed(() =>
  (release.value?.steps ?? []).map((step) => ({
    name: step.name,
    status: step.status,
    startedAt: step.startedAt,
    finishedAt: step.finishedAt,
  })),
)

function duration(start: string | null, end: string | null) {
  if (!start) return ''
  const from = new Date(start).getTime()
  const to = end ? new Date(end).getTime() : Date.now()
  const sec = Math.max(0, Math.round((to - from) / 1000))
  if (sec < 60) return `${sec}s`
  return `${Math.floor(sec / 60)}m${sec % 60}s`
}

// ── 实时日志 ────────────────────────────────────────────────

interface LogLine {
  seq: number
  line: string
  kind: 'info' | 'dim' | 'err' | 'ok'
}

const logs = ref<LogLine[]>([])
const streaming = ref(false)
// 终态只追加一次结论行，避免 SSE 重连/状态刷新重复打印。
const finalLogged = ref(false)
const lastEventId = ref(0)
const logBox = ref<HTMLElement | null>(null)
// 是否跟随最新日志（用户向上翻历史时自动暂停）。
const autoScroll = ref(true)

let controller: AbortController | null = null
let reconnectTimer: number | null = null
let manualStop = false

function pushLog(seq: number, line: string) {
  const kind = line.startsWith('SUCCESS')
    ? 'ok'
    : /^(ERROR|fatal|failed|FAILED)/i.test(line)
      ? 'err'
      : line.startsWith('==>')
        ? 'info'
        : 'dim'
  logs.value.push({ seq, line, kind })
  // 日志可能上千行，超出后裁掉老的，避免 DOM 越来越大。
  if (logs.value.length > 1200) logs.value.splice(0, logs.value.length - 1200)
}

async function scrollToEnd(force = false) {
  // 用户往上翻日志时暂停自动滚动，否则每来一行就被拽回底部、根本看不了历史。
  if (!force && !autoScroll.value) return
  await nextTick()
  if (logBox.value) logBox.value.scrollTop = logBox.value.scrollHeight
}

/** 用户手动滚动后，靠是否贴近底部来判断要不要继续自动跟随。 */
function onLogScroll() {
  const el = logBox.value
  if (!el) return
  autoScroll.value = el.scrollHeight - el.scrollTop - el.clientHeight < 40
}

/** 「回到最新」：恢复跟随并立即贴底。 */
async function jumpToLatest() {
  autoScroll.value = true
  await scrollToEnd(true)
}

function handleEvent(payload: Record<string, unknown>) {
  const type = payload.type as string

  if (type === 'release.log') {
    pushLog(Number(payload.seq ?? 0), String(payload.line ?? ''))
    void scrollToEnd()
    return
  }

  if (type === 'release.step') {
    const seq = Number(payload.seq ?? 0)
    const status = String(payload.status ?? '')
    if (status === 'running') pushLog(seq, t('releaseDetail.stepStarted', { seq }))
    if (status === 'failed') pushLog(seq, t('releaseDetail.stepFailed', { seq, detail: payload.detail ?? '' }))
    if (status === 'success') pushLog(seq, t('releaseDetail.stepSuccess', { seq }))
    void refetch()
    return
  }

  if (type === 'release.finished') {
    appendFinal(String(payload.status ?? release.value?.status ?? ''), String(payload.failureReason ?? ''))
    void refetch()
    void queryClient.invalidateQueries({ queryKey: ['releases'] })
    return
  }

  if (type === 'release.updated') {
    void refetch()
    void queryClient.invalidateQueries({ queryKey: ['releases'] })
  }
}

/** 在日志末尾追加终态结论：SUCCESS / 发布成功，或失败、取消。 */
function appendFinal(status: string, reason = '') {
  if (finalLogged.value) return
  if (status === 'success') {
    finalLogged.value = true
    pushLog(Date.now(), `SUCCESS  ${t('releaseDetail.releaseSuccess')}`)
  } else if (status === 'failed') {
    finalLogged.value = true
    pushLog(Date.now(), `FAILED  ${t('releaseDetail.releaseFailed')}${reason ? '：' + reason : ''}`)
  } else if (status === 'cancelled') {
    finalLogged.value = true
    pushLog(Date.now(), `CANCELLED  ${t('releaseDetail.releaseCancelled')}`)
  } else {
    return
  }
  void scrollToEnd(true)
}

async function startStream() {
  if (controller) controller.abort()
  controller = new AbortController()
  streaming.value = true
  manualStop = false

  try {
    await openStream(
      `/api/releases/${releaseId.value}/stream`,
      (event) => {
        if (event.id) lastEventId.value = event.id
        handleEvent(event.data)
        if (event.data.type === 'release.finished') {
          streaming.value = false
          return false
        }
      },
      { signal: controller.signal, lastEventId: lastEventId.value },
    )
  } catch (e) {
    if (manualStop || (e instanceof DOMException && e.name === 'AbortError')) return
    streaming.value = false
    // 发布还在跑就自动重连：用 lastEventId 续传，不会重复也不会丢。
    const status = release.value?.status
    if (status === 'deploying' || status === 'approved') {
      reconnectTimer = window.setTimeout(startStream, 2000)
    }
  } finally {
    streaming.value = false
    // 流结束后再补终态结论，保证它一定排在所有历史日志之后。
    if (!manualStop) {
      const status = release.value?.status
      if (status === 'success' || status === 'failed' || status === 'cancelled') {
        appendFinal(status, release.value?.failureReason ?? '')
      }
    }
  }
}

function stopStream() {
  manualStop = true
  controller?.abort()
  controller = null
  if (reconnectTimer) {
    clearTimeout(reconnectTimer)
    reconnectTimer = null
  }
}

onMounted(() => {
  void startStream()
  tickTimer = window.setInterval(() => { tick.value = Date.now() }, 1000)
})

onBeforeUnmount(() => {
  stopStream()
  if (tickTimer) {
    clearInterval(tickTimer)
    tickTimer = null
  }
})

// 「立即发布」会跳转到新发布单的同一路由，组件不会重新挂载，
// 必须显式切流，否则日志区还挂着上一条发布的 SSE。
watch(releaseId, () => {
  stopStream()
  logs.value = []
  finalLogged.value = false
  lastEventId.value = 0
  autoScroll.value = true
  void startStream()
})

watch(
  () => release.value?.status,
  (status) => {
    // 从「待审批」被批准后，流水线才会开始产生事件。
    if ((status === 'approved' || status === 'deploying') && !streaming.value) {
      void startStream()
    }
    // 页面刷新且不在流式接收时，补一行终态结论；流还在回放就等 finally。
    if ((status === 'success' || status === 'failed' || status === 'cancelled') && !streaming.value) {
      void nextTick().then(() => appendFinal(status, release.value?.failureReason ?? ''))
    }
  },
)

// ── 审批 / 重试 / 取消 ──────────────────────────────────────

async function approve() {
  if (!pendingApproval.value) return
  const { value } = await ElMessageBox.prompt(t('releaseDetail.approvePlaceholder'), t('releaseDetail.approveTitle'), {
    confirmButtonText: t('releaseDetail.approveConfirm'),
    cancelButtonText: t('common.cancel'),
    inputPlaceholder: t('releaseDetail.approveExample'),
  }).catch(() => ({ value: null }) as { value: string | null })

  if (value === null) return

  try {
    await request(`/api/approvals/${pendingApproval.value.id}/approve`, {
      method: 'POST',
      body: { comment: value ?? '' },
    })
    ElMessage.success(t('releaseDetail.approveSuccess'))
    void refetch()
    void startStream()
  } catch (e) {
    toastError(e, t('releaseDetail.approveFailed'))
  }
}

async function reject() {
  if (!pendingApproval.value) return
  const { value } = await ElMessageBox.prompt(t('releaseDetail.rejectPrompt'), t('releaseDetail.rejectTitle'), {
    confirmButtonText: t('releaseDetail.rejectConfirm'),
    cancelButtonText: t('common.cancel'),
    inputValidator: (val) => (val && val.trim().length >= 2 ? true : t('releaseDetail.rejectValidator')),
  }).catch(() => ({ value: null }) as { value: string | null })

  if (value === null) return

  try {
    await request(`/api/approvals/${pendingApproval.value.id}/reject`, { method: 'POST', body: { comment: value } })
    ElMessage.success(t('releaseDetail.rejectSuccess'))
    void refetch()
  } catch (e) {
    toastError(e, t('releaseDetail.rejectFailed'))
  }
}

async function retry() {
  try {
    await request(`/api/releases/${releaseId.value}/retry`, { method: 'POST' })
    ElMessage.success(t('releaseDetail.retryQueued'))
    logs.value = []
    lastEventId.value = 0
    autoScroll.value = true
    void refetch()
    void startStream()
  } catch (e) {
    toastError(e, t('releaseDetail.retryFailed'))
  }
}

/** 立即发布：K8s 目标走快速发布（只选分支/命名空间），虚拟机仍用完整表单。 */
const quickVisible = ref(false)
const quickK8sVisible = ref(false)
const quickK8sService = ref<Service | null>(null)
const quickK8sEnv = ref('')
const quickK8sBranch = ref('')
const quickK8sClusterId = ref('')
const quickK8sNamespace = ref('')

async function quickDeploy() {
  if (!release.value) return
  if (release.value.targetType !== 'k8s') {
    quickVisible.value = true
    return
  }
  try {
    const res = await request<{ service: Service }>(`/api/services/${release.value.serviceId}`)
    quickK8sService.value = res.service
    quickK8sEnv.value = release.value.env
    quickK8sBranch.value = release.value.branch
    quickK8sClusterId.value = release.value.target?.clusterId ?? ''
    quickK8sNamespace.value = release.value.target?.namespace ?? ''
    quickK8sVisible.value = true
  } catch (e) {
    toastError(e, t('releaseDetail.rollbackFailed'))
  }
}

function onQuickDeployed(created: Release) {
  void queryClient.invalidateQueries({ queryKey: ['releases'] })
  void router.push({ name: 'release-detail', params: { id: created.id } })
}

async function cancel() {
  try {
    await ElMessageBox.confirm(t('releaseDetail.cancelConfirm'), t('releaseDetail.cancelTitle'), {
      type: 'warning',
      confirmButtonText: t('releaseDetail.cancelPublish'),
      cancelButtonText: t('releaseDetail.cancelThink'),
    })
  } catch {
    return
  }

  try {
    await request(`/api/releases/${releaseId.value}/cancel`, { method: 'POST' })
    ElMessage.success(t('releaseDetail.cancelRequested'))
    void refetch()
  } catch (e) {
    toastError(e, t('releaseDetail.cancelFailed'))
  }
}

/** 删除已经结束的发布单：删完回到列表页，不留在一个已不存在的详情上。 */
async function removeRelease() {
  if (!release.value) return
  try {
    await ElMessageBox.confirm(t('releaseDetail.deleteConfirm'), t('releaseDetail.deleteTitle'), {
      type: 'warning',
      confirmButtonText: t('releaseDetail.delete'),
      cancelButtonText: t('releaseDetail.cancelThink'),
    })
  } catch {
    return
  }
  try {
    await request(`/api/releases/${releaseId.value}`, { method: 'DELETE' })
    ElMessage.success(t('releaseDetail.deleteSuccess'))
    void queryClient.invalidateQueries({ queryKey: ['releases'] })
    void router.push('/releases')
  } catch (e) {
    toastError(e, t('releaseDetail.deleteFailed'))
  }
}

// ── 回滚（下拉选择历史版本）────────────────────────────────
const rollbackVisible = ref(false)
const rollbackLoading = ref(false)
const rollbackSubmitting = ref(false)
const rollbackVersions = ref<{ version: string; env: string; finishedAt: string | null }[]>([])
const rollbackToVersion = ref('')

/** 打开回滚弹窗：拉取同一服务 + 环境的成功历史版本供下拉选择。 */
async function rollback() {
  if (!release.value) return
  rollbackToVersion.value = ''
  rollbackVersions.value = []
  rollbackVisible.value = true
  rollbackLoading.value = true
  try {
    const params = new URLSearchParams()
    params.set('serviceId', release.value.serviceId)
    params.set('env', release.value.env)
    params.set('status', 'success')
    params.set('limit', '200')
    const res = await request<{ items: Release[] }>(`/api/releases?${params.toString()}`)
    // 只保留非回滚单的成功版本，并按时间倒序；去重。
    const seen = new Set<string>()
    const versions = res.items
      .filter((r) => !r.rollbackFrom)
      .map((r) => ({ version: r.version, env: r.env, finishedAt: r.finishedAt }))
      .filter((v) => (seen.has(v.version) ? false : (seen.add(v.version), true)))
      .sort((a, b) => (a.finishedAt && b.finishedAt ? b.finishedAt.localeCompare(a.finishedAt) : 0))
    rollbackVersions.value = versions
    if (versions.length) rollbackToVersion.value = versions[0].version
  } catch (e) {
    toastError(e, t('releaseDetail.loadVersionsFailed'))
    rollbackVisible.value = false
  } finally {
    rollbackLoading.value = false
  }
}

/** 确认回滚到选中的版本。 */
async function confirmRollback() {
  if (!rollbackToVersion.value) return
  rollbackSubmitting.value = true
  try {
    await request(`/api/releases/${releaseId.value}/rollback`, {
      method: 'POST',
      body: { toVersion: rollbackToVersion.value },
    })
    ElMessage.success(t('releaseDetail.rollbackStarted'))
    rollbackVisible.value = false
    void queryClient.invalidateQueries({ queryKey: ['releases'] })
    void queryClient.invalidateQueries({ queryKey: ['release', releaseId.value] })
  } catch (e) {
    toastError(e, t('releaseDetail.rollbackFailed'))
  } finally {
    rollbackSubmitting.value = false
  }
}

function fmt(value: string | null) {
  if (!value) return '—'
  const d = new Date(value)
  return formatDateTime(d)
}
</script>

<template>
  <div class="page" v-loading="isLoading">
    <div class="page-head">
      <div>
        <div class="crumb">
          <el-link :underline="false" @click="router.push('/releases')">{{ t('releaseDetail.crumb') }}</el-link>
          <el-icon><ArrowRight /></el-icon>
          <span class="mono">{{ release?.version ?? '' }}</span>
        </div>
        <h1 class="page-title">
          {{ release?.serviceName }}
          <el-tag size="small" effect="plain" class="env">{{ release?.env }}</el-tag>
          <ReleaseStatusTag v-if="release" :status="release.status" :dry-run="release.dryRun" class="status" />
        </h1>
        <p class="page-desc mono">
          {{ release?.serviceKey }} · {{ release?.version }} · {{ release?.branch }} · {{ release?.commitSha }}
        </p>
        <div v-if="release" class="target-bar">
          <el-tag size="small" :type="release.targetType === 'k8s' ? 'success' : 'warning'" effect="light">
            {{ release.targetType === 'k8s' ? t('releaseDetail.k8sCluster') : t('releaseDetail.vm') }}
          </el-tag>
          <el-tag size="small" :type="release.dryRun ? 'info' : 'danger'" effect="plain">
            {{ release.dryRun ? t('releaseDetail.dryRunTag') : t('releaseDetail.realRunTag') }}
          </el-tag>
          <el-tag v-if="release.skipBuild" size="small" type="warning" effect="plain">{{ t('releaseDetail.skipBuildTag') }}</el-tag>
          <el-tag v-if="release.redeployFrom" size="small" type="success" effect="plain">{{ t('releaseDetail.redeployTag') }}</el-tag>
          <el-tag v-if="release.rollbackFrom" size="small" type="warning" effect="plain">
            {{ t('releaseDetail.rollbackTo', { version: release.rollbackToVersion || release.version }) }}
          </el-tag>
          <el-tag v-if="release.grayWeights?.length" size="small" type="warning" effect="light">
            {{ t('releaseDetail.gray', { weights: release.grayWeights.join('% → ') }) }}
          </el-tag>
          <el-tag
            v-if="release.approvalChain?.length && (release.approvalTotal ?? 1) > 1"
            size="small"
            type="info"
            effect="light"
          >
            {{ t('releaseDetail.countersign', { seq: release.approvalSeq, total: release.approvalTotal, level: release.approvalLevel }) }}
          </el-tag>
          <span class="mono target-text">
            <template v-if="release.targetType === 'k8s'">
              {{ release.target.workloadKind || 'Deployment' }} · {{ release.target.clusterId }} / {{ release.target.namespace }} / {{ release.target.deployment }}
            </template>
            <template v-else>
              {{ release.target.hostIds?.length ? t('releaseDetail.hostsCount', { n: release.target.hostIds.length }) : (release.target.ansibleGroup || t('releaseDetail.noHost')) }}
            </template>
          </span>
          <span class="mono target-text">{{ release.image }}</span>
        </div>
      </div>

      <div class="page-actions">
        <el-button
          v-if="auth.canWrite && ['success', 'failed', 'cancelled', 'rejected'].includes(release?.status ?? '')"
          type="success"
          plain
          @click="quickDeploy"
        >{{ t('releaseDetail.quickDeploy') }}</el-button>
        <el-button
          v-if="auth.canWrite && release?.status === 'success' && !release?.rollbackFrom"
          type="warning"
          plain
          @click="rollback"
        >{{ t('releaseDetail.rollbackVersion') }}</el-button>
        <el-button v-if="auth.canApprove && release?.status === 'pending_approval'" type="danger" plain @click="reject">
          {{ t('releaseDetail.reject') }}
        </el-button>
        <el-button v-if="auth.canApprove && release?.status === 'pending_approval'" type="primary" @click="approve">
          {{ t('releaseDetail.approve') }}
        </el-button>
        <el-button
          v-if="auth.canWrite && ['failed', 'cancelled'].includes(release?.status ?? '')"
          type="primary"
          @click="retry"
        >{{ t('releaseDetail.retry') }}</el-button>
        <el-button
          v-if="auth.canWrite && ['pending_approval', 'approved', 'deploying'].includes(release?.status ?? '')"
          @click="cancel"
        >{{ t('releaseDetail.cancel') }}</el-button>
        <el-button
          v-if="auth.canWrite && ['success', 'failed', 'cancelled', 'rejected'].includes(release?.status ?? '')"
          type="danger"
          plain
          @click="removeRelease"
        >{{ t('releaseDetail.delete') }}</el-button>
      </div>
    </div>

    <div class="detail-body">
      <!-- 流水线：整条横贯页面，5 个阶段均匀铺开，一眼看清卡在哪段 -->
      <div class="panel">
        <div class="panel-title">
          <span>{{ t('releaseDetail.pipeline') }}</span>
          <span class="tiny muted">{{ t('releaseDetail.doneCount', { n: release?.steps.filter((s) => s.status === 'success').length ?? 0 }) }}</span>
        </div>
        <div class="panel-pad pipeline-pad">
          <PipelineStages :steps="stageSteps" :now="tick" />

          <el-alert
            v-if="release?.failureReason"
            type="error"
            show-icon
            :closable="false"
            :title="release.failureReason"
            class="fail-alert"
          />
          <el-alert
            v-if="release?.rejectReason"
            type="warning"
            show-icon
            :closable="false"
            :title="t('releaseDetail.rejectReason') + release.rejectReason"
            class="fail-alert"
          />
        </div>
      </div>

      <!-- 元信息：压成一行，给日志让出高度 -->
      <div class="panel">
        <div class="panel-pad meta-grid">
          <div class="meta-item">
            <div class="meta-label">{{ t('releaseDetail.metaSubmitter') }}</div>
            <div class="meta-value">{{ release?.requestedByName }}</div>
          </div>
          <div class="meta-item">
            <div class="meta-label">{{ t('releaseDetail.metaApprover') }}</div>
            <div class="meta-value">{{ release?.approvedByName ?? t('releaseDetail.metaPending') }}</div>
          </div>
          <div class="meta-item">
            <div class="meta-label">{{ t('releaseDetail.metaJenkins') }}</div>
            <div class="meta-value mono">{{ release?.jenkinsBuildNo ? '#' + release.jenkinsBuildNo : '—' }}</div>
          </div>
          <div class="meta-item">
            <div class="meta-label">{{ t('releaseDetail.metaStartedAt') }}</div>
            <div class="meta-value tiny">{{ fmt(release?.startedAt ?? null) }}</div>
          </div>
          <div class="meta-item">
            <div class="meta-label">{{ t('releaseDetail.metaFinishedAt') }}</div>
            <div class="meta-value tiny">{{ fmt(release?.finishedAt ?? null) }}</div>
          </div>
          <div class="meta-item">
            <div class="meta-label">{{ t('releaseDetail.metaDuration') }}</div>
            <div class="meta-value">{{ duration(release?.startedAt ?? null, release?.finishedAt ?? null) || '—' }}</div>
          </div>
        </div>
      </div>

      <!-- 日志：占满剩余高度 -->
      <div class="panel">
        <div class="panel-title">
          <span>{{ t('releaseDetail.liveLogs') }}</span>
          <span class="log-head-extra">
            <el-button
              v-if="!autoScroll && logs.length"
              size="small"
              text
              type="primary"
              class="to-latest"
              @click="jumpToLatest"
            >{{ t('releaseDetail.backToLatest') }}</el-button>
            <span class="tiny muted">
              <span class="dot" :class="streaming ? 'dot-ok' : 'dot-idle'"></span>
              {{ streaming ? t('releaseDetail.receiving') : t('releaseDetail.ended') }}
              <template v-if="lastEventId"> · {{ t('releaseDetail.eventNo', { n: lastEventId }) }}</template>
            </span>
          </span>
        </div>
        <div class="panel-pad log-pad">
          <div v-if="logs.length === 0" class="empty log-empty">{{ t('releaseDetail.noLogs') }}</div>
          <div v-else ref="logBox" class="log-view" @scroll.passive="onLogScroll">
            <span v-for="(item, index) in logs" :key="index" class="log-line" :class="item.kind">{{ item.line }}</span>
          </div>
        </div>
      </div>
    </div>

    <PublishDialog
      v-model="quickVisible"
      :release-id="release?.id"
      @deployed="onQuickDeployed"
    />

    <QuickReleaseDialog
      v-model="quickK8sVisible"
      :service="quickK8sService"
      :initial-env="quickK8sEnv"
      :initial-branch="quickK8sBranch"
      :initial-cluster-id="quickK8sClusterId"
      :initial-namespace="quickK8sNamespace"
      @deployed="onQuickDeployed"
    />

    <!-- 指定版本回滚 -->
    <el-dialog v-model="rollbackVisible" :title="t('releaseDetail.rollbackTitle')" width="520px" destroy-on-close>
      <div v-loading="rollbackLoading">
        <p class="rollback-tip">
          {{ t('releaseDetail.rollbackTip', { name: release?.serviceName, env: release?.env }) }}
        </p>
        <el-form label-position="top">
          <el-form-item :label="t('releaseDetail.rollbackTargetVersion')">
            <el-select
              v-model="rollbackToVersion"
              :placeholder="t('releaseDetail.selectVersion')"
              style="width: 100%"
              :loading="rollbackLoading"
            >
              <el-option
                v-for="v in rollbackVersions"
                :key="v.version"
                :label="v.version"
                :value="v.version"
              >
                <span class="mono">{{ v.version }}</span>
                <span v-if="v.finishedAt" class="tiny muted" style="float: right">
                  {{ fmt(v.finishedAt) }}
                </span>
              </el-option>
            </el-select>
          </el-form-item>
        </el-form>
        <el-alert
          v-if="!rollbackLoading && rollbackVersions.length === 0"
          type="info"
          :closable="false"
          show-icon
          :title="t('releaseDetail.noRollbackVersion')"
          :description="t('releaseDetail.noRollbackVersionDesc')"
        />
      </div>
      <template #footer>
        <el-button @click="rollbackVisible = false">{{ t('common.cancel') }}</el-button>
        <el-button
          type="primary"
          :loading="rollbackSubmitting"
          :disabled="!rollbackToVersion || rollbackVersions.length === 0"
          @click="confirmRollback"
        >{{ t('releaseDetail.confirmRollback') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.crumb {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12px;
  color: var(--ink-3);
  margin-bottom: 6px;
}

.env {
  margin-left: 8px;
  vertical-align: 2px;
}

.status {
  margin-left: 6px;
  vertical-align: 2px;
}

/* 所有区块竖排：流水线 → 元信息 → 日志，日志吃掉剩余高度 */
.detail-body {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.pipeline-pad {
  padding: 14px 18px 10px;
}

.steps {
  height: auto;
}

.steps :deep(.el-step__title) {
  font-size: 13.5px;
  line-height: 1.5;
}

.steps :deep(.el-step__description) {
  padding-bottom: 10px;
}

.step-desc {
  display: flex;
  align-items: center;
  gap: 8px;
}

.fail-alert {
  margin-top: 8px;
}

/* 元信息一行铺满（6 列），窄屏退成 3 列两行 */
.meta-grid {
  display: grid;
  grid-template-columns: repeat(6, minmax(0, 1fr));
  gap: 10px 18px;
  padding: 12px 18px;
}

@media (max-width: 1080px) {
  .meta-grid {
    grid-template-columns: repeat(3, minmax(0, 1fr));
  }
}

.meta-label {
  font-size: 11.5px;
  color: var(--ink-3);
}

.meta-value {
  margin-top: 3px;
  font-weight: 550;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

/* ── 日志面板：占满剩余高度，字号略放大 ─────────────────── */

.log-pad {
  display: flex;
  flex-direction: column;
  min-height: 0;
  padding: 12px 14px 14px;
}

.log-pad .log-view,
.log-pad .log-empty {
  /* 吃掉标题/流水线/元信息之外的剩余视口高度；窗口很矮时保底 400px，
     很高的屏幕封顶 900px，避免日志被拉成空白一片 */
  height: clamp(400px, calc(100vh - 520px), 900px);
}

.log-pad .log-view {
  max-height: none;
  font-size: 13px;
  line-height: 1.75;
}

.log-pad .log-empty {
  display: flex;
  align-items: center;
  justify-content: center;
}

.log-head-extra {
  display: flex;
  align-items: center;
  gap: 10px;
}

.to-latest {
  height: auto;
  padding: 0 2px;
}
.target-bar {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  margin-top: 8px;
}

.target-text {
  font-size: 12px;
  color: var(--el-text-color-secondary);
}

.rollback-tip {
  margin: 0 0 16px;
  color: var(--ink-2);
  font-size: 13px;
  line-height: 1.6;
}
</style>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Approval, ApprovalList, PipelineApprovalItem, PipelineApprovalList } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import ReleaseStatusTag from '@/components/ReleaseStatusTag.vue'
import { formatDateTime } from '@/lib/format'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const auth = useAuthStore()
const queryClient = useQueryClient()
const tab = ref<'pending' | 'approved' | 'rejected'>('pending')

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['approvals', tab],
  queryFn: () => request<ApprovalList>(`/api/approvals?status=${tab.value}`),
  refetchInterval: 15_000,
})

const items = computed(() => data.value?.items ?? [])

const { data: pipelineData, isLoading: pipelineLoading, isFetching: pipelineFetching, refetch: refetchPipeline } = useQuery({
  queryKey: ['pipeline-approvals', tab],
  queryFn: () => request<PipelineApprovalList>(`/api/pipelines/approvals?status=${tab.value}`),
  refetchInterval: 15_000,
})

const pipelineItems = computed(() => pipelineData.value?.items ?? [])
const totalPending = computed(() => (data.value?.pendingCount ?? 0) + (pipelineData.value?.pendingCount ?? 0))

function refreshAll() {
  void refetch()
  void refetchPipeline()
}

/** 是否存在多级会签的单据，有才显示「会签进度」列。 */
const hasMultiLevel = computed(() => items.value.some((i) => (i.total ?? 1) > 1))

async function approve(item: Approval) {
  let comment = ''
  try {
    const result = await ElMessageBox.prompt(
      t('approvals.approvePrompt', { name: item.serviceName, version: item.version, env: item.env }),
      t('approvals.approveTitle'),
      { confirmButtonText: t('approvals.approveConfirm'), cancelButtonText: t('common.cancel'), inputPlaceholder: t('approvals.approvePlaceholder') },
    )
    comment = result.value ?? ''
  } catch {
    return
  }

  try {
    await request(`/api/approvals/${item.id}/approve`, { method: 'POST', body: { comment } })
    ElMessage.success(t('approvals.approveSuccess'))
    void queryClient.invalidateQueries({ queryKey: ['approvals'] })
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
  } catch (e) {
    toastError(e, t('approvals.approveFailed'))
  }
}

async function reject(item: Approval) {
  let comment = ''
  try {
    const result = await ElMessageBox.prompt(t('approvals.rejectPrompt'), t('approvals.rejectTitle'), {
      confirmButtonText: t('approvals.rejectConfirm'),
      cancelButtonText: t('common.cancel'),
      inputValidator: (value) => (value && value.trim().length >= 2 ? true : t('approvals.rejectValidator')),
    })
    comment = result.value ?? ''
  } catch {
    return
  }

  try {
    await request(`/api/approvals/${item.id}/reject`, { method: 'POST', body: { comment } })
    ElMessage.success(t('approvals.rejectSuccess'))
    void queryClient.invalidateQueries({ queryKey: ['approvals'] })
  } catch (e) {
    toastError(e, t('approvals.rejectFailed'))
  }
}

// ── 流水线审批 ──────────────────────────────────────────────

async function approvePipeline(item: PipelineApprovalItem) {
  let comment = ''
  try {
    const result = await ElMessageBox.prompt(
      t('approvals.pipelineApprovePrompt', { name: item.pipelineName, step: item.stepName }),
      t('approvals.approveTitle'),
      {
        confirmButtonText: t('approvals.approveConfirm'),
        cancelButtonText: t('common.cancel'),
        inputPlaceholder: t('approvals.approvePlaceholder'),
      },
    )
    comment = result.value ?? ''
  } catch {
    return
  }

  try {
    await request(`/api/pipeline-executions/${item.executionId}/approve`, {
      method: 'POST',
      body: { stepKey: item.stepKey, comment },
    })
    ElMessage.success(t('approvals.approveSuccess'))
    void queryClient.invalidateQueries({ queryKey: ['pipeline-approvals'] })
    void queryClient.invalidateQueries({ queryKey: ['pipeline-executions'] })
  } catch (e) {
    toastError(e, t('approvals.approveFailed'))
  }
}

async function rejectPipeline(item: PipelineApprovalItem) {
  let comment = ''
  try {
    const result = await ElMessageBox.prompt(
      t('approvals.pipelineRejectPrompt', { name: item.pipelineName, step: item.stepName }),
      t('approvals.rejectTitle'),
      {
        confirmButtonText: t('approvals.rejectConfirm'),
        cancelButtonText: t('common.cancel'),
        inputValidator: (value) => (value && value.trim().length >= 2 ? true : t('approvals.rejectValidator')),
      },
    )
    comment = result.value ?? ''
  } catch {
    return
  }

  try {
    await request(`/api/pipeline-executions/${item.executionId}/reject`, {
      method: 'POST',
      body: { stepKey: item.stepKey, comment },
    })
    ElMessage.success(t('approvals.rejectSuccess'))
    void queryClient.invalidateQueries({ queryKey: ['pipeline-approvals'] })
    void queryClient.invalidateQueries({ queryKey: ['pipeline-executions'] })
  } catch (e) {
    toastError(e, t('approvals.rejectFailed'))
  }
}

function pipelineStatusText(status: string) {
  if (status === 'approved') return t('approvals.statusApproved')
  if (status === 'rejected') return t('approvals.statusRejected')
  return t('approvals.statusPending')
}

function pipelineStatusType(status: string) {
  if (status === 'approved') return 'success'
  if (status === 'rejected') return 'danger'
  return 'warning'
}

function fmt(value: string | null) {
  if (!value) return '—'
  return formatDateTime(value)
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('approvals.title') }}</h1>
        <p class="page-desc">
          {{ t('approvals.desc') }}
          <el-tag v-if="totalPending > 0" type="danger" size="small" effect="light" class="badge">
            {{ t('approvals.pendingBadge', { n: totalPending }) }}
          </el-tag>
        </p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching || pipelineFetching" @click="refreshAll">
          <el-icon><Refresh /></el-icon>
        </el-button>
      </div>
    </div>

    <div class="panel" v-loading="isLoading || pipelineLoading">
      <el-tabs v-model="tab" class="tabs">
        <el-tab-pane :label="t('approvals.tabPending')" name="pending" />
        <el-tab-pane :label="t('approvals.tabApproved')" name="approved" />
        <el-tab-pane :label="t('approvals.tabRejected')" name="rejected" />
      </el-tabs>

      <div class="section-title">
        <span>{{ t('approvals.releaseTitle') }}</span>
        <span class="tiny muted">{{ t('approvals.releaseDesc') }}</span>
      </div>

      <el-table :data="items" row-key="id">
        <el-table-column :label="t('approvals.colService')" min-width="170">
          <template #default="{ row }">
            <div class="cell-main">{{ row.serviceName }}</div>
            <div class="cell-sub mono">{{ row.serviceKey }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('approvals.colVersionEnv')" width="160">
          <template #default="{ row }">
            <span class="mono">{{ row.version }}</span>
            <el-tag size="small" effect="plain" class="env">{{ row.env }}</el-tag>
          </template>
        </el-table-column>

        <el-table-column v-if="hasMultiLevel" :label="t('approvals.colProgress')" width="150">
          <template #default="{ row }">
            <template v-if="row.total && row.total > 1">
              <div class="cell-main">{{ row.levelName || t('approvals.level', { n: row.seq }) }}</div>
              <div class="cell-sub">{{ t('approvals.levelOf', { seq: row.seq, total: row.total }) }}</div>
            </template>
            <template v-else>
              <span class="tiny muted">{{ t('approvals.singleLevel') }}</span>
            </template>
          </template>
        </el-table-column>

        <el-table-column :label="t('approvals.colReleaseStatus')" width="120">
          <template #default="{ row }"><ReleaseStatusTag :status="row.releaseStatus" /></template>
        </el-table-column>

        <el-table-column :label="t('approvals.colSubmit')" width="160">
          <template #default="{ row }">
            <div class="cell-main">{{ row.requestedByName }}</div>
            <div class="cell-sub">{{ fmt(row.createdAt) }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('approvals.colDecision')" min-width="200">
          <template #default="{ row }">
            <template v-if="row.status === 'pending'">
              <span class="tiny muted">{{ t('approvals.waiting') }}</span>
            </template>
            <template v-else>
              <div class="cell-main">{{ row.decidedByName }}</div>
              <div class="cell-sub">{{ fmt(row.decidedAt) }}{{ row.comment ? ` · ${row.comment}` : '' }}</div>
            </template>
          </template>
        </el-table-column>

        <el-table-column :label="t('approvals.colActions')" width="180" fixed="right">
          <template #default="{ row }">
            <template v-if="row.status === 'pending' && auth.canApprove">
              <el-button size="small" type="primary" @click="approve(row)">{{ t('approvals.approve') }}</el-button>
              <el-button size="small" type="danger" plain @click="reject(row)">{{ t('approvals.reject') }}</el-button>
            </template>
            <el-button size="small" text type="primary" @click="$router.push(`/releases/${row.releaseId}`)">
              {{ t('approvals.viewRelease') }}
            </el-button>
          </template>
        </el-table-column>

        <template #empty>
          <div class="empty">{{ tab === 'pending' ? t('approvals.emptyPending') : t('approvals.emptyRecords') }}</div>
        </template>
      </el-table>

      <div class="section-title">
        <span>{{ t('approvals.pipelineTitle') }}</span>
        <span class="tiny muted">{{ t('approvals.pipelineDesc') }}</span>
      </div>

      <el-table :data="pipelineItems" row-key="id">
        <el-table-column :label="t('approvals.colPipeline')" min-width="220">
          <template #default="{ row }">
            <div class="cell-main">{{ row.pipelineName }}</div>
            <div class="cell-sub mono">{{ row.pipelineId }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('approvals.colStep')" min-width="180">
          <template #default="{ row }">
            <div class="cell-main">{{ row.stepName }}</div>
            <div class="cell-sub mono">{{ row.stepKey }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('approvals.colStatus')" width="100">
          <template #default="{ row }">
            <el-tag size="small" :type="pipelineStatusType(row.status)" effect="light">
              {{ pipelineStatusText(row.status) }}
            </el-tag>
          </template>
        </el-table-column>

        <el-table-column :label="t('approvals.colSubmit')" width="160">
          <template #default="{ row }">
            <div class="cell-main">{{ fmt(row.requestedAt) }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('approvals.colDecision')" min-width="200">
          <template #default="{ row }">
            <span v-if="row.status === 'pending'" class="tiny muted">{{ t('approvals.waiting') }}</span>
            <template v-else>
              <div class="cell-main">{{ row.decidedBy }}</div>
              <div class="cell-sub">{{ fmt(row.decidedAt) }}{{ row.comment ? ` · ${row.comment}` : '' }}</div>
            </template>
          </template>
        </el-table-column>

        <el-table-column :label="t('approvals.colActions')" width="220" fixed="right">
          <template #default="{ row }">
            <template v-if="row.status === 'pending' && auth.canApprove">
              <el-button size="small" type="primary" @click="approvePipeline(row)">{{ t('approvals.approve') }}</el-button>
              <el-button size="small" type="danger" plain @click="rejectPipeline(row)">{{ t('approvals.reject') }}</el-button>
            </template>
            <el-button size="small" text type="primary" @click="$router.push(`/pipeline-executions/${row.executionId}`)">
              {{ t('approvals.viewExecution') }}
            </el-button>
          </template>
        </el-table-column>

        <template #empty>
          <div class="empty">
            {{ tab === 'pending' ? t('approvals.pipelineEmptyPending') : t('approvals.pipelineEmptyRecords') }}
          </div>
        </template>
      </el-table>
    </div>
  </div>
</template>

<style scoped>
.tabs {
  padding: 0 18px;
}

.tabs :deep(.el-tabs__header) {
  margin-bottom: 0;
}

.section-title {
  display: flex;
  align-items: baseline;
  gap: 8px;
  padding: 14px 18px 6px;
  font-weight: 600;
}

.section-title .tiny {
  font-weight: 400;
}

.cell-main {
  font-weight: 550;
}

.cell-sub {
  color: var(--ink-3);
  font-size: 12px;
}

.env {
  margin-left: 6px;
}

.badge {
  margin-left: 8px;
}
</style>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Approval, ApprovalList } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import ReleaseStatusTag from '@/components/ReleaseStatusTag.vue'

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
    ElMessage.error(e instanceof Error ? e.message : t('approvals.approveFailed'))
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
    ElMessage.error(e instanceof Error ? e.message : t('approvals.rejectFailed'))
  }
}

function fmt(value: string | null) {
  if (!value) return '—'
  return new Date(value).toLocaleString('zh-CN', { hour12: false })
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('approvals.title') }}</h1>
        <p class="page-desc">
          {{ t('approvals.desc') }}
          <el-tag v-if="data && data.pendingCount > 0" type="danger" size="small" effect="light" class="badge">
            {{ t('approvals.pendingBadge', { n: data.pendingCount }) }}
          </el-tag>
        </p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
      </div>
    </div>

    <div class="panel" v-loading="isLoading">
      <el-tabs v-model="tab" class="tabs">
        <el-tab-pane :label="t('approvals.tabPending')" name="pending" />
        <el-tab-pane :label="t('approvals.tabApproved')" name="approved" />
        <el-tab-pane :label="t('approvals.tabRejected')" name="rejected" />
      </el-tabs>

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

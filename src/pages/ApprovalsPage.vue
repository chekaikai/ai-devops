<script setup lang="ts">
import { computed, ref } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { request } from '@/lib/api'
import type { Approval, ApprovalList } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import ReleaseStatusTag from '@/components/ReleaseStatusTag.vue'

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
      `${item.serviceName} ${item.version} → ${item.env}，通过后立即开始执行流水线。`,
      '通过审批',
      { confirmButtonText: '通过并发布', cancelButtonText: '取消', inputPlaceholder: '审批备注（可选）' },
    )
    comment = result.value ?? ''
  } catch {
    return
  }

  try {
    await request(`/api/approvals/${item.id}/approve`, { method: 'POST', body: { comment } })
    ElMessage.success('已通过，流水线开始执行')
    void queryClient.invalidateQueries({ queryKey: ['approvals'] })
    void queryClient.invalidateQueries({ queryKey: ['dashboard'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '审批失败')
  }
}

async function reject(item: Approval) {
  let comment = ''
  try {
    const result = await ElMessageBox.prompt('请填写驳回原因（至少 2 个字），提交人能看到这段说明。', '驳回发布', {
      confirmButtonText: '确认驳回',
      cancelButtonText: '取消',
      inputValidator: (value) => (value && value.trim().length >= 2 ? true : '请填写驳回原因'),
    })
    comment = result.value ?? ''
  } catch {
    return
  }

  try {
    await request(`/api/approvals/${item.id}/reject`, { method: 'POST', body: { comment } })
    ElMessage.success('已驳回')
    void queryClient.invalidateQueries({ queryKey: ['approvals'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '驳回失败')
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
        <h1 class="page-title">审批</h1>
        <p class="page-desc">
          审批人不能审批自己提交的单；管理员可自审，自审操作会标注在审计日志里
          <el-tag v-if="data && data.pendingCount > 0" type="danger" size="small" effect="light" class="badge">
            {{ data.pendingCount }} 条待处理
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
        <el-tab-pane label="待审批" name="pending" />
        <el-tab-pane label="已通过" name="approved" />
        <el-tab-pane label="已驳回" name="rejected" />
      </el-tabs>

      <el-table :data="items" row-key="id">
        <el-table-column label="服务" min-width="170">
          <template #default="{ row }">
            <div class="cell-main">{{ row.serviceName }}</div>
            <div class="cell-sub mono">{{ row.serviceKey }}</div>
          </template>
        </el-table-column>

        <el-table-column label="版本 / 环境" width="160">
          <template #default="{ row }">
            <span class="mono">{{ row.version }}</span>
            <el-tag size="small" effect="plain" class="env">{{ row.env }}</el-tag>
          </template>
        </el-table-column>

        <el-table-column v-if="hasMultiLevel" label="会签进度" width="150">
          <template #default="{ row }">
            <template v-if="row.total && row.total > 1">
              <div class="cell-main">{{ row.levelName || '第 ' + row.seq + ' 级' }}</div>
              <div class="cell-sub">{{ row.seq }}/{{ row.total }} 级</div>
            </template>
            <template v-else>
              <span class="tiny muted">单级</span>
            </template>
          </template>
        </el-table-column>

        <el-table-column label="发布单状态" width="120">
          <template #default="{ row }"><ReleaseStatusTag :status="row.releaseStatus" /></template>
        </el-table-column>

        <el-table-column label="提交" width="160">
          <template #default="{ row }">
            <div class="cell-main">{{ row.requestedByName }}</div>
            <div class="cell-sub">{{ fmt(row.createdAt) }}</div>
          </template>
        </el-table-column>

        <el-table-column label="决策" min-width="200">
          <template #default="{ row }">
            <template v-if="row.status === 'pending'">
              <span class="tiny muted">等待处理</span>
            </template>
            <template v-else>
              <div class="cell-main">{{ row.decidedByName }}</div>
              <div class="cell-sub">{{ fmt(row.decidedAt) }}{{ row.comment ? ` · ${row.comment}` : '' }}</div>
            </template>
          </template>
        </el-table-column>

        <el-table-column label="操作" width="180" fixed="right">
          <template #default="{ row }">
            <template v-if="row.status === 'pending' && auth.canApprove">
              <el-button size="small" type="primary" @click="approve(row)">通过</el-button>
              <el-button size="small" type="danger" plain @click="reject(row)">驳回</el-button>
            </template>
            <el-button size="small" text type="primary" @click="$router.push(`/releases/${row.releaseId}`)">
              查看发布
            </el-button>
          </template>
        </el-table-column>

        <template #empty>
          <div class="empty">{{ tab === 'pending' ? '没有待审批的发布单' : '暂无记录' }}</div>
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

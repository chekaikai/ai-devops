<script setup lang="ts">
import { computed, ref } from 'vue'
import { keepPreviousData, useQuery } from '@tanstack/vue-query'
import { request } from '@/lib/api'
import type { AuditEntry } from '@/lib/types'

const action = ref('')
const page = ref(1)
const pageSize = 20

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['audit', { action, page }],
  queryFn: () => {
    const params = new URLSearchParams()
    if (action.value) params.set('action', action.value)
    params.set('limit', String(pageSize))
    params.set('offset', String((page.value - 1) * pageSize))
    return request<{ items: AuditEntry[]; total: number }>(`/api/audit?${params.toString()}`)
  },
  placeholderData: keepPreviousData,
})

const items = computed(() => data.value?.items ?? [])
const total = computed(() => data.value?.total ?? 0)

const actions = [
  { label: '发布创建', value: 'release.create' },
  { label: '发布审批通过', value: 'release.approve' },
  { label: '发布驳回', value: 'release.reject' },
  { label: '发布重试', value: 'release.retry' },
  { label: '发布取消', value: 'release.cancel' },
  { label: '配置创建', value: 'config.create' },
  { label: '配置更新', value: 'config.update' },
  { label: '配置下发', value: 'config.deploy' },
  { label: '主机新增', value: 'host.create' },
  { label: '主机修改', value: 'host.update' },
  { label: '主机删除', value: 'host.delete' },
  { label: '终端登录', value: 'host.terminal.open' },
]

const actionLabel = (value: string) => actions.find((item) => item.value === value)?.label ?? value

function fmt(value: string) {
  return new Date(value).toLocaleString('zh-CN', { hour12: false })
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">审计</h1>
        <p class="page-desc">所有变更与敏感操作留痕，只读不可修改</p>
      </div>
      <div class="page-actions">
        <el-select v-model="action" placeholder="全部动作" clearable style="width: 170px" @change="page = 1">
          <el-option v-for="item in actions" :key="item.value" :label="item.label" :value="item.value" />
        </el-select>
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
      </div>
    </div>

    <div class="panel" v-loading="isLoading">
      <el-table :data="items" row-key="id">
        <el-table-column label="时间" width="170">
          <template #default="{ row }"><span class="tiny mono">{{ fmt(row.createdAt) }}</span></template>
        </el-table-column>

        <el-table-column label="操作人" width="130">
          <template #default="{ row }">{{ row.actorName }}</template>
        </el-table-column>

        <el-table-column label="动作" width="150">
          <template #default="{ row }">
            <el-tag size="small" effect="plain">{{ actionLabel(row.action) }}</el-tag>
          </template>
        </el-table-column>

        <el-table-column label="对象" width="180">
          <template #default="{ row }">
            <span class="tiny muted">{{ row.targetType }}</span>
            <span class="mono tiny id">{{ row.targetId.slice(0, 8) }}</span>
          </template>
        </el-table-column>

        <el-table-column label="详情" min-width="260">
          <template #default="{ row }"><span class="tiny">{{ row.detail }}</span></template>
        </el-table-column>

        <template #empty><div class="empty">暂无审计记录</div></template>
      </el-table>

      <div class="pager">
        <el-pagination
          v-model:current-page="page"
          :page-size="pageSize"
          :total="total"
          layout="total, prev, pager, next"
          background
        />
      </div>
    </div>
  </div>
</template>

<style scoped>
.id {
  margin-left: 6px;
  color: var(--ink-3);
}

.pager {
  display: flex;
  justify-content: flex-end;
  padding: 12px 16px;
  border-top: 1px solid var(--line);
}
</style>

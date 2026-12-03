<script setup lang="ts">
import { computed, ref } from 'vue'
import { keepPreviousData, useQuery } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { AuditEntry } from '@/lib/types'
import { formatDateTime } from '@/lib/format'

const { t } = useI18n()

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

const actions = computed(() => [
  { label: t('audit.actionReleaseCreate'), value: 'release.create' },
  { label: t('audit.actionReleaseApprove'), value: 'release.approve' },
  { label: t('audit.actionReleaseReject'), value: 'release.reject' },
  { label: t('audit.actionReleaseRetry'), value: 'release.retry' },
  { label: t('audit.actionReleaseCancel'), value: 'release.cancel' },
  { label: t('audit.actionConfigCreate'), value: 'config.create' },
  { label: t('audit.actionConfigUpdate'), value: 'config.update' },
  { label: t('audit.actionConfigDeploy'), value: 'config.deploy' },
  { label: t('audit.actionHostCreate'), value: 'host.create' },
  { label: t('audit.actionHostUpdate'), value: 'host.update' },
  { label: t('audit.actionHostDelete'), value: 'host.delete' },
  { label: t('audit.actionTerminalOpen'), value: 'host.terminal.open' },
])

const actionLabel = (value: string) => actions.value.find((item) => item.value === value)?.label ?? value

function fmt(value: string) {
  return formatDateTime(value)
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('audit.title') }}</h1>
        <p class="page-desc">{{ t('audit.desc') }}</p>
      </div>
      <div class="page-actions">
        <el-select v-model="action" :placeholder="t('audit.allActions')" clearable style="width: 170px" @change="page = 1">
          <el-option v-for="item in actions" :key="item.value" :label="item.label" :value="item.value" />
        </el-select>
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
      </div>
    </div>

    <div class="panel" v-loading="isLoading">
      <el-table :data="items" row-key="id">
        <el-table-column :label="t('audit.colTime')" width="170">
          <template #default="{ row }"><span class="tiny mono">{{ fmt(row.createdAt) }}</span></template>
        </el-table-column>

        <el-table-column :label="t('audit.colActor')" width="130">
          <template #default="{ row }">{{ row.actorName }}</template>
        </el-table-column>

        <el-table-column :label="t('audit.colAction')" width="150">
          <template #default="{ row }">
            <el-tag size="small" effect="plain">{{ actionLabel(row.action) }}</el-tag>
          </template>
        </el-table-column>

        <el-table-column :label="t('audit.colObject')" width="180">
          <template #default="{ row }">
            <span class="tiny muted">{{ row.targetType }}</span>
            <span class="mono tiny id">{{ row.targetId.slice(0, 8) }}</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('audit.colDetail')" min-width="260">
          <template #default="{ row }"><span class="tiny">{{ row.detail }}</span></template>
        </el-table-column>

        <template #empty><div class="empty">{{ t('audit.empty') }}</div></template>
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

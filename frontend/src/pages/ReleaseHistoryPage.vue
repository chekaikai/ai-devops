<script setup lang="ts">
import { ref, watch } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import ReleaseStatusTag from '@/components/ReleaseStatusTag.vue'
import PipelineStatusTag from '@/components/pipeline/PipelineStatusTag.vue'

interface Delivery {
  id: string
  source: 'quick' | 'pipeline'
  name: string
  env: string
  version: string
  status: string
  actor: string
  createdAt: string
  dryRun: boolean
  rollback: boolean
}
const { t } = useI18n()
const source = ref('')
const keyword = ref('')
const page = ref(1)
watch([source, keyword], () => { page.value = 1 })
const { data, isLoading, isError, refetch } = useQuery({
  queryKey: ['release-history', source, keyword, page],
  queryFn: () => {
    const q = new URLSearchParams({ source: source.value, keyword: keyword.value.trim(), page: String(page.value) })
    return request<{ items: Delivery[], more: boolean }>(`/api/releases/history?${q}`)
  },
  refetchInterval: 15000,
})
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('deliveryHistory.title') }}</h1>
        <p class="page-desc">{{ t('deliveryHistory.desc') }}</p>
      </div>
      <div class="page-actions">
        <el-input v-model="keyword" clearable maxlength="100" :placeholder="t('deliveryHistory.search')" style="width: 250px" />
        <el-select v-model="source" :placeholder="t('deliveryHistory.all')" style="width: 155px">
          <el-option :label="t('deliveryHistory.all')" value="" />
          <el-option :label="t('menu.releases')" value="quick" />
          <el-option :label="t('menu.pipelines')" value="pipeline" />
        </el-select>
        <el-button icon="Refresh" :aria-label="t('common.refresh')" @click="refetch()" />
      </div>
    </div>
    <el-alert v-if="isError" type="error" :closable="false" :title="t('deliveryHistory.fail')" />
    <el-card v-else shadow="never">
      <el-table v-loading="isLoading" :data="data?.items ?? []">
        <el-table-column :label="t('deliveryHistory.name')" min-width="245">
          <template #default="{ row }">
            <router-link :to="{name: row.source === 'quick' ? 'release-detail' : 'pipeline-execution', params: { id: row.id }}">{{ row.name }}</router-link>
            <el-tag v-if="row.rollback" size="small" type="warning">{{ t('deliveryHistory.rollback') }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('deliveryHistory.source')" width="135">
          <template #default="{ row }">{{ t(row.source === 'quick' ? 'menu.releases' : 'menu.pipelines') }}</template>
        </el-table-column>
        <el-table-column :label="t('releases.colVersionTarget')" min-width="155">
          <template #default="{ row }">{{ [row.version, row.env].filter(Boolean).join(' · ') }}</template>
        </el-table-column>
        <el-table-column :label="t('common.status')" width="150">
          <template #default="{ row }">
            <ReleaseStatusTag v-if="row.source === 'quick'" :status="row.status" :dry-run="row.dryRun" />
            <PipelineStatusTag v-else :status="row.status" />
          </template>
        </el-table-column>
        <el-table-column prop="actor" :label="t('deliveryHistory.actor')" min-width="120" />
        <el-table-column :label="t('deliveryHistory.created')" width="195">
          <template #default="{ row }">{{ new Date(row.createdAt).toLocaleString() }}</template>
        </el-table-column>
      </el-table>
      <footer>
        <el-button :disabled="page <= 1" @click="page--">{{ t('deliveryHistory.prev') }}</el-button>
        <span>{{ page }}</span>
        <el-button :disabled="!data?.more" @click="page++">{{ t('deliveryHistory.next') }}</el-button>
      </footer>
    </el-card>
  </div>
</template>
<style scoped>
footer { display: flex; justify-content: flex-end; align-items: center; gap: 16px; margin-top: 16px; }
a { color: var(--el-color-primary); font-weight: 500; margin-right: 8px; }
</style>

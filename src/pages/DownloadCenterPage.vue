<script setup lang="ts">
import { computed, ref } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { ElMessage } from 'element-plus'
import { downloadFile, request } from '@/lib/api'
import { formatDateTime } from '@/lib/format'
import { toastError } from '@/lib/toast'

interface DownloadItem {
  path: string
  name: string
  service: string
  version: string
  size: number
  modifiedAt: string
}

const { t } = useI18n()
const keyword = ref('')
const downloading = ref('')

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['downloads'],
  queryFn: () => request<{ items: DownloadItem[] }>('/api/downloads'),
})

const items = computed(() => data.value?.items ?? [])

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  if (!kw) return items.value
  return items.value.filter(
    (item) =>
      item.name.toLowerCase().includes(kw) ||
      item.service.toLowerCase().includes(kw) ||
      item.version.toLowerCase().includes(kw),
  )
})

function formatSize(bytes: number): string {
  if (!bytes) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  const index = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1)
  return `${(bytes / 1024 ** index).toFixed(index === 0 ? 0 : 1)} ${units[index]}`
}

async function onDownload(row: DownloadItem) {
  downloading.value = row.path
  try {
    // 走带鉴权头的 fetch 下载，令牌不会出现在 URL 里。
    await downloadFile(`/api/downloads/file?path=${encodeURIComponent(row.path)}`, row.name)
    ElMessage.success(t('downloads.started'))
  } catch (err) {
    toastError(err, t('downloads.failed'))
  } finally {
    downloading.value = ''
  }
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('downloads.title') }}</h1>
        <p class="page-desc">{{ t('downloads.desc') }}</p>
      </div>
      <div class="page-actions">
        <el-input v-model="keyword" :placeholder="t('downloads.search')" clearable style="width: 240px">
          <template #prefix>
            <el-icon><Search /></el-icon>
          </template>
        </el-input>
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
      </div>
    </div>

    <div class="panel">
      <div class="summary tiny muted">{{ t('downloads.total', { count: filtered.length }) }}</div>
      <el-table v-loading="isLoading" :data="filtered" style="width: 100%">
        <el-table-column prop="name" :label="t('downloads.colName')" min-width="220">
          <template #default="{ row }">
            <span class="mono">{{ row.name }}</span>
          </template>
        </el-table-column>
        <el-table-column prop="service" :label="t('downloads.colService')" min-width="140" />
        <el-table-column prop="version" :label="t('downloads.colVersion')" min-width="120" />
        <el-table-column :label="t('downloads.colSize')" width="110">
          <template #default="{ row }">{{ formatSize(row.size) }}</template>
        </el-table-column>
        <el-table-column :label="t('downloads.colModified')" width="180">
          <template #default="{ row }">{{ formatDateTime(row.modifiedAt) }}</template>
        </el-table-column>
        <el-table-column :label="t('downloads.colAction')" width="120" fixed="right">
          <template #default="{ row }">
            <el-button
              link
              type="primary"
              :loading="downloading === row.path"
              @click="onDownload(row)"
            >
              {{ t('downloads.download') }}
            </el-button>
          </template>
        </el-table-column>
        <template #empty>
          <div class="empty">{{ t('downloads.empty') }}</div>
        </template>
      </el-table>
    </div>
  </div>
</template>

<style scoped>
.summary {
  margin-bottom: 10px;
}
</style>

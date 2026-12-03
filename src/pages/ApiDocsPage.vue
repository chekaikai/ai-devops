<script setup lang="ts">
import { computed, ref } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'

interface RouteDoc {
  method: string
  path: string
  group: string
  public: boolean
}

type TagType = 'success' | 'warning' | 'info' | 'primary' | 'danger'

// 同一套色板与 HTTP 语义保持一致：读成功色、写警示色、删除危险色。
const METHOD_TAG: Record<string, TagType> = {
  GET: 'success',
  POST: 'primary',
  PUT: 'warning',
  PATCH: 'warning',
  DELETE: 'danger',
}

const { t } = useI18n()
const keyword = ref('')

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['api-docs'],
  queryFn: () => request<{ items: RouteDoc[] }>('/api/api-docs'),
})

const items = computed(() => data.value?.items ?? [])

const filtered = computed(() => {
  const kw = keyword.value.trim().toLowerCase()
  if (!kw) return items.value
  return items.value.filter(
    (item) =>
      item.path.toLowerCase().includes(kw) ||
      item.method.toLowerCase().includes(kw) ||
      item.group.toLowerCase().includes(kw),
  )
})

// 按后端路由前缀分组，方便按模块查找。
const groups = computed(() => {
  const map = new Map<string, RouteDoc[]>()
  for (const item of filtered.value) {
    const list = map.get(item.group) ?? []
    list.push(item)
    map.set(item.group, list)
  }
  return Array.from(map.entries()).map(([group, routes]) => ({ group, routes }))
})

const methodType = (method: string): TagType => METHOD_TAG[method] ?? 'info'
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('apiDocs.title') }}</h1>
        <p class="page-desc">{{ t('apiDocs.desc') }}</p>
      </div>
      <div class="page-actions">
        <el-input v-model="keyword" :placeholder="t('apiDocs.search')" clearable style="width: 260px">
          <template #prefix>
            <el-icon><Search /></el-icon>
          </template>
        </el-input>
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
      </div>
    </div>

    <p class="hint tiny muted">{{ t('apiDocs.authTip') }}</p>

    <div v-loading="isLoading" class="groups">
      <div v-for="group in groups" :key="group.group" class="panel group-panel">
        <div class="group-head">
          <span class="group-name mono">{{ group.group }}</span>
          <span class="tiny muted">{{ t('apiDocs.count', { count: group.routes.length }) }}</span>
        </div>
        <div v-for="route in group.routes" :key="route.method + route.path" class="route-row">
          <el-tag size="small" effect="plain" :type="methodType(route.method)" class="method">
            {{ route.method }}
          </el-tag>
          <span class="mono path">{{ route.path }}</span>
          <span class="tiny" :class="route.public ? 'public' : 'muted'">
            {{ route.public ? t('apiDocs.public') : t('apiDocs.authRequired') }}
          </span>
        </div>
      </div>

      <div v-if="!groups.length && !isLoading" class="panel">
        <div class="empty">{{ t('apiDocs.empty') }}</div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.hint {
  margin: -6px 0 14px;
}

.groups {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.group-panel {
  padding: 12px 16px;
}

.group-head {
  display: flex;
  align-items: baseline;
  gap: 10px;
  padding-bottom: 8px;
  border-bottom: 1px solid var(--line);
}

.group-name {
  font-size: 13px;
  font-weight: 600;
  color: var(--ink);
}

.route-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 7px 0;
  border-bottom: 1px dashed var(--line);
}

.route-row:last-child {
  border-bottom: none;
}

.method {
  width: 56px;
  justify-content: center;
}

.path {
  flex: 1;
  font-size: 12px;
  color: var(--ink-2);
  overflow-wrap: anywhere;
}

.public {
  color: var(--ok);
}
</style>

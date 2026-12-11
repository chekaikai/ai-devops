<script setup lang="ts">
import { computed, nextTick, reactive, ref } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { openStream, request } from '@/lib/api'
import type { ConfigDetail, ConfigItem, Service } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import { formatDateTime } from '@/lib/format'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const auth = useAuthStore()
const queryClient = useQueryClient()

const envFilter = ref('')
const keyword = ref('')

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['configs', { env: envFilter, keyword }],
  queryFn: () => {
    const params = new URLSearchParams()
    if (envFilter.value) params.set('env', envFilter.value)
    if (keyword.value) params.set('keyword', keyword.value)
    return request<{ items: ConfigItem[]; adapterMode?: string }>(`/api/configs?${params.toString()}`)
  },
})

// 当前下发执行模式：mock 时前端要明确标注「模拟下发」，避免把假结果当成真实落地。
const isMock = computed(() => data.value?.adapterMode === 'mock')

const { data: services } = useQuery({
  queryKey: ['services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
})

// ── 编辑器 ──────────────────────────────────────────────────

const drawer = ref(false)
const detail = ref<ConfigDetail | null>(null)
const content = ref('')
const saving = ref(false)
const loadingDetail = ref(false)

async function openEditor(item: ConfigItem) {
  drawer.value = true
  loadingDetail.value = true
  detail.value = null
  try {
    const result = await request<{ config: ConfigDetail }>(`/api/configs/${item.id}`)
    detail.value = result.config
    content.value = result.config.content
  } catch (e) {
    toastError(e, t('configs.readFailed'))
  } finally {
    loadingDetail.value = false
  }
}

async function save() {
  if (!detail.value) return
  saving.value = true
  try {
    const result = await request<{ config: ConfigDetail }>(`/api/configs/${detail.value.id}`, {
      method: 'PUT',
      body: { content: content.value },
    })
    detail.value = result.config
    ElMessage.success(t('configs.saved', { n: result.config.version }))
    void queryClient.invalidateQueries({ queryKey: ['configs'] })
  } catch (e) {
    toastError(e, t('configs.saveFailed'))
  } finally {
    saving.value = false
  }
}

// ── 新建 ────────────────────────────────────────────────────

const createVisible = ref(false)
const creating = ref(false)
const form = reactive({ serviceId: '', env: '', name: '', format: 'yaml', content: '' })

function openCreate() {
  form.serviceId = services.value?.items[0]?.id ?? ''
  form.env = availableEnvs.value[0] ?? ''
  form.name = ''
  form.format = 'yaml'
  form.content = ''
  createVisible.value = true
}

const selectedService = computed(() => services.value?.items.find((s) => s.id === form.serviceId) ?? null)
const envOptions = computed(() => {
  const set = new Set<string>()
  for (const svc of services.value?.items ?? []) for (const t of svc.targets ?? []) if (t.env) set.add(t.env)
  return [...set].sort()
})
const availableEnvs = computed(() => {
  const own = selectedService.value?.targets.map((t) => t.env).filter(Boolean) ?? []
  return own.length ? [...new Set(own)] : envOptions.value
})

async function create() {
  if (!form.name.trim()) {
    ElMessage.warning(t('configs.nameRequired'))
    return
  }
  creating.value = true
  try {
    await request<{ config: ConfigDetail }>('/api/configs', { method: 'POST', body: { ...form } })
    ElMessage.success(t('configs.created'))
    createVisible.value = false
    void queryClient.invalidateQueries({ queryKey: ['configs'] })
  } catch (e) {
    toastError(e, t('configs.createFailed'))
  } finally {
    creating.value = false
  }
}

// ── 下发 ────────────────────────────────────────────────────

const deployVisible = ref(false)
const deployLines = ref<string[]>([])
const deployStatus = ref<'running' | 'success' | 'failed'>('running')
const deployBox = ref<HTMLElement | null>(null)
const deployConfigName = ref('')

async function deploy(item: ConfigItem) {
  deployConfigName.value = `${item.name} v${item.version}`
  deployLines.value = []
  deployStatus.value = 'running'
  deployVisible.value = true

  try {
    const result = await request<{ deploymentId: string }>(`/api/configs/${item.id}/deploy`, { method: 'POST' })
    void queryClient.invalidateQueries({ queryKey: ['configs'] })

    await openStream(`/api/configs/deployments/${result.deploymentId}/stream`, (event) => {
      const type = event.data.type as string
      if (type === 'config.line') {
        deployLines.value.push(String(event.data.line ?? ''))
        void nextTick(() => {
          if (deployBox.value) deployBox.value.scrollTop = deployBox.value.scrollHeight
        })
      }
      if (type === 'config.finished') {
        deployStatus.value = (event.data.status as string) === 'success' ? 'success' : 'failed'
        void queryClient.invalidateQueries({ queryKey: ['configs'] })
        return false
      }
    })
  } catch (e) {
    deployStatus.value = 'failed'
    deployLines.value.push(e instanceof Error ? e.message : t('configs.deployFailedMsg'))
  }
}

function fmt(value: string | null) {
  if (!value) return '—'
  return formatDateTime(value)
}

function statusType(status?: string) {
  if (status === 'success') return 'success'
  if (status === 'failed') return 'danger'
  if (status === 'running') return 'primary'
  return 'info'
}

function statusText(status?: string) {
  if (!status) return t('configs.statusUndeployed')
  if (status === 'success') return t('configs.statusSuccess')
  if (status === 'failed') return t('configs.statusFailed')
  if (status === 'running') return t('configs.statusDeploying')
  if (status === 'queued') return t('configs.statusQueued')
  return status
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('configs.title') }}</h1>
        <p class="page-desc">
          {{ t('configs.desc') }}
          <el-tag v-if="isMock" type="warning" size="small" effect="light" class="src-tag">{{ t('configs.mockTag') }}</el-tag>
        </p>
      </div>
      <div class="page-actions">
        <el-input v-model="keyword" :placeholder="t('configs.searchPlaceholder')" clearable style="width: 200px">
          <template #prefix><el-icon><Search /></el-icon></template>
        </el-input>
        <el-select v-model="envFilter" :placeholder="t('configs.allEnv')" clearable style="width: 120px">
          <el-option v-for="e in envOptions" :key="e" :label="e" :value="e" />
        </el-select>
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate">
          <el-icon><Plus /></el-icon>
          <span>{{ t('configs.newConfig') }}</span>
        </el-button>
      </div>
    </div>

    <el-alert
      v-if="isMock"
      type="warning"
      :closable="false"
      show-icon
      :title="t('configs.mockTitle')"
      class="mock-alert"
      :description="t('configs.mockDesc')"
    />

    <div class="panel" v-loading="isLoading">
      <el-table :data="data?.items ?? []" row-key="id">
        <el-table-column :label="t('configs.colConfig')" min-width="190">
          <template #default="{ row }">
            <div class="cell-main mono">{{ row.name }}</div>
            <div class="cell-sub">{{ row.serviceName }} · {{ row.serviceKey }}</div>
          </template>
        </el-table-column>

        <el-table-column prop="env" :label="t('configs.colEnv')" width="90">
          <template #default="{ row }"><el-tag size="small" effect="plain">{{ row.env }}</el-tag></template>
        </el-table-column>

        <el-table-column prop="format" :label="t('configs.colFormat')" width="80">
          <template #default="{ row }"><span class="tiny mono">{{ row.format }}</span></template>
        </el-table-column>

        <el-table-column :label="t('configs.colVersion')" width="110">
          <template #default="{ row }">
            <span class="mono">v{{ row.version }}</span>
            <div class="cell-sub">{{ t('configs.lines', { n: row.lineCount }) }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('configs.colSecrets')" width="110">
          <template #default="{ row }">
            <el-tag v-if="row.hasSecrets" size="small" type="warning" effect="plain">{{ t('configs.hasSecrets') }}</el-tag>
            <span v-else class="tiny muted">—</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('configs.colLastDeploy')" width="150">
          <template #default="{ row }">
            <template v-if="row.lastDeployment">
              <el-tag :type="statusType(row.lastDeployment.status)" size="small" effect="light">
                {{ statusText(row.lastDeployment.status) }}
              </el-tag>
              <div class="cell-sub">{{ row.lastDeployment.operatorName }}</div>
            </template>
            <span v-else class="tiny muted">{{ t('configs.notDeployed') }}</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('configs.colUpdatedAt')" width="150">
          <template #default="{ row }">
            <div class="tiny muted">{{ fmt(row.updatedAt) }}</div>
            <div class="cell-sub">{{ row.updatedBy }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('configs.colActions')" width="170" fixed="right">
          <template #default="{ row }">
            <el-button size="small" text type="primary" @click="openEditor(row)">{{ t('configs.viewEdit') }}</el-button>
            <el-button v-if="auth.canWrite" size="small" text type="primary" @click="deploy(row)">{{ t('configs.deploy') }}</el-button>
          </template>
        </el-table-column>

        <template #empty><div class="empty">{{ t('configs.empty') }}</div></template>
      </el-table>
    </div>

    <!-- 编辑器 -->
    <el-drawer v-model="drawer" size="600px" :title="detail ? `${detail.name} · v${detail.version}` : t('configs.configDetail')">
      <div v-loading="loadingDetail" class="editor">
        <div v-if="detail" class="editor-meta">
          <el-tag size="small" effect="plain">{{ detail.serviceName }}</el-tag>
          <el-tag size="small" effect="plain">{{ detail.env }}</el-tag>
          <el-tag size="small" effect="plain">{{ detail.format }}</el-tag>
          <el-tag v-if="detail.hasSecrets" size="small" type="warning" effect="plain">{{ t('configs.hasSecretField') }}</el-tag>
          <span class="tiny muted">{{ t('configs.lastModified') }} {{ fmt(detail.updatedAt) }} · {{ detail.updatedBy }}</span>
        </div>

        <el-input
          v-model="content"
          type="textarea"
          :rows="22"
          class="code"
          spellcheck="false"
          :disabled="!auth.canWrite"
          :placeholder="t('configs.editorPlaceholder')"
        />

        <div class="editor-foot">
          <span class="tiny muted">{{ t('configs.editorHint') }}</span>
          <el-button v-if="auth.canWrite" type="primary" :loading="saving" @click="save">{{ t('configs.saveAsVersion') }}</el-button>
        </div>

        <el-divider content-position="left"><span class="tiny">{{ t('configs.deployHistory') }}</span></el-divider>
        <div v-if="detail?.deployments.length === 0" class="empty">{{ t('configs.noDeployHistory') }}</div>
        <div v-for="item in detail?.deployments ?? []" :key="item.id" class="history-item">
          <el-tag :type="statusType(item.status)" size="small" effect="light">{{ statusText(item.status) }}</el-tag>
          <span class="tiny muted">{{ item.operatorName }} · {{ fmt(item.createdAt) }}</span>
        </div>
      </div>
    </el-drawer>

    <!-- 新建 -->
    <el-dialog v-model="createVisible" :title="t('configs.newConfigTitle')" width="560px" destroy-on-close>
      <el-form label-position="top">
        <el-form-item :label="t('configs.service')">
          <el-select v-model="form.serviceId" filterable style="width: 100%">
            <el-option v-for="svc in services?.items ?? []" :key="svc.id" :label="`${svc.name}（${svc.key}）`" :value="svc.id" />
          </el-select>
        </el-form-item>

        <div class="form-grid">
          <el-form-item :label="t('configs.env')">
            <el-select v-model="form.env" filterable allow-create default-first-option style="width: 100%">
              <el-option v-for="env in availableEnvs" :key="env" :label="env" :value="env" />
            </el-select>
          </el-form-item>
          <el-form-item :label="t('configs.format')">
            <el-select v-model="form.format" style="width: 100%">
              <el-option label="yaml" value="yaml" />
              <el-option label="env" value="env" />
              <el-option label="ini" value="ini" />
              <el-option label="json" value="json" />
            </el-select>
          </el-form-item>
        </div>

        <el-form-item :label="t('configs.name')">
          <el-input v-model="form.name" placeholder="application.yaml" class="mono" />
        </el-form-item>

        <el-form-item :label="t('configs.content')">
          <el-input v-model="form.content" type="textarea" :rows="8" class="code" spellcheck="false" />
        </el-form-item>
      </el-form>

      <template #footer>
        <el-button @click="createVisible = false">{{ t('configs.cancel') }}</el-button>
        <el-button type="primary" :loading="creating" @click="create">{{ t('configs.create') }}</el-button>
      </template>
    </el-dialog>

    <!-- 下发日志 -->
    <el-dialog v-model="deployVisible" width="760px" :title="t('configs.deployTitle', { name: deployConfigName })" destroy-on-close>
      <el-alert
        v-if="isMock"
        type="warning"
        :closable="false"
        show-icon
        :title="t('configs.mockDeployTitle')"
        class="deploy-alert"
        :description="t('configs.mockDeployDesc')"
      />
      <div class="deploy-head">
        <el-tag :type="statusType(deployStatus)" effect="light">
          {{ deployStatus === 'running' ? t('configs.deployingStatus') : deployStatus === 'success' ? t('configs.deploySuccess') : t('configs.deployFailed') }}
        </el-tag>
        <span class="tiny muted">{{ t('configs.outputLines', { n: deployLines.length }) }}</span>
      </div>
      <div ref="deployBox" class="log-view">
        <span v-for="(line, index) in deployLines" :key="index" class="log-line">{{ line }}</span>
      </div>
      <template #footer>
        <el-button @click="deployVisible = false">{{ t('configs.close') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.cell-main {
  font-weight: 550;
}

.cell-sub {
  color: var(--ink-3);
  font-size: 12px;
}

.editor-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin-bottom: 12px;
}

.code :deep(textarea) {
  font-family: ui-monospace, 'SFMono-Regular', Menlo, Consolas, monospace;
  font-size: 12.5px;
  line-height: 1.65;
}

.editor-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-top: 14px;
}

.history-item {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 5px 0;
}

.form-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 0 14px;
}

.deploy-head {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-bottom: 10px;
}

.src-tag {
  margin-left: 8px;
  vertical-align: middle;
}

.mock-alert {
  margin-bottom: 14px;
}

.deploy-alert {
  margin-bottom: 12px;
}
</style>

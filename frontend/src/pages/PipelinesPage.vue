<script setup lang="ts">
/**
 * 流水线列表页。
 *
 * 定位：第二阶段 DAG 引擎的「操作入口」而非可视化编辑器。
 * 列表能新建 / 编辑定义 / 立即运行 / 停用 / 删除，运行后留在列表，执行状态见列表徽标，
 * 点击执行记录再进入详情页看步骤与实时日志。
 *
 * 三个刻意的取舍：
 *   1. 运行按钮直接跑「最新版本 + 默认变量」，要改变量去执行详情页的重跑入口；
 *   2. 停用是软开关：停用后不能再运行，历史执行与版本都保留；
 *   3. 删除只在管理员菜单出现，并且要求输入名称确认——它连历史执行一起删。
 */
import { computed, reactive, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Pipeline, PipelineDefinition, PipelineImportInput, PipelinePlugin, Service } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import PipelineStatusTag from '@/components/pipeline/PipelineStatusTag.vue'
import PipelineDefinitionTabs from '@/components/pipeline/PipelineDefinitionTabs.vue'
import { formatDateTime } from '@/lib/format'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const router = useRouter()
const auth = useAuthStore()
const queryClient = useQueryClient()

// ── 列表 ────────────────────────────────────────────────────

const keyword = ref('')

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['pipelines'],
  queryFn: () => request<{ items: Pipeline[] }>('/api/pipelines'),
})

const items = computed(() => {
  const all = data.value?.items ?? []
  const kw = keyword.value.trim().toLowerCase()
  if (!kw) return all
  return all.filter(
    (item) =>
      item.name.toLowerCase().includes(kw) ||
      item.description.toLowerCase().includes(kw),
  )
})

/** 插件清单只有编辑器需要，但一次拉取很小，进页面就取，避免打开弹窗再等。 */
const { data: pluginData } = useQuery({
  queryKey: ['pipeline-plugins'],
  queryFn: () => request<{ items: PipelinePlugin[] }>('/api/pipelines/plugins'),
  staleTime: 5 * 60_000,
})

const plugins = computed(() => pluginData.value?.items ?? [])

/** 「最近一次执行」直接从执行列表里取，列表页就不用再为每条流水线单开一次请求。 */
const { data: executionData } = useQuery({
  queryKey: ['pipeline-executions', 'recent'],
  queryFn: () => request<{ items: import('@/lib/types').PipelineExecutionSummary[] }>(
    '/api/pipeline-executions?limit=30',
  ),
  refetchInterval: 8_000,
})

const lastRun = computed<Record<string, import('@/lib/types').PipelineExecutionSummary>>(() => {
  const map: Record<string, import('@/lib/types').PipelineExecutionSummary> = {}
  // 后端按 created_at 倒序返回，第一次见到的就是最近一次。
  for (const ex of executionData.value?.items ?? []) {
    if (!map[ex.pipelineId]) map[ex.pipelineId] = ex
  }
  return map
})

const runningCount = computed(() =>
  (executionData.value?.items ?? []).filter((ex) =>
    ['queued', 'running', 'waiting_approval'].includes(ex.status),
  ).length,
)

// ── 新建 / 编辑定义 ──────────────────────────────────────────

const editorVisible = ref(false)
const saving = ref(false)
const editorRef = ref<InstanceType<typeof PipelineDefinitionTabs> | null>(null)
const editingId = ref<string | undefined>(undefined)
const editingSourceGit = ref(false)

const form = reactive({
  name: '',
  description: '',
  enabled: true,
  note: '',
  definition: { version: 0, stages: [] } as PipelineDefinition,
  yaml: '',
})

function resetForm() {
  form.name = ''
  form.description = ''
  form.enabled = true
  form.note = ''
  form.definition = { version: 0, stages: [] }
  form.yaml = ''
}

function openCreate() {
  editingId.value = undefined
  editingSourceGit.value = false
  resetForm()
  editorVisible.value = true
}

async function openEdit(pipeline: Pipeline) {
  editingId.value = pipeline.id
  try {
    const detail = await request<{ pipeline: import('@/lib/types').PipelineDetail }>(
      `/api/pipelines/${pipeline.id}`,
    )
    const p = detail.pipeline
    form.name = p.name
    form.description = p.description
    form.enabled = p.enabled
    form.note = ''
    form.definition = p.definition
    form.yaml = p.yaml ?? ''
    editingSourceGit.value = p.sourceType === 'git'
    editorVisible.value = true
  } catch (e) {
    toastError(e, t('pipelines.loadFailed'))
  }
}

/** YAML 里带了 name/description 时，自动补全还没填的头信息。 */
function onParsed(meta: { name: string; description: string }) {
  if (!form.name.trim() && meta.name) form.name = meta.name
  if (!form.description.trim() && meta.description) form.description = meta.description
}

async function submit() {
  const ok = await editorRef.value?.validate()
  if (!ok) {
    ElMessage.warning(t('pipelines.fixDefinitionFirst'))
    return
  }
  // YAML Tab 提交原文（后端按 YAML 解析并保留排版）；可视化 Tab 提交定义。
  const payload = editorRef.value?.payload() ?? {}
  if (!payload.yaml && !payload.definition) return

  saving.value = true
  try {
    const body = {
      name: form.name,
      description: form.description,
      enabled: form.enabled,
      note: form.note,
      ...payload,
    }
    if (editingId.value) {
      await request(`/api/pipelines/${editingId.value}`, { method: 'PUT', body })
      ElMessage.success(t('pipelines.updateSuccess'))
    } else {
      await request('/api/pipelines', { method: 'POST', body })
      ElMessage.success(t('pipelines.createSuccess'))
    }
    editorVisible.value = false
    void queryClient.invalidateQueries({ queryKey: ['pipelines'] })
  } catch (e) {
    toastError(e, t('pipelines.saveFailed'))
  } finally {
    saving.value = false
  }
}

// ── 从 Git 仓库导入 ──────────────────────────────────────────

const importVisible = ref(false)
const importing = ref(false)
const importForm = reactive({
  serviceId: '',
  branch: '',
  path: '.ops-pipeline.yaml',
  name: '',
  description: '',
  note: '',
})

const { data: serviceData } = useQuery({
  queryKey: ['services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
  enabled: importVisible,
})
const services = computed(() => serviceData.value?.items ?? [])

function openImport() {
  importForm.serviceId = ''
  importForm.branch = ''
  importForm.path = '.ops-pipeline.yaml'
  importForm.name = ''
  importForm.description = ''
  importForm.note = ''
  importVisible.value = true
}

/** 选中服务后把默认分支带出来，减少手填错误。 */
function onImportServiceChange(id: string) {
  const svc = services.value.find((item) => item.id === id)
  importForm.branch = svc?.defaultBranch || ''
}

async function submitImport() {
  if (!importForm.serviceId) {
    ElMessage.warning(t('pipelines.importServicePlaceholder'))
    return
  }
  importing.value = true
  try {
    const body: PipelineImportInput = {
      serviceId: importForm.serviceId,
      branch: importForm.branch.trim() || undefined,
      path: importForm.path.trim() || undefined,
      name: importForm.name.trim() || undefined,
      description: importForm.description.trim() || undefined,
      note: importForm.note.trim() || undefined,
    }
    const res = await request<{ pipeline: import('@/lib/types').PipelineDetail }>('/api/pipelines/import', {
      method: 'POST',
      body,
    })
    ElMessage.success(t('pipelines.importSuccess'))
    importVisible.value = false
    void queryClient.invalidateQueries({ queryKey: ['pipelines'] })
    void router.push(`/pipelines/${res.pipeline.id}`)
  } catch (e) {
    toastError(e, t('pipelines.importFailed'))
  } finally {
    importing.value = false
  }
}

// ── 运行 / 停用 / 删除 ──────────────────────────────────────

const running = ref<string | null>(null)

async function run(pipeline: Pipeline) {
  if (!pipeline.enabled) {
    ElMessage.warning(t('pipelines.disabledCannotRun'))
    return
  }
  running.value = pipeline.id
  try {
    await request(`/api/pipelines/${pipeline.id}/executions`, {
      method: 'POST',
      body: {},
    })
    ElMessage.success(t('pipelines.runStarted'))
    void queryClient.invalidateQueries({ queryKey: ['pipeline-executions'] })
  } catch (e) {
    toastError(e, t('pipelines.runFailed'))
  } finally {
    running.value = null
  }
}

async function toggleEnabled(pipeline: Pipeline) {
  try {
    const detail = await request<{ pipeline: import('@/lib/types').PipelineDetail }>(
      `/api/pipelines/${pipeline.id}`,
    )
    await request(`/api/pipelines/${pipeline.id}`, {
      method: 'PUT',
      body: {
        name: detail.pipeline.name,
        description: detail.pipeline.description,
        enabled: !pipeline.enabled,
        note: t('pipelines.toggleNote'),
        definition: detail.pipeline.definition,
      },
    })
    ElMessage.success(pipeline.enabled ? t('pipelines.disabled') : t('pipelines.enabled'))
    void queryClient.invalidateQueries({ queryKey: ['pipelines'] })
  } catch (e) {
    toastError(e, t('pipelines.saveFailed'))
  }
}

async function remove(pipeline: Pipeline) {
  try {
    await ElMessageBox.confirm(
      t('pipelines.deleteConfirm', { name: pipeline.name }),
      t('pipelines.deleteTitle'),
      {
        type: 'warning',
        confirmButtonText: t('common.delete'),
        cancelButtonText: t('common.cancel'),
        confirmButtonClass: 'el-button--danger',
      },
    )
  } catch {
    return
  }
  try {
    await request(`/api/pipelines/${pipeline.id}`, { method: 'DELETE' })
    ElMessage.success(t('pipelines.deleteSuccess'))
    void queryClient.invalidateQueries({ queryKey: ['pipelines'] })
  } catch (e) {
    toastError(e, t('pipelines.deleteFailed'))
  }
}

/** 双击行进入详情：详情页看定义、版本、变量与历史执行。 */
function openDetail(row: Pipeline) {
  void router.push(`/pipelines/${row.id}`)
}

function fmt(value: string) {
  return value ? formatDateTime(value) : '—'
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('pipelines.title') }}</h1>
        <p class="page-desc">
          {{ t('pipelines.desc') }}
          <el-tag v-if="runningCount" type="primary" size="small" effect="light" class="badge">
            {{ t('pipelines.activeBadge', { n: runningCount }) }}
          </el-tag>
        </p>
      </div>
      <div class="page-actions">
        <el-input
          v-model="keyword"
          size="small"
          clearable
          :placeholder="t('pipelines.searchPlaceholder')"
          class="search"
        >
          <template #prefix><el-icon><Search /></el-icon></template>
        </el-input>
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
        <el-button v-if="auth.canWrite" @click="openImport">
          <el-icon><Download /></el-icon>{{ t('pipelines.importFromGit') }}
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate">
          <el-icon><Plus /></el-icon>{{ t('pipelines.create') }}
        </el-button>
      </div>
    </div>

    <div class="panel" v-loading="isLoading">
      <el-table :data="items" row-key="id" @row-dblclick="openDetail">
        <el-table-column :label="t('pipelines.colName')" min-width="220">
          <template #default="{ row }">
            <div class="cell-main">
              {{ row.name }}
              <el-tag v-if="row.sourceType === 'git'" size="small" type="success" effect="plain" class="ml">
                {{ t('pipelines.sourceTag') }}
              </el-tag>
              <el-tag v-if="!row.enabled" size="small" type="info" effect="plain" class="ml">
                {{ t('common.disabled') }}
              </el-tag>
            </div>
            <div class="cell-sub">{{ row.description || t('pipelines.noDescription') }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('pipelines.colVersion')" width="100">
          <template #default="{ row }">
            <span class="mono">v{{ row.latestVersion }}</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('pipelines.colLastRun')" min-width="200">
          <template #default="{ row }">
            <template v-if="lastRun[row.id]">
              <div class="cell-main">
                <PipelineStatusTag :status="lastRun[row.id].status" />
                <span class="mono ml tiny">v{{ lastRun[row.id].version }}</span>
              </div>
              <div class="cell-sub">
                {{ fmt(lastRun[row.id].createdAt) }} · {{ lastRun[row.id].actor || t('pipelines.systemActor') }}
              </div>
            </template>
            <span v-else class="tiny muted">{{ t('pipelines.neverRun') }}</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('pipelines.colUpdated')" width="170">
          <template #default="{ row }">{{ fmt(row.updatedAt) }}</template>
        </el-table-column>

        <el-table-column :label="t('common.actions')" width="230" fixed="right">
          <template #default="{ row }">
            <el-button size="small" text type="primary" @click="router.push(`/pipelines/${row.id}`)">
              {{ t('common.view') }}
            </el-button>
            <el-button
              v-if="auth.canWrite"
              size="small"
              text
              type="primary"
              :loading="running === row.id"
              @click="run(row)"
            >
              {{ t('pipelines.run') }}
            </el-button>
            <el-button v-if="auth.canWrite" size="small" text @click="openEdit(row)">
              {{ t('common.edit') }}
            </el-button>
            <el-dropdown v-if="auth.canWrite" trigger="click" class="more">
              <el-button size="small" text>
                <el-icon><MoreFilled /></el-icon>
              </el-button>
              <template #dropdown>
                <el-dropdown-menu>
                  <el-dropdown-item @click="toggleEnabled(row)">
                    {{ row.enabled ? t('pipelines.disable') : t('pipelines.enable') }}
                  </el-dropdown-item>
                  <el-dropdown-item v-if="auth.isAdmin" divided @click="remove(row)">
                    <span class="danger-text">{{ t('common.delete') }}</span>
                  </el-dropdown-item>
                </el-dropdown-menu>
              </template>
            </el-dropdown>
          </template>
        </el-table-column>

        <template #empty>
          <div class="empty">
            {{ keyword ? t('pipelines.emptySearch') : t('pipelines.empty') }}
          </div>
        </template>
      </el-table>
    </div>

    <el-dialog
      v-model="editorVisible"
      :title="editingId ? t('pipelines.editTitle') : t('pipelines.createTitle')"
      width="1000px"
      top="6vh"
      destroy-on-close
      class="pipeline-dialog"
    >
      <div class="dialog-head">
        <el-input v-model="form.name" :placeholder="t('pipelines.namePlaceholder')" class="name-input" />
        <el-input v-model="form.description" :placeholder="t('pipelines.descPlaceholder')" class="desc-input" />
        <el-switch v-model="form.enabled" :active-text="t('common.enabled')" :inactive-text="t('common.disabled')" />
      </div>

      <div class="dialog-tip">
        {{ t('pipelines.definitionTip') }}
        <span v-if="plugins.length === 0" class="danger-text">{{ t('pipelines.noPluginWarning') }}</span>
      </div>
      <div v-if="editingSourceGit" class="dialog-tip warn">{{ t('pipelines.sourceManualTip') }}</div>

      <PipelineDefinitionTabs
        ref="editorRef"
        v-model:definition="form.definition"
        v-model:yaml="form.yaml"
        :plugins="plugins"
        @parsed="onParsed"
      />

      <div class="note-row">
        <span class="tiny muted">{{ t('pipelines.noteLabel') }}</span>
        <el-input v-model="form.note" size="small" :placeholder="t('pipelines.notePlaceholder')" />
      </div>

      <template #footer>
        <el-button @click="editorVisible = false">{{ t('common.cancel') }}</el-button>
        <el-button type="primary" :loading="saving" @click="submit">{{ t('common.save') }}</el-button>
      </template>
    </el-dialog>

    <!-- 从仓库导入 -->
    <el-dialog v-model="importVisible" :title="t('pipelines.importTitle')" width="640px" destroy-on-close>
      <div class="dialog-tip">{{ t('pipelines.importTip') }}</div>
      <el-form label-position="top" class="import-form">
        <el-form-item :label="t('pipelines.importService')">
          <el-select
            v-model="importForm.serviceId"
            filterable
            :placeholder="t('pipelines.importServicePlaceholder')"
            class="full"
            @change="onImportServiceChange"
          >
            <el-option v-for="svc in services" :key="svc.id" :label="svc.name" :value="svc.id">
              <span>{{ svc.name }}</span>
              <span class="tiny muted ml">{{ svc.repoUrl }}</span>
            </el-option>
          </el-select>
          <div v-if="!services.length" class="tiny muted">{{ t('pipelines.importNoServices') }}</div>
        </el-form-item>
        <div class="form-grid">
          <el-form-item :label="t('pipelines.importBranch')">
            <el-input v-model="importForm.branch" :placeholder="t('pipelines.importBranchPlaceholder')" />
          </el-form-item>
          <el-form-item :label="t('pipelines.importPath')">
            <el-input v-model="importForm.path" class="mono" :placeholder="t('pipelines.importPathPlaceholder')" />
          </el-form-item>
        </div>
        <el-form-item :label="t('pipelines.importName')">
          <el-input v-model="importForm.name" :placeholder="t('pipelines.importNamePlaceholder')" />
        </el-form-item>
        <el-form-item :label="t('common.description')">
          <el-input v-model="importForm.description" :placeholder="t('pipelines.importDescPlaceholder')" />
        </el-form-item>
        <el-form-item :label="t('pipelines.importNote')">
          <el-input v-model="importForm.note" :placeholder="t('pipelines.notePlaceholder')" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="importVisible = false">{{ t('common.cancel') }}</el-button>
        <el-button type="primary" :loading="importing" @click="submitImport">{{ t('pipelines.importSubmit') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.page-actions {
  display: flex;
  align-items: center;
  gap: 8px;
}

.search {
  width: 220px;
}

.badge {
  margin-left: 6px;
}

.ml {
  margin-left: 6px;
}

.cell-main {
  font-weight: 550;
  line-height: 1.5;
}

.cell-sub {
  font-size: 12px;
  color: var(--ink-3);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.more {
  vertical-align: middle;
}

.danger-text {
  color: var(--danger);
}

.dialog-head {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.name-input {
  width: 260px;
}

.desc-input {
  flex: 1;
  min-width: 260px;
}

.dialog-tip {
  margin: 8px 0 12px;
  font-size: 12px;
  color: var(--ink-3);
}

.dialog-tip.warn {
  color: var(--warning, #b88230);
}

.import-form {
  margin-top: 4px;
}

.import-form .full {
  width: 100%;
}

.form-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px;
}

.import-form :deep(.el-form-item) {
  margin-bottom: 12px;
}

.note-row {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 12px;
}

.note-row .el-input {
  flex: 1;
}

.pipeline-dialog :deep(.el-dialog__body) {
  max-height: 70vh;
  overflow: auto;
}
</style>

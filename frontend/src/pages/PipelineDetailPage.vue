<script setup lang="ts">
import GitLabTrigger from '@/components/pipeline/GitLabTrigger.vue'
/**
 * 流水线详情页：定义、版本、变量、历史执行。
 *
 * 为什么把它和「执行详情」拆成两页：
 * 定义是长期资产（改一次多一个版本），执行是一次性事实（跑一次多一条记录）。
 * 混在一页会让「我今天改了配置」和「昨天那次为什么失败」互相挤占版面。
 */
import { computed, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type {
  PipelineDefinition,
  PipelineDetail,
  PipelineExecutionSummary,
  PipelinePlugin,
  Service,
} from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import PipelineStatusTag from '@/components/pipeline/PipelineStatusTag.vue'
import PipelineDefinitionTabs from '@/components/pipeline/PipelineDefinitionTabs.vue'
import PipelineStages from '@/components/PipelineStages.vue'
import { formatDateTime } from '@/lib/format'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const queryClient = useQueryClient()

const pipelineId = computed(() => route.params.id as string)

const { data, isLoading, refetch } = useQuery({
  queryKey: ['pipeline', pipelineId],
  queryFn: () =>
    request<{ pipeline: PipelineDetail }>(`/api/pipelines/${pipelineId.value}`).then((r) => r.pipeline),
})

const detail = computed(() => data.value ?? null)

const { data: pluginData } = useQuery({
  queryKey: ['pipeline-plugins'],
  queryFn: () => request<{ items: PipelinePlugin[] }>('/api/pipelines/plugins'),
  staleTime: 5 * 60_000,
})
const plugins = computed(() => pluginData.value?.items ?? [])

/** 仓库绑定信息里需要显示服务名，服务清单与其它页面共用同一份缓存。 */
const { data: serviceData } = useQuery({
  queryKey: ['services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
  staleTime: 60_000,
})
function serviceName(id?: string) {
  if (!id) return '—'
  return serviceData.value?.items.find((item) => item.id === id)?.name || id
}

const sourceGit = computed(() => detail.value?.sourceType === 'git')
const webhookURL = computed(() => {
  const path = detail.value?.webhookPath
  if (!path) return ''
  return `${window.location.origin}${path}`
})
const shortCommit = computed(() => (detail.value?.sourceCommit || '').slice(0, 8))

const { data: execData, isLoading: execLoading } = useQuery({
  queryKey: ['pipeline-executions', pipelineId],
  queryFn: () =>
    request<{ items: PipelineExecutionSummary[] }>(
      `/api/pipelines/${pipelineId.value}/executions?limit=30`,
    ),
  refetchInterval: 8000,
})
const executions = computed(() => execData.value?.items ?? [])

const hasActive = computed(() =>
  executions.value.some((ex) => ['queued', 'running', 'waiting_approval'].includes(ex.status)),
)

// ── 定义视图 ────────────────────────────────────────────────

const activeTab = ref<'definition' | 'versions' | 'variables'>('definition')

/** 按阶段把步骤排成时间线形状，只取名字与状态占位（定义里没有执行状态）。 */
const definitionStages = computed(() =>
  (detail.value?.definition.stages ?? []).map((stage) => ({
    name: stage.name || stage.key,
    status: 'pending',
  })),
)

const stepTable = computed(() => {
  const out: {
    stageKey: string
    stageName: string
    key: string
    name: string
    plugin: string
    needs: string
    condition: string
    retries: number
    timeoutSec: number
    approval: boolean
    continueOnError: boolean
  }[] = []
  for (const stage of detail.value?.definition.stages ?? []) {
    for (const step of stage.steps) {
      out.push({
        stageKey: stage.key,
        stageName: stage.name,
        key: step.key,
        name: step.name,
        plugin: step.plugin ?? '',
        needs: (step.needs ?? []).join(', '),
        condition: step.condition ?? '',
        retries: step.retries ?? 0,
        timeoutSec: step.timeoutSec ?? 0,
        approval: Boolean(step.approval),
        continueOnError: Boolean(step.continueOnError),
      })
    }
  }
  return out
})

// ── 编辑定义 ────────────────────────────────────────────────

const editorVisible = ref(false)
const saving = ref(false)
const editorRef = ref<InstanceType<typeof PipelineDefinitionTabs> | null>(null)

const form = reactive({
  name: '',
  description: '',
  enabled: true,
  note: '',
  definition: { version: 0, stages: [] } as PipelineDefinition,
  yaml: '',
})

function openEditor() {
  if (!detail.value) return
  form.name = detail.value.name
  form.description = detail.value.description
  form.enabled = detail.value.enabled
  form.note = ''
  form.definition = detail.value.definition
  form.yaml = detail.value.yaml ?? ''
  editorVisible.value = true
}

async function submit() {
  const ok = await editorRef.value?.validate()
  if (!ok) {
    ElMessage.warning(t('pipelines.fixDefinitionFirst'))
    return
  }
  const payload = editorRef.value?.payload() ?? {}
  if (!payload.yaml && !payload.definition) return
  saving.value = true
  try {
    await request(`/api/pipelines/${pipelineId.value}`, {
      method: 'PUT',
      body: {
        name: form.name,
        description: form.description,
        enabled: form.enabled,
        note: form.note,
        ...payload,
      },
    })
    ElMessage.success(t('pipelines.updateSuccess'))
    editorVisible.value = false
    void queryClient.invalidateQueries({ queryKey: ['pipeline', pipelineId] })
    void queryClient.invalidateQueries({ queryKey: ['pipelines'] })
  } catch (e) {
    toastError(e, t('pipelines.saveFailed'))
  } finally {
    saving.value = false
  }
}

// ── 仓库绑定：同步 / 复制 Webhook / 查看版本 YAML ─────────────

const syncing = ref(false)

async function syncFromGit() {
  syncing.value = true
  try {
    const res = await request<{ pipeline: PipelineDetail }>(
      `/api/pipelines/${pipelineId.value}/sync`,
      { method: 'POST', body: {} },
    )
    const prev = detail.value?.latestVersion ?? 0
    const next = res.pipeline.latestVersion
    if (next > prev) ElMessage.success(t('pipelines.syncSuccess', { n: next }))
    else ElMessage.success(t('pipelines.syncNoChange'))
    void queryClient.invalidateQueries({ queryKey: ['pipeline', pipelineId] })
    void queryClient.invalidateQueries({ queryKey: ['pipelines'] })
  } catch (e) {
    toastError(e, t('pipelines.syncFailed'))
  } finally {
    syncing.value = false
  }
}

async function copyText(value?: string) {
  if (!value) return
  try {
    await navigator.clipboard.writeText(value)
    ElMessage.success(t('pipelines.copied'))
  } catch {
    ElMessage.warning(t('pipelines.copyFailed'))
  }
}

const yamlVisible = ref(false)
const yamlLoading = ref(false)
const yamlVersion = ref(0)
const yamlContent = ref('')

async function openVersionYAML(version: number) {
  yamlVersion.value = version
  yamlContent.value = ''
  yamlVisible.value = true
  yamlLoading.value = true
  try {
    const res = await request<{ yaml: string }>(
      `/api/pipelines/${pipelineId.value}/versions/${version}/yaml`,
    )
    yamlContent.value = res.yaml ?? ''
  } catch (e) {
    toastError(e, t('pipelines.yamlLoadFailed'))
    yamlVisible.value = false
  } finally {
    yamlLoading.value = false
  }
}

// ── 变量 ────────────────────────────────────────────────────

const varVisible = ref(false)
const varSaving = ref(false)
const varRows = ref<{ key: string; value: string; secret: boolean; hasValue: boolean }[]>([])

function openVariables() {
  varRows.value = (detail.value?.variables ?? []).map((v) => ({
    key: v.key,
    // 接口只返回掩码，这里留空；用户填了新值才会覆盖。
    value: '',
    secret: v.secret,
    hasValue: Boolean(v.hasValue),
  }))
  varVisible.value = true
}

function addVarRow() {
  varRows.value.push({ key: '', value: '', secret: false, hasValue: false })
}

function removeVarRow(index: number) {
  varRows.value.splice(index, 1)
}

async function saveVariables() {
  varSaving.value = true
  try {
    const items = varRows.value
      .filter((row) => row.key.trim())
      .map((row) => ({
        key: row.key.trim(),
        value: row.value,
        secret: row.secret,
      }))
    await request(`/api/pipelines/${pipelineId.value}/variables`, { method: 'PUT', body: { items } })
    ElMessage.success(t('pipelines.variablesSaved'))
    varVisible.value = false
    void queryClient.invalidateQueries({ queryKey: ['pipeline', pipelineId] })
  } catch (e) {
    toastError(e, t('pipelines.variablesFailed'))
  } finally {
    varSaving.value = false
  }
}

// ── 运行 / 停用 / 删除 ──────────────────────────────────────

const running = ref(false)

async function run() {
  if (!detail.value?.enabled) {
    ElMessage.warning(t('pipelines.disabledCannotRun'))
    return
  }
  running.value = true
  try {
    const res = await request<{ execution: { id: string } }>(
      `/api/pipelines/${pipelineId.value}/executions`,
      { method: 'POST', body: {} },
    )
    ElMessage.success(t('pipelines.runStarted'))
    void router.push(`/pipeline-executions/${res.execution.id}`)
  } catch (e) {
    toastError(e, t('pipelines.runFailed'))
  } finally {
    running.value = false
  }
}

async function toggleEnabled() {
  if (!detail.value) return
  try {
    await request(`/api/pipelines/${pipelineId.value}`, {
      method: 'PUT',
      body: {
        name: detail.value.name,
        description: detail.value.description,
        enabled: !detail.value.enabled,
        note: t('pipelines.toggleNote'),
        // 优先提交保存的 YAML 原文，避免启停时把原来的 YAML 排版/注释重写掉。
        ...(detail.value.yaml ? { yaml: detail.value.yaml } : { definition: detail.value.definition }),
      },
    })
    ElMessage.success(detail.value.enabled ? t('pipelines.disabled') : t('pipelines.enabled'))
    void refetch()
  } catch (e) {
    toastError(e, t('pipelines.saveFailed'))
  }
}

async function remove() {
  if (!detail.value) return
  try {
    await ElMessageBox.confirm(
      t('pipelines.deleteConfirm', { name: detail.value.name }),
      t('pipelines.deleteTitle'),
      { type: 'warning', confirmButtonText: t('common.delete'), cancelButtonText: t('common.cancel') },
    )
  } catch {
    return
  }
  try {
    await request(`/api/pipelines/${pipelineId.value}`, { method: 'DELETE' })
    ElMessage.success(t('pipelines.deleteSuccess'))
    void router.push('/pipelines')
  } catch (e) {
    toastError(e, t('pipelines.deleteFailed'))
  }
}

function fmt(value: string) {
  return value ? formatDateTime(value) : '—'
}
</script>

<template>
  <div class="page" v-loading="isLoading">
    <div class="page-head">
      <div>
        <div class="crumb">
          <el-button text size="small" @click="router.push('/pipelines')">
            ← {{ t('pipelines.title') }}
          </el-button>
        </div>
        <h1 class="page-title">
          {{ detail?.name || t('pipelines.detailTitle') }}
          <el-tag v-if="detail && !detail.enabled" size="small" type="info" effect="plain" class="title-tag">
            {{ t('common.disabled') }}
          </el-tag>
          <el-tag v-if="detail" size="small" effect="plain" class="title-tag mono">
            v{{ detail.latestVersion }}
          </el-tag>
        </h1>
        <p class="page-desc">{{ detail?.description || t('pipelines.noDescription') }}</p>
      </div>
      <div class="page-actions">
        <el-button :loading="isLoading" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
        <template v-if="auth.canWrite">
          <el-button :loading="running" type="primary" @click="run">{{ t('pipelines.run') }}</el-button>
          <el-button v-if="sourceGit" :loading="syncing" @click="syncFromGit">{{ t('pipelines.syncFromGit') }}</el-button>
          <el-button @click="openEditor">{{ t('pipelines.editDefinition') }}</el-button>
          <GitLabTrigger v-if="auth.isAdmin" :id="pipelineId" />
          <el-dropdown trigger="click">
            <el-button>{{ t('common.more') }}</el-button>
            <template #dropdown>
              <el-dropdown-menu>
                <el-dropdown-item @click="openVariables">{{ t('pipelines.editVariables') }}</el-dropdown-item>
                <el-dropdown-item @click="toggleEnabled">
                  {{ detail?.enabled ? t('pipelines.disable') : t('pipelines.enable') }}
                </el-dropdown-item>
                <el-dropdown-item v-if="auth.isAdmin" divided @click="remove">
                  <span class="danger-text">{{ t('common.delete') }}</span>
                </el-dropdown-item>
              </el-dropdown-menu>
            </template>
          </el-dropdown>
        </template>
      </div>
    </div>

    <div class="panel">
      <el-tabs v-model="activeTab" class="tabs">
        <el-tab-pane :label="t('pipelines.tabDefinition')" name="definition" />
        <el-tab-pane :label="t('pipelines.tabVersions')" name="versions" />
        <el-tab-pane :label="t('pipelines.tabVariables')" name="variables" />
      </el-tabs>

      <!-- 定义 -->
      <div v-show="activeTab === 'definition'" class="tab-body">
        <!-- 仓库绑定：显示来源、同步提交与推送 Webhook -->
        <div v-if="sourceGit" class="source-card">
          <div class="source-head">
            <strong>{{ t('pipelines.sourceTitle') }}</strong>
            <el-tag size="small" type="success" effect="plain">{{ t('pipelines.sourceTag') }}</el-tag>
          </div>
          <div class="source-grid">
            <div class="source-item">
              <span class="tiny muted">{{ t('pipelines.sourceService') }}</span>
              <span>{{ serviceName(detail?.sourceServiceId) }}</span>
            </div>
            <div class="source-item">
              <span class="tiny muted">{{ t('pipelines.sourceBranchLabel') }}</span>
              <span class="mono">{{ detail?.sourceBranch || '—' }}</span>
            </div>
            <div class="source-item">
              <span class="tiny muted">{{ t('pipelines.sourcePathLabel') }}</span>
              <span class="mono">{{ detail?.sourcePath || '—' }}</span>
            </div>
            <div class="source-item">
              <span class="tiny muted">{{ t('pipelines.sourceCommitLabel') }}</span>
              <span class="mono" :title="detail?.sourceCommit">{{ shortCommit || '—' }}</span>
            </div>
          </div>
          <div class="webhook-row">
            <span class="tiny muted">{{ t('pipelines.sourceWebhookUrl') }}</span>
            <code class="mono webhook-value">{{ webhookURL || '—' }}</code>
            <el-button size="small" text type="primary" @click="copyText(webhookURL)">
              {{ t('common.copy') }}
            </el-button>
          </div>
          <div v-if="auth.canWrite" class="webhook-row">
            <span class="tiny muted">{{ t('pipelines.sourceWebhookToken') }}</span>
            <code class="mono webhook-value">{{ detail?.webhookToken || '—' }}</code>
            <el-button size="small" text type="primary" @click="copyText(detail?.webhookToken)">
              {{ t('common.copy') }}
            </el-button>
          </div>
          <div class="tiny muted source-hint">{{ t('pipelines.sourceWebhookHint') }}</div>
        </div>

        <PipelineStages v-if="definitionStages.length" :steps="definitionStages" compact class="stage-preview" />
        <el-table :data="stepTable" size="small" row-key="key" class="step-table">
          <el-table-column :label="t('pipelines.colStep')" min-width="180">
            <template #default="{ row }">
              <div class="cell-main">{{ row.name }}</div>
              <div class="cell-sub mono">{{ row.key }}</div>
            </template>
          </el-table-column>
          <el-table-column :label="t('pipelineExecution.colStage')" width="130">
            <template #default="{ row }"><span class="tiny">{{ row.stageName }}</span></template>
          </el-table-column>
          <el-table-column :label="t('pipelineExecution.colPlugin')" width="120">
            <template #default="{ row }">
              <span v-if="row.plugin" class="mono tiny">{{ row.plugin }}</span>
              <span v-else class="tiny muted">{{ t('pipelineExecution.approvalOnly') }}</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('pipelines.colNeeds')" min-width="130">
            <template #default="{ row }">
              <span v-if="row.needs" class="mono tiny">{{ row.needs }}</span>
              <span v-else class="tiny muted">—</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('pipelines.colCondition')" min-width="150">
            <template #default="{ row }">
              <span v-if="row.condition" class="mono tiny">{{ row.condition }}</span>
              <span v-else class="tiny muted">—</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('pipelines.colFlags')" width="180">
            <template #default="{ row }">
              <el-tag v-if="row.approval" size="small" type="warning" effect="plain">
                {{ t('pipelines.approvalNode') }}
              </el-tag>
              <el-tag v-if="row.retries" size="small" type="info" effect="plain" class="ml">
                {{ t('pipelines.retriesTag', { n: row.retries }) }}
              </el-tag>
              <el-tag v-if="row.timeoutSec" size="small" type="info" effect="plain" class="ml">
                {{ row.timeoutSec }}s
              </el-tag>
              <el-tag v-if="row.continueOnError" size="small" effect="plain" class="ml">
                {{ t('pipelines.continueOnError') }}
              </el-tag>
            </template>
          </el-table-column>
          <template #empty>
            <div class="empty">{{ t('pipelines.emptyDefinition') }}</div>
          </template>
        </el-table>
      </div>

      <!-- 版本 -->
      <div v-show="activeTab === 'versions'" class="tab-body">
        <el-table :data="detail?.versions ?? []" size="small" row-key="id">
          <el-table-column :label="t('pipelines.colVersion')" width="100">
            <template #default="{ row }"><span class="mono">v{{ row.version }}</span></template>
          </el-table-column>
          <el-table-column :label="t('pipelines.colNote')" min-width="220">
            <template #default="{ row }">{{ row.note || '—' }}</template>
          </el-table-column>
          <el-table-column :label="t('pipelines.colCreatedBy')" width="150" prop="createdBy" />
          <el-table-column :label="t('pipelines.colUpdated')" width="180">
            <template #default="{ row }">{{ fmt(row.createdAt) }}</template>
          </el-table-column>
          <el-table-column :label="t('pipelines.colHash')" min-width="160">
            <template #default="{ row }"><span class="mono tiny">{{ row.configHash.slice(0, 12) }}</span></template>
          </el-table-column>
          <el-table-column :label="t('common.actions')" width="110" fixed="right">
            <template #default="{ row }">
              <el-button size="small" text type="primary" @click="openVersionYAML(row.version)">
                {{ t('pipelines.viewYaml') }}
              </el-button>
            </template>
          </el-table-column>
        </el-table>
      </div>

      <!-- 变量 -->
      <div v-show="activeTab === 'variables'" class="tab-body">
        <div class="var-head">
          <span class="tiny muted">{{ t('pipelines.variableHint') }}</span>
          <el-button v-if="auth.canWrite" size="small" @click="openVariables">
            {{ t('pipelines.editVariables') }}
          </el-button>
        </div>
        <el-table :data="detail?.variables ?? []" size="small" row-key="key">
          <el-table-column :label="t('pipelines.colVarKey')" min-width="180">
            <template #default="{ row }"><span class="mono">{{ row.key }}</span></template>
          </el-table-column>
          <el-table-column :label="t('pipelines.colVarValue')" min-width="220">
            <template #default="{ row }">
              <span v-if="row.secret" class="tiny muted">•••••• {{ t('pipelines.secretMasked') }}</span>
              <span v-else class="mono tiny">{{ row.value || '—' }}</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('common.status')" width="110">
            <template #default="{ row }">
              <el-tag v-if="row.secret" size="small" type="warning" effect="plain">{{ t('pipelines.secretTag') }}</el-tag>
              <span v-else class="tiny muted">—</span>
            </template>
          </el-table-column>
          <template #empty>
            <div class="empty">{{ t('pipelines.noVariables') }}</div>
          </template>
        </el-table>
      </div>
    </div>

    <!-- 历史执行 -->
    <div class="panel exec-panel">
      <div class="panel-title">
        <span>{{ t('pipelines.executionsTitle') }}</span>
        <span class="tiny muted">
          {{ hasActive ? t('pipelines.liveRefreshing') : t('pipelines.recent30') }}
        </span>
      </div>
      <el-table :data="executions" size="small" row-key="id" v-loading="execLoading">
        <el-table-column :label="t('pipelineExecution.colStatus')" width="130">
          <template #default="{ row }"><PipelineStatusTag :status="row.status" /></template>
        </el-table-column>
        <el-table-column :label="t('pipelines.colVersion')" width="90">
          <template #default="{ row }"><span class="mono">v{{ row.version }}</span></template>
        </el-table-column>
        <el-table-column :label="t('pipelineExecution.metaTrigger')" width="110" prop="trigger" />
        <el-table-column :label="t('pipelineExecution.metaActor')" width="140" prop="actor" />
        <el-table-column :label="t('pipelines.colStarted')" width="180">
          <template #default="{ row }">{{ fmt(row.startedAt || row.createdAt) }}</template>
        </el-table-column>
        <el-table-column :label="t('pipelineExecution.colError')" min-width="200">
          <template #default="{ row }">
            <span v-if="row.error" class="tiny danger-text">{{ row.error }}</span>
            <span v-else class="tiny muted">—</span>
          </template>
        </el-table-column>
        <el-table-column :label="t('common.actions')" width="100" fixed="right">
          <template #default="{ row }">
            <el-button size="small" text type="primary" @click="router.push(`/pipeline-executions/${row.id}`)">
              {{ t('common.view') }}
            </el-button>
          </template>
        </el-table-column>
        <template #empty>
          <div class="empty">{{ t('pipelines.neverRun') }}</div>
        </template>
      </el-table>
    </div>

    <!-- 定义编辑弹窗 -->
    <el-dialog
      v-model="editorVisible"
      :title="t('pipelines.editTitle')"
      width="1000px"
      top="6vh"
      destroy-on-close
      class="pipeline-dialog"
    >
      <div class="dialog-head">
        <el-input v-model="form.name" class="name-input" :placeholder="t('pipelines.namePlaceholder')" />
        <el-input v-model="form.description" class="desc-input" :placeholder="t('pipelines.descPlaceholder')" />
        <el-switch v-model="form.enabled" :active-text="t('common.enabled')" :inactive-text="t('common.disabled')" />
      </div>
      <div class="dialog-tip">{{ t('pipelines.definitionTip') }}</div>
      <div v-if="sourceGit" class="dialog-tip warn">{{ t('pipelines.sourceManualTip') }}</div>
      <PipelineDefinitionTabs
        ref="editorRef"
        v-model:definition="form.definition"
        v-model:yaml="form.yaml"
        :plugins="plugins"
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

    <!-- 版本 YAML 弹窗 -->
    <el-dialog
      v-model="yamlVisible"
      :title="t('pipelines.yamlVersionTitle', { n: yamlVersion })"
      width="820px"
      destroy-on-close
    >
      <div v-loading="yamlLoading">
        <el-input
          v-model="yamlContent"
          type="textarea"
          :rows="20"
          readonly
          class="mono version-yaml"
          spellcheck="false"
        />
      </div>
      <template #footer>
        <el-button @click="copyText(yamlContent)">{{ t('common.copy') }}</el-button>
        <el-button type="primary" @click="yamlVisible = false">{{ t('common.close') }}</el-button>
      </template>
    </el-dialog>

    <!-- 变量弹窗 -->
    <el-dialog v-model="varVisible" :title="t('pipelines.editVariables')" width="640px" destroy-on-close>
      <div class="var-tip">{{ t('pipelines.variableTip') }}</div>
      <div class="var-rows">
        <div v-for="(row, index) in varRows" :key="index" class="var-row">
          <el-input v-model="row.key" size="small" class="mono var-key" :placeholder="t('pipelines.colVarKey')" />
          <el-input
            v-model="row.value"
            size="small"
            class="mono var-value"
            :placeholder="row.hasValue && row.secret ? t('pipelines.keepSecretHint') : t('pipelines.colVarValue')"
          />
          <el-checkbox v-model="row.secret">{{ t('pipelines.secretTag') }}</el-checkbox>
          <el-button text type="danger" size="small" @click="removeVarRow(index)">{{ t('common.delete') }}</el-button>
        </div>
        <el-button text type="primary" size="small" @click="addVarRow">+ {{ t('pipelines.addVariable') }}</el-button>
      </div>
      <template #footer>
        <el-button @click="varVisible = false">{{ t('common.cancel') }}</el-button>
        <el-button type="primary" :loading="varSaving" @click="saveVariables">{{ t('common.save') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.crumb {
  margin-bottom: 4px;
}

.crumb .el-button {
  padding: 0;
}

.title-tag {
  margin-left: 8px;
  vertical-align: middle;
}

.page-actions {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}

.tabs {
  padding: 0 18px;
}

.tab-body {
  padding: 6px 18px 18px;
}

.stage-preview {
  margin-bottom: 12px;
}

.cell-main {
  font-weight: 550;
}

.cell-sub {
  font-size: 12px;
  color: var(--ink-3);
}

.ml {
  margin-left: 6px;
}

.danger-text {
  color: var(--danger);
}

.var-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 10px;
}

.exec-panel {
  margin-top: 14px;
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
  min-width: 240px;
}

.dialog-tip,
.var-tip {
  margin: 8px 0 12px;
  font-size: 12px;
  color: var(--ink-3);
}

.dialog-tip.warn {
  color: var(--warning, #b88230);
}

.source-card {
  border: 1px solid var(--line);
  border-radius: var(--radius-sm);
  background: var(--surface-2);
  padding: 12px 14px;
  margin-bottom: 12px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.source-head {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 13px;
}

.source-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(170px, 1fr));
  gap: 8px 16px;
}

.source-item {
  display: flex;
  flex-direction: column;
  gap: 2px;
  font-size: 13px;
  min-width: 0;
}

.source-item > span:last-child {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.webhook-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.webhook-value {
  background: var(--surface);
  border: 1px solid var(--line);
  border-radius: 4px;
  padding: 2px 6px;
  font-size: 12px;
  word-break: break-all;
}

.source-hint {
  line-height: 1.6;
}

.version-yaml :deep(textarea) {
  font-size: 12.5px;
  line-height: 1.55;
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

.var-rows {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.var-row {
  display: flex;
  align-items: center;
  gap: 8px;
}

.var-key {
  width: 180px;
  flex: none;
}

.var-value {
  flex: 1;
}

.pipeline-dialog :deep(.el-dialog__body) {
  max-height: 70vh;
  overflow: auto;
}
</style>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { AiopsMcpAgent, AiopsModel, AiopsRun, Finding } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'

const { t } = useI18n()
const auth = useAuthStore()
const qc = useQueryClient()
const statusFilter = ref('unresolved')
const severityFilter = ref('')
const useLLM = ref(true)
const expanded = ref('')
const activeTab = ref<'inspect' | 'agents'>('inspect')

// ── 智能体配置 ──
const modelDialog = ref(false)
const agentDialog = ref(false)
const editingModel = ref<AiopsModel | null>(null)
const editingAgent = ref<AiopsMcpAgent | null>(null)
const modelForm = ref({ name: '', baseUrl: '', apiKey: '', model: '', timeoutMs: 20000, isDefault: false, enabled: true })
const agentForm = ref({ name: '', transport: 'sse' as 'sse' | 'http', url: '', token: '', description: '', enabled: true })

const { data: models, refetch: refetchModels } = useQuery({
  queryKey: ['aiops-models'],
  queryFn: () => request<{ items: AiopsModel[] }>('/api/aiops/models'),
})

const { data: agents, refetch: refetchAgents } = useQuery({
  queryKey: ['aiops-mcp'],
  queryFn: () => request<{ items: AiopsMcpAgent[] }>('/api/aiops/mcp'),
})

function openModelDialog(item?: AiopsModel) {
  editingModel.value = item ?? null
  if (item) {
    modelForm.value = { name: item.name, baseUrl: item.baseUrl, apiKey: '', model: item.model, timeoutMs: item.timeoutMs, isDefault: item.isDefault, enabled: item.enabled }
  } else {
    modelForm.value = { name: '', baseUrl: '', apiKey: '', model: '', timeoutMs: 20000, isDefault: false, enabled: true }
  }
  modelDialog.value = true
}

function openAgentDialog(item?: AiopsMcpAgent) {
  editingAgent.value = item ?? null
  if (item) {
    agentForm.value = { name: item.name, transport: item.transport, url: item.url, token: '', description: item.description, enabled: item.enabled }
  } else {
    agentForm.value = { name: '', transport: 'sse', url: '', token: '', description: '', enabled: true }
  }
  agentDialog.value = true
}

const saveModel = useMutation({
  mutationFn: () => {
    const body = { ...modelForm.value }
    if (editingModel.value) {
      return request(`/api/aiops/models/${editingModel.value.id}`, { method: 'PUT', body })
    }
    return request('/api/aiops/models', { method: 'POST', body })
  },
  onSuccess: () => {
    ElMessage.success(t('aiops.modelSaved'))
    modelDialog.value = false
    refetchModels()
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : t('aiops.saveFailed')),
})

const saveAgent = useMutation({
  mutationFn: () => {
    const body = { ...agentForm.value }
    if (editingAgent.value) {
      return request(`/api/aiops/mcp/${editingAgent.value.id}`, { method: 'PUT', body })
    }
    return request('/api/aiops/mcp', { method: 'POST', body })
  },
  onSuccess: () => {
    ElMessage.success(t('aiops.agentSaved'))
    agentDialog.value = false
    refetchAgents()
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : t('aiops.saveFailed')),
})

async function removeModel(item: AiopsModel) {
  await ElMessageBox.confirm(t('aiops.deleteModelConfirm', { name: item.name }), t('aiops.deleteConfirm'), { type: 'warning' })
  try {
    await request(`/api/aiops/models/${item.id}`, { method: 'DELETE' })
    ElMessage.success(t('aiops.deleted'))
    refetchModels()
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('aiops.deleteFailed'))
  }
}

async function removeAgent(item: AiopsMcpAgent) {
  await ElMessageBox.confirm(t('aiops.deleteAgentConfirm', { name: item.name }), t('aiops.deleteConfirm'), { type: 'warning' })
  try {
    await request(`/api/aiops/mcp/${item.id}`, { method: 'DELETE' })
    ElMessage.success(t('aiops.deleted'))
    refetchAgents()
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('aiops.deleteFailed'))
  }
}

async function testModel(item: AiopsModel) {
  try {
    const res = await request<{ message: string }>(`/api/aiops/models/${item.id}/test`, { method: 'POST' })
    ElMessageBox.alert(res.message, t('aiops.connectSuccess'), { type: 'success', confirmButtonText: t('aiops.gotIt') })
  } catch (e) {
    const msg = e instanceof Error ? e.message : t('aiops.connectFailed')
    ElMessageBox.alert(msg, t('aiops.connectFailed'), { type: 'error', confirmButtonText: t('aiops.gotIt') })
  }
}

async function testAgent(item: AiopsMcpAgent) {
  try {
    const res = await request<{ message: string }>(`/api/aiops/mcp/${item.id}/test`, { method: 'POST' })
    ElMessageBox.alert(res.message, t('aiops.connectSuccess'), { type: 'success', confirmButtonText: t('aiops.gotIt') })
  } catch (e) {
    const msg = e instanceof Error ? e.message : t('aiops.connectFailed')
    ElMessageBox.alert(msg, t('aiops.connectFailed'), { type: 'error', confirmButtonText: t('aiops.gotIt') })
  }
}

const { data: stats } = useQuery({
  queryKey: ['aiops-stats'],
  queryFn: () => request<{ stats: Record<string, number> }>('/api/aiops/stats'),
})

const { data: rules } = useQuery({
  queryKey: ['aiops-rules'],
  queryFn: () => request<{ rules: Record<string, number> }>('/api/aiops/rules'),
})

const { data: lastRun } = useQuery({
  queryKey: ['aiops-last-run'],
  queryFn: () => request<{ run: AiopsRun | null }>('/api/aiops/last-run'),
})

const { data: findings, isLoading, refetch } = useQuery({
  queryKey: ['aiops-findings', statusFilter, severityFilter],
  queryFn: () => {
    const params = new URLSearchParams({ limit: '100' })
    if (statusFilter.value) params.set('status', statusFilter.value)
    if (severityFilter.value) params.set('severity', severityFilter.value)
    return request<{ items: Finding[]; total: number }>(`/api/aiops/findings?${params}`)
  },
})

const runMutation = useMutation({
  mutationFn: () => request<{ run: AiopsRun }>(`/api/aiops/run?llm=${useLLM.value}`, { method: 'POST' }),
  onSuccess: (res) => {
    ElMessage.success(t('aiops.runDone', { scanned: res.run.scanned, newCount: res.run.newCount, resolved: res.run.resolved }))
    qc.invalidateQueries({ queryKey: ['aiops-findings'] })
    qc.invalidateQueries({ queryKey: ['aiops-stats'] })
    qc.invalidateQueries({ queryKey: ['aiops-last-run'] })
    refetch()
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : t('aiops.runFailed')),
})

const statusMutation = useMutation({
  mutationFn: ({ id, status }: { id: string; status: string }) =>
    request(`/api/aiops/findings/${id}/status`, { method: 'PATCH', body: { status } }),
  onSuccess: () => {
    ElMessage.success(t('aiops.statusUpdated'))
    qc.invalidateQueries({ queryKey: ['aiops-findings'] })
    qc.invalidateQueries({ queryKey: ['aiops-stats'] })
    refetch()
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : t('aiops.updateFailed')),
})

const analyzeMutation = useMutation({
  mutationFn: (id: string) => request(`/api/aiops/findings/${id}/analyze`, { method: 'POST' }),
  onSuccess: () => {
    ElMessage.success(t('aiops.analyzeDone'))
    refetch()
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : t('aiops.analyzeFailed')),
})

const severityLabel = computed<Record<string, string>>(() => ({
  critical: t('aiops.severityCritical'),
  warning: t('aiops.severityWarning'),
  info: t('aiops.severityInfo'),
}))
const categoryLabel = computed<Record<string, string>>(() => ({
  host: t('aiops.categoryHost'),
  release: t('aiops.categoryRelease'),
  k8s: 'K8s',
  monitoring: t('aiops.categoryMonitoring'),
}))
const engineLabel = computed(() => lastRun.value?.run?.engine ?? t('aiops.notYetRun'))
// 是否已有可用的 LLM：要么已配置启用模型，要么上次巡检确实用了 LLM。
const hasModel = computed(() => (models.value?.items ?? []).some((m) => m.enabled))
const llmEnabled = computed(() => hasModel.value || (lastRun.value?.run?.llmEnabled ?? false))
// 展示当前生效的模型名：优先默认模型，其次第一个启用模型。
const activeModelLabel = computed(() => {
  const items = models.value?.items ?? []
  const def = items.find((m) => m.enabled && m.isDefault)
  const first = items.find((m) => m.enabled)
  return def?.model ?? first?.model ?? (lastRun.value?.run?.llmModel ?? '')
})

function fmt(v: string) {
  if (!v) return '—'
  return new Date(v).toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('aiops.title') }}</h1>
        <p class="page-desc">{{ t('aiops.desc') }}</p>
      </div>
      <div class="page-actions">
        <el-button v-if="auth.canWrite" :type="activeTab === 'agents' ? 'primary' : 'default'" @click="activeTab = 'agents'">
          <el-icon><Setting /></el-icon>{{ t('aiops.agentConfig') }}
        </el-button>
        <el-checkbox v-if="activeTab === 'inspect'" v-model="useLLM" :disabled="!llmEnabled && !lastRun?.run" border size="small">{{ t('aiops.llmEnhance') }}</el-checkbox>
        <el-button v-if="activeTab === 'inspect' && auth.canWrite" type="primary" :loading="runMutation.isPending.value" @click="runMutation.mutate()">
          <el-icon><MagicStick /></el-icon>{{ t('aiops.runNow') }}
        </el-button>
      </div>
    </div>

    <el-tabs v-model="activeTab" class="aiops-tabs">
      <el-tab-pane :label="t('aiops.tabInspect')" name="inspect">
        <el-alert :type="llmEnabled ? 'success' : 'info'" :closable="false" show-icon class="engine-tip">
          <template #title>{{ t('aiops.engineLabel') }}{{ engineLabel }}</template>
          <template #default>
            <span v-if="hasModel">{{ t('aiops.modelConfigured', { model: activeModelLabel }) }}</span>
            <span v-else>{{ t('aiops.pureRuleEngine') }}</span>
          </template>
        </el-alert>

    <div class="stat-row">
      <div class="stat"><span>{{ t('aiops.statOpen') }}</span><strong>{{ stats?.stats.open ?? 0 }}</strong></div>
      <div class="stat crit"><span>{{ t('aiops.statCritical') }}</span><strong>{{ stats?.stats.critical ?? 0 }}</strong></div>
      <div class="stat warn"><span>{{ t('aiops.statWarning') }}</span><strong>{{ stats?.stats.warning ?? 0 }}</strong></div>
      <div class="stat"><span>{{ t('aiops.statResolved') }}</span><strong>{{ stats?.stats.resolved ?? 0 }}</strong></div>
      <div class="stat"><span>{{ t('aiops.statLastRun') }}</span><strong class="small">{{ lastRun?.run?.lastRunAt ? fmt(lastRun.run.lastRunAt) : '—' }}</strong></div>
      <div class="stat"><span>{{ t('aiops.statDuration') }}</span><strong class="small">{{ lastRun?.run ? lastRun.run.durationMs + ' ms' : '—' }}</strong></div>
    </div>

    <div v-if="lastRun?.run?.warnings.length" class="warn-strip">
      <el-icon><Warning /></el-icon>
      <span v-for="(w, i) in lastRun.run.warnings" :key="i">{{ w }}</span>
    </div>

    <div class="grid-2">
      <div class="panel" v-loading="isLoading">
        <div class="panel-title">
          <span>{{ t('aiops.findings', { n: findings?.total ?? 0 }) }}</span>
          <div class="filters">
            <el-select v-model="statusFilter" clearable :placeholder="t('aiops.allStatus')" size="small" style="width: 120px">
              <el-option :label="t('aiops.statusUnresolved')" value="unresolved" /><el-option :label="t('aiops.statusOpen')" value="open" /><el-option :label="t('aiops.statusAcknowledged')" value="acknowledged" /><el-option :label="t('aiops.statusResolved')" value="resolved" />
            </el-select>
            <el-select v-model="severityFilter" clearable :placeholder="t('aiops.allSeverity')" size="small" style="width: 110px">
              <el-option :label="t('aiops.severityCritical')" value="critical" /><el-option :label="t('aiops.severityWarning')" value="warning" /><el-option :label="t('aiops.severityInfo')" value="info" />
            </el-select>
          </div>
        </div>

        <div v-for="f in findings?.items ?? []" :key="f.id" class="finding" :class="f.severity" @click="expanded = expanded === f.id ? '' : f.id">
          <div class="finding-head">
            <el-tag size="small" :type="f.severity === 'critical' ? 'danger' : f.severity === 'warning' ? 'warning' : 'info'" effect="dark">
              {{ severityLabel[f.severity] ?? f.severity }}
            </el-tag>
            <span class="finding-title">{{ f.title }}</span>
            <el-tag size="small" effect="plain">{{ categoryLabel[f.category] ?? f.category }}</el-tag>
            <el-tag v-if="f.status !== 'open'" size="small" type="success" effect="plain">{{ f.status === 'acknowledged' ? t('aiops.acknowledged') : t('aiops.resolved') }}</el-tag>
            <span class="finding-time tiny">{{ fmt(f.detectedAt) }}</span>
          </div>
          <div class="finding-meta tiny muted">{{ f.target }} · {{ f.evidence }}</div>

          <div v-if="expanded === f.id" class="finding-detail" @click.stop>
            <div class="detail-block"><label>{{ t('aiops.evidence') }}</label><p>{{ f.evidence }}</p></div>
            <div class="detail-block"><label>{{ t('aiops.analysis') }}</label><p>{{ f.analysis || '—' }}</p></div>
            <div class="detail-block"><label>{{ t('aiops.suggestion') }}</label><p>{{ f.suggestion || '—' }}</p></div>
            <div class="detail-ops">
              <span class="tiny muted">{{ t('aiops.valueThreshold', { value: f.value.toFixed(1), threshold: f.threshold.toFixed(1) }) }}</span>
              <el-button v-if="auth.canWrite && llmEnabled" size="small" text type="primary" :loading="analyzeMutation.isPending.value" @click="analyzeMutation.mutate(f.id)">{{ t('aiops.reanalyze') }}</el-button>
              <el-button v-if="auth.canWrite && f.status === 'open'" size="small" text @click="statusMutation.mutate({ id: f.id, status: 'acknowledged' })">{{ t('aiops.acknowledge') }}</el-button>
              <el-button v-if="auth.canWrite && f.status !== 'resolved'" size="small" text type="success" @click="statusMutation.mutate({ id: f.id, status: 'resolved' })">{{ t('aiops.markResolved') }}</el-button>
            </div>
          </div>
        </div>
        <div v-if="!findings?.items.length && !isLoading" class="empty">{{ t('aiops.emptyFindings') }}</div>
      </div>

      <div class="panel rules-panel">
        <div class="panel-title">{{ t('aiops.rulesTitle') }}</div>
        <p class="tiny muted">{{ t('aiops.rulesDesc') }}</p>
        <el-table :data="Object.entries(rules?.rules ?? {})" size="small">
          <el-table-column :label="t('aiops.colRule')" min-width="170"><template #default="{ row }">{{ row[0] }}</template></el-table-column>
          <el-table-column :label="t('aiops.colThreshold')" width="90"><template #default="{ row }">{{ row[1] }}</template></el-table-column>
        </el-table>
        <div class="rule-note">
          <div class="section-sub">{{ t('aiops.coverage') }}</div>
          <ul>
            <li>{{ t('aiops.coverageHost') }}</li>
            <li>{{ t('aiops.coverageRelease') }}</li>
            <li>{{ t('aiops.coverageProm') }}</li>
            <li>{{ t('aiops.coverageK8s') }}</li>
          </ul>
          <div class="section-sub">{{ t('aiops.idempotency') }}</div>
          <p class="tiny muted">{{ t('aiops.idempotencyDesc') }}</p>
        </div>
      </div>
    </div>
      </el-tab-pane>

      <el-tab-pane :label="t('aiops.tabAgents')" name="agents">
        <div class="panel agents-panel">
          <div class="panel-title">
            <span>{{ t('aiops.modelsAndTools') }}</span>
            <span class="tiny muted">{{ t('aiops.modelsAndToolsHint') }}</span>
          </div>

          <div class="agent-section">
            <div class="agent-section-head">
              <span class="section-sub">{{ t('aiops.customModels') }}</span>
              <el-button v-if="auth.canWrite" size="small" type="primary" plain @click="openModelDialog()">{{ t('aiops.addModel') }}</el-button>
            </div>
            <el-table :data="models?.items ?? []" size="small" :empty-text="t('aiops.emptyModels')">
              <el-table-column :label="t('aiops.colName')" min-width="120">
                <template #default="{ row }">{{ row.name }} <el-tag v-if="row.isDefault" size="small" type="success" effect="plain">{{ t('aiops.default') }}</el-tag></template>
              </el-table-column>
              <el-table-column :label="t('aiops.colBaseUrl')" min-width="180"><template #default="{ row }">{{ row.baseUrl }}</template></el-table-column>
              <el-table-column :label="t('aiops.colModel')" width="140"><template #default="{ row }">{{ row.model }}</template></el-table-column>
              <el-table-column :label="t('aiops.colApiKey')" width="90"><template #default="{ row }">{{ row.hasApiKey ? t('aiops.keyConfigured') : t('aiops.keyNotConfigured') }}</template></el-table-column>
              <el-table-column :label="t('aiops.colStatus')" width="80"><template #default="{ row }"><el-tag size="small" :type="row.enabled ? 'success' : 'info'" effect="plain">{{ row.enabled ? t('aiops.enabled') : t('aiops.disabled') }}</el-tag></template></el-table-column>
              <el-table-column v-if="auth.canWrite" :label="t('aiops.colActions')" width="200" align="right">
                <template #default="{ row }">
                  <el-button size="small" text @click="testModel(row)">{{ t('aiops.test') }}</el-button>
                  <el-button size="small" text type="primary" @click="openModelDialog(row)">{{ t('aiops.edit') }}</el-button>
                  <el-button size="small" text type="danger" @click="removeModel(row)">{{ t('aiops.delete') }}</el-button>
                </template>
              </el-table-column>
            </el-table>
          </div>

          <div class="agent-section">
            <div class="agent-section-head">
              <span class="section-sub">{{ t('aiops.customAgents') }}</span>
              <el-button v-if="auth.canWrite" size="small" type="primary" plain @click="openAgentDialog()">{{ t('aiops.addAgent') }}</el-button>
            </div>
            <el-table :data="agents?.items ?? []" size="small" :empty-text="t('aiops.emptyAgents')">
              <el-table-column :label="t('aiops.colName')" min-width="120"><template #default="{ row }">{{ row.name }}</template></el-table-column>
              <el-table-column :label="t('aiops.colTransport')" width="90"><template #default="{ row }">{{ row.transport === 'sse' ? 'SSE' : 'HTTP' }}</template></el-table-column>
              <el-table-column :label="t('aiops.colUrl')" min-width="180"><template #default="{ row }">{{ row.url }}</template></el-table-column>
              <el-table-column :label="t('aiops.colDescription')" min-width="160"><template #default="{ row }">{{ row.description || '—' }}</template></el-table-column>
              <el-table-column :label="t('aiops.colStatus')" width="80"><template #default="{ row }"><el-tag size="small" :type="row.enabled ? 'success' : 'info'" effect="plain">{{ row.enabled ? t('aiops.enabled') : t('aiops.disabled') }}</el-tag></template></el-table-column>
              <el-table-column v-if="auth.canWrite" :label="t('aiops.colActions')" width="200" align="right">
                <template #default="{ row }">
                  <el-button size="small" text @click="testAgent(row)">{{ t('aiops.test') }}</el-button>
                  <el-button size="small" text type="primary" @click="openAgentDialog(row)">{{ t('aiops.edit') }}</el-button>
                  <el-button size="small" text type="danger" @click="removeAgent(row)">{{ t('aiops.delete') }}</el-button>
                </template>
              </el-table-column>
            </el-table>
          </div>
        </div>
      </el-tab-pane>
    </el-tabs>

    <el-dialog v-model="modelDialog" :title="editingModel ? t('aiops.editModel') : t('aiops.addModelTitle')" width="560px">
      <el-form label-width="90px">
        <el-form-item :label="t('aiops.modelName')"><el-input v-model="modelForm.name" :placeholder="t('aiops.modelNamePlaceholder')" /></el-form-item>
        <el-form-item :label="t('aiops.baseUrl')">
          <el-input v-model="modelForm.baseUrl" :placeholder="t('aiops.baseUrlPlaceholder')" />
          <div class="form-hint">{{ t('aiops.baseUrlHint') }}</div>
        </el-form-item>
        <el-form-item :label="t('aiops.modelField')">
          <el-input v-model="modelForm.model" :placeholder="t('aiops.modelPlaceholder')" />
          <div class="form-hint">
            {{ t('aiops.modelHint') }}
          </div>
        </el-form-item>
        <el-form-item :label="t('aiops.apiKey')">
          <el-input v-model="modelForm.apiKey" type="password" show-password :placeholder="editingModel?.hasApiKey ? t('aiops.apiKeyLeaveEmpty') : t('aiops.apiKeyInput')" />
        </el-form-item>
        <el-form-item :label="t('aiops.timeout')"><el-input-number v-model="modelForm.timeoutMs" :min="1" :max="300000" :step="1000" /></el-form-item>
        <el-form-item :label="t('aiops.options')">
          <el-checkbox v-model="modelForm.isDefault">{{ t('aiops.setDefaultModel') }}</el-checkbox>
          <el-checkbox v-model="modelForm.enabled">{{ t('aiops.enable') }}</el-checkbox>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="modelDialog = false">{{ t('aiops.cancel') }}</el-button>
        <el-button type="primary" :loading="saveModel.isPending.value" @click="saveModel.mutate()">{{ t('aiops.save') }}</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="agentDialog" :title="editingAgent ? t('aiops.editAgent') : t('aiops.addAgentTitle')" width="520px">
      <el-form label-width="90px">
        <el-form-item :label="t('aiops.modelName')"><el-input v-model="agentForm.name" :placeholder="t('aiops.agentNamePlaceholder')" /></el-form-item>
        <el-form-item :label="t('aiops.transport')">
          <el-select v-model="agentForm.transport" style="width: 100%">
            <el-option :label="t('aiops.transportSse')" value="sse" />
            <el-option :label="t('aiops.transportHttp')" value="http" />
          </el-select>
        </el-form-item>
        <el-form-item :label="t('aiops.address')"><el-input v-model="agentForm.url" placeholder="https://mcp.example.com/mcp" /></el-form-item>
        <el-form-item :label="t('aiops.token')">
          <el-input v-model="agentForm.token" type="password" show-password :placeholder="editingAgent?.hasToken ? t('aiops.tokenLeaveEmpty') : t('aiops.tokenInput')" />
        </el-form-item>
        <el-form-item :label="t('aiops.description')"><el-input v-model="agentForm.description" type="textarea" :rows="2" :placeholder="t('aiops.descriptionPlaceholder')" /></el-form-item>
        <el-form-item :label="t('aiops.options')"><el-checkbox v-model="agentForm.enabled">{{ t('aiops.enable') }}</el-checkbox></el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="agentDialog = false">{{ t('aiops.cancel') }}</el-button>
        <el-button type="primary" :loading="saveAgent.isPending.value" @click="saveAgent.mutate()">{{ t('aiops.save') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.engine-tip { margin-bottom: 14px; }
.stat-row { display: grid; grid-template-columns: repeat(6, 1fr); gap: 10px; margin-bottom: 14px; }
@media (max-width: 1100px) { .stat-row { grid-template-columns: repeat(3, 1fr); } }
.stat { border: 1px solid var(--line); border-radius: 9px; background: var(--surface); padding: 10px 13px; display: flex; flex-direction: column; gap: 2px; }
.stat span { font-size: 11px; color: var(--ink-3); }
.stat strong { font-size: 21px; font-variant-numeric: tabular-nums; }
.stat strong.small { font-size: 13px; padding-top: 5px; }
.stat.crit strong { color: #d03050; } .stat.warn strong { color: #d98a1f; }
.warn-strip { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; background: #fff7e8; color: #8a5a10; border-radius: 8px; padding: 8px 12px; font-size: 12px; margin-bottom: 14px; }
.grid-2 { display: grid; grid-template-columns: 1.6fr 1fr; gap: 14px; align-items: start; }
@media (max-width: 1100px) { .grid-2 { grid-template-columns: 1fr; } }
.filters { margin-left: auto; display: flex; gap: 8px; }
.finding { border: 1px solid var(--line); border-left: 3px solid #9aa9bd; border-radius: 8px; padding: 10px 12px; margin-bottom: 9px; cursor: pointer; }
.finding:hover { background: #fafbfe; }
.finding.critical { border-left-color: #d03050; }
.finding.warning { border-left-color: #d98a1f; }
.finding-head { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.finding-title { font-weight: 600; font-size: 13px; }
.finding-time { margin-left: auto; color: var(--ink-3); }
.finding-meta { margin-top: 5px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.finding-detail { border-top: 1px dashed var(--line); margin-top: 10px; padding-top: 8px; cursor: default; }
.detail-block { margin-bottom: 8px; }
.detail-block label { font-size: 11px; color: var(--ink-3); font-weight: 600; }
.detail-block p { margin: 3px 0 0; font-size: 12px; line-height: 1.55; }
.detail-ops { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; border-top: 1px solid var(--line); padding-top: 6px; }
.rules-panel p { line-height: 1.6; }
.rule-note { margin-top: 14px; }
.section-sub { font-size: 12px; font-weight: 650; margin: 10px 0 6px; }
.rule-note ul { margin: 0; padding-left: 18px; font-size: 12px; line-height: 1.8; color: var(--ink-2); }
.aiops-tabs :deep(.el-tabs__header) { margin-bottom: 14px; }
.aiops-tabs :deep(.el-tabs__nav-wrap::after) { height: 1px; }
.agents-panel { margin-top: 0; }
.agent-section { margin-top: 12px; }
.agent-section-head { display: flex; align-items: center; justify-content: space-between; margin-bottom: 6px; }
.agent-section-head .section-sub { margin: 0; }
.agent-section + .agent-section { margin-top: 20px; padding-top: 16px; border-top: 1px dashed var(--line); }
.form-hint { font-size: 12px; color: var(--ink-3); line-height: 1.5; margin-top: 4px; }
.form-hint code { background: var(--surface-2, #f2f3f5); padding: 1px 5px; border-radius: 4px; font-size: 11px; }
</style>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useMutation, useQuery } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { AiopsMcpAgent, AiopsModel } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const auth = useAuthStore()

const modelDialog = ref(false)
const agentDialog = ref(false)
const editingModel = ref<AiopsModel | null>(null)
const editingAgent = ref<AiopsMcpAgent | null>(null)

const modelForm = ref({ name: '', baseUrl: '', apiKey: '', model: '', timeoutMs: 20000, isDefault: false, enabled: true })
const agentForm = ref({ name: '', transport: 'sse' as 'sse' | 'http', url: '', token: '', description: '', enabled: true })

const { data: modelsData, refetch: refetchModels, isFetching: modelsFetching } = useQuery({
  queryKey: ['aiops-models'],
  queryFn: () => request<{ items: AiopsModel[] }>('/api/aiops/models'),
})

const { data: agentsData, refetch: refetchAgents, isFetching: agentsFetching } = useQuery({
  queryKey: ['aiops-mcp'],
  queryFn: () => request<{ items: AiopsMcpAgent[] }>('/api/aiops/mcp'),
})

const models = computed(() => modelsData.value?.items ?? [])
const agents = computed(() => agentsData.value?.items ?? [])
const enabledModels = computed(() => models.value.filter((m) => m.enabled).length)

function openModelDialog(item?: AiopsModel) {
  editingModel.value = item ?? null
  if (item) {
    modelForm.value = {
      name: item.name, baseUrl: item.baseUrl, apiKey: '', model: item.model,
      timeoutMs: item.timeoutMs, isDefault: item.isDefault, enabled: item.enabled,
    }
  } else {
    modelForm.value = { name: '', baseUrl: '', apiKey: '', model: '', timeoutMs: 20000, isDefault: false, enabled: true }
  }
  modelDialog.value = true
}

function openAgentDialog(item?: AiopsMcpAgent) {
  editingAgent.value = item ?? null
  if (item) {
    agentForm.value = {
      name: item.name, transport: item.transport, url: item.url,
      token: '', description: item.description, enabled: item.enabled,
    }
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
  onError: (e) => toastError(e, t('aiops.saveFailed')),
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
  onError: (e) => toastError(e, t('aiops.saveFailed')),
})

async function removeModel(item: AiopsModel) {
  try {
    await ElMessageBox.confirm(t('aiops.deleteModelConfirm', { name: item.name }), t('aiops.deleteConfirm'), { type: 'warning' })
  } catch {
    return
  }
  try {
    await request(`/api/aiops/models/${item.id}`, { method: 'DELETE' })
    ElMessage.success(t('aiops.deleted'))
    refetchModels()
  } catch (e) {
    toastError(e, t('aiops.deleteFailed'))
  }
}

async function removeAgent(item: AiopsMcpAgent) {
  try {
    await ElMessageBox.confirm(t('aiops.deleteAgentConfirm', { name: item.name }), t('aiops.deleteConfirm'), { type: 'warning' })
  } catch {
    return
  }
  try {
    await request(`/api/aiops/mcp/${item.id}`, { method: 'DELETE' })
    ElMessage.success(t('aiops.deleted'))
    refetchAgents()
  } catch (e) {
    toastError(e, t('aiops.deleteFailed'))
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

async function toggleModel(item: AiopsModel) {
  try {
    await request(`/api/aiops/models/${item.id}`, {
      method: 'PUT',
      body: {
        name: item.name, baseUrl: item.baseUrl, apiKey: '', model: item.model,
        timeoutMs: item.timeoutMs, isDefault: item.isDefault, enabled: !item.enabled,
      },
    })
    ElMessage.success(item.enabled ? t('aiops.modelDisabled') : t('aiops.modelEnabled'))
    refetchModels()
  } catch (e) {
    toastError(e, t('aiops.saveFailed'))
  }
}

async function setDefaultModel(item: AiopsModel) {
  try {
    await request(`/api/aiops/models/${item.id}`, {
      method: 'PUT',
      body: {
        name: item.name, baseUrl: item.baseUrl, apiKey: '', model: item.model,
        timeoutMs: item.timeoutMs, isDefault: true, enabled: item.enabled,
      },
    })
    ElMessage.success(t('aiops.defaultSet'))
    refetchModels()
  } catch (e) {
    toastError(e, t('aiops.saveFailed'))
  }
}

function refreshAll() {
  refetchModels()
  refetchAgents()
}
</script>

<template>
  <div class="page agent-page">
    <section class="hero">
      <div class="hero-main">
        <span class="hero-icon"><el-icon><Setting /></el-icon></span>
        <div>
          <h1 class="hero-title">{{ t('aiops.agentConfig') }}</h1>
          <p class="hero-desc">{{ t('aiops.agentConfigDesc') }}</p>
        </div>
      </div>
      <div class="hero-actions">
        <span class="tiny muted">{{ t('aiops.modelsAndToolsHint') }}</span>
        <el-button :loading="modelsFetching || agentsFetching" @click="refreshAll">
          <el-icon><Refresh /></el-icon>{{ t('settings.reload') }}
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openModelDialog()">
          <el-icon><Plus /></el-icon>{{ t('aiops.addModel') }}
        </el-button>
      </div>
    </section>

    <div class="stat-strip">
      <div class="strip-item">
        <span>{{ t('aiops.customModels') }}</span>
        <strong>{{ models.length }}</strong>
      </div>
      <div class="strip-item ok">
        <span>{{ t('aiops.enabled') }}</span>
        <strong>{{ enabledModels }}</strong>
      </div>
      <div class="strip-item">
        <span>{{ t('aiops.customAgents') }}</span>
        <strong>{{ agents.length }}</strong>
      </div>
      <div class="strip-hint">
        <el-icon><InfoFilled /></el-icon>
        <span>{{ t('aiops.multiModelHint') }}</span>
      </div>
    </div>

    <section class="panel config-card">
      <header class="card-head">
        <div class="card-title">
          <span class="card-icon"><el-icon><Cpu /></el-icon></span>
          <div>
            <h2>{{ t('aiops.customModels') }}</h2>
            <p class="card-sub">{{ t('aiops.modelCardHint') }}</p>
          </div>
        </div>
        <el-button v-if="auth.canWrite" size="small" type="primary" plain @click="openModelDialog()">
          <el-icon><Plus /></el-icon>{{ t('aiops.addModel') }}
        </el-button>
      </header>

      <el-table :data="models" size="small" :empty-text="t('aiops.emptyModels')" class="config-table">
        <el-table-column :label="t('aiops.colName')" min-width="150">
          <template #default="{ row }">
            <div class="name-cell">
              <span>{{ row.name }}</span>
              <el-tag v-if="row.isDefault" size="small" type="success" effect="plain">{{ t('aiops.default') }}</el-tag>
            </div>
          </template>
        </el-table-column>
        <el-table-column :label="t('aiops.colBaseUrl')" min-width="210">
          <template #default="{ row }"><span class="mono tiny">{{ row.baseUrl }}</span></template>
        </el-table-column>
        <el-table-column :label="t('aiops.colModel')" width="170">
          <template #default="{ row }"><span class="mono tiny">{{ row.model }}</span></template>
        </el-table-column>
        <el-table-column :label="t('aiops.colApiKey')" width="100">
          <template #default="{ row }">
            <el-tag size="small" :type="row.hasApiKey ? 'success' : 'danger'" effect="plain">
              {{ row.hasApiKey ? t('aiops.keyConfigured') : t('aiops.keyNotConfigured') }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('aiops.colStatus')" width="84">
          <template #default="{ row }">
            <el-tag size="small" :type="row.enabled ? 'success' : 'info'" effect="plain">
              {{ row.enabled ? t('aiops.enabled') : t('aiops.disabled') }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column v-if="auth.canWrite" :label="t('aiops.colActions')" width="320" align="right">
          <template #default="{ row }">
            <el-button size="small" text @click="testModel(row)">{{ t('aiops.test') }}</el-button>
            <el-button size="small" text :type="row.enabled ? undefined : 'primary'" @click="toggleModel(row)">
              {{ row.enabled ? t('aiops.disabled') : t('aiops.enabled') }}
            </el-button>
            <el-button v-if="!row.isDefault" size="small" text @click="setDefaultModel(row)">{{ t('aiops.setAsDefault') }}</el-button>
            <el-button size="small" text type="primary" @click="openModelDialog(row)">{{ t('aiops.edit') }}</el-button>
            <el-button size="small" text type="danger" @click="removeModel(row)">{{ t('aiops.delete') }}</el-button>
          </template>
        </el-table-column>
      </el-table>
    </section>

    <section class="panel config-card">
      <header class="card-head">
        <div class="card-title">
          <span class="card-icon"><el-icon><Connection /></el-icon></span>
          <div>
            <h2>{{ t('aiops.customAgents') }}</h2>
            <p class="card-sub">{{ t('aiops.agentCardHint') }}</p>
          </div>
        </div>
        <el-button v-if="auth.canWrite" size="small" type="primary" plain @click="openAgentDialog()">
          <el-icon><Plus /></el-icon>{{ t('aiops.addAgent') }}
        </el-button>
      </header>

      <el-table :data="agents" size="small" :empty-text="t('aiops.emptyAgents')" class="config-table">
        <el-table-column :label="t('aiops.colName')" min-width="140">
          <template #default="{ row }">{{ row.name }}</template>
        </el-table-column>
        <el-table-column :label="t('aiops.colTransport')" width="90">
          <template #default="{ row }">{{ row.transport === 'sse' ? 'SSE' : 'HTTP' }}</template>
        </el-table-column>
        <el-table-column :label="t('aiops.colUrl')" min-width="220">
          <template #default="{ row }"><span class="mono tiny">{{ row.url }}</span></template>
        </el-table-column>
        <el-table-column :label="t('aiops.colDescription')" min-width="160">
          <template #default="{ row }">{{ row.description || '—' }}</template>
        </el-table-column>
        <el-table-column :label="t('aiops.colStatus')" width="84">
          <template #default="{ row }">
            <el-tag size="small" :type="row.enabled ? 'success' : 'info'" effect="plain">
              {{ row.enabled ? t('aiops.enabled') : t('aiops.disabled') }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column v-if="auth.canWrite" :label="t('aiops.colActions')" width="200" align="right">
          <template #default="{ row }">
            <el-button size="small" text @click="testAgent(row)">{{ t('aiops.test') }}</el-button>
            <el-button size="small" text type="primary" @click="openAgentDialog(row)">{{ t('aiops.edit') }}</el-button>
            <el-button size="small" text type="danger" @click="removeAgent(row)">{{ t('aiops.delete') }}</el-button>
          </template>
        </el-table-column>
      </el-table>
    </section>

    <el-dialog v-model="modelDialog" :title="editingModel ? t('aiops.editModel') : t('aiops.addModelTitle')" width="560px" destroy-on-close>
      <el-form label-width="96px">
        <el-form-item :label="t('aiops.modelName')">
          <el-input v-model="modelForm.name" :placeholder="t('aiops.modelNamePlaceholder')" maxlength="64" />
        </el-form-item>
        <el-form-item :label="t('aiops.baseUrl')">
          <el-input v-model="modelForm.baseUrl" :placeholder="t('aiops.baseUrlPlaceholder')" />
          <div class="form-hint">{{ t('aiops.baseUrlHint') }}</div>
        </el-form-item>
        <el-form-item :label="t('aiops.modelField')">
          <el-input v-model="modelForm.model" :placeholder="t('aiops.modelPlaceholder')" />
          <div class="form-hint">{{ t('aiops.modelHint') }}</div>
        </el-form-item>
        <el-form-item :label="t('aiops.apiKey')">
          <el-input
            v-model="modelForm.apiKey"
            type="password"
            show-password
            autocomplete="new-password"
            :placeholder="editingModel?.hasApiKey ? t('aiops.apiKeyLeaveEmpty') : t('aiops.apiKeyInput')"
          />
        </el-form-item>
        <el-form-item :label="t('aiops.timeout')">
          <el-input-number v-model="modelForm.timeoutMs" :min="1" :max="300000" :step="1000" controls-position="right" />
        </el-form-item>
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

    <el-dialog v-model="agentDialog" :title="editingAgent ? t('aiops.editAgent') : t('aiops.addAgentTitle')" width="520px" destroy-on-close>
      <el-form label-width="96px">
        <el-form-item :label="t('aiops.modelName')">
          <el-input v-model="agentForm.name" :placeholder="t('aiops.agentNamePlaceholder')" />
        </el-form-item>
        <el-form-item :label="t('aiops.transport')">
          <el-select v-model="agentForm.transport" style="width: 100%">
            <el-option :label="t('aiops.transportSse')" value="sse" />
            <el-option :label="t('aiops.transportHttp')" value="http" />
          </el-select>
        </el-form-item>
        <el-form-item :label="t('aiops.address')">
          <el-input v-model="agentForm.url" placeholder="https://mcp.example.com/mcp" />
        </el-form-item>
        <el-form-item :label="t('aiops.token')">
          <el-input
            v-model="agentForm.token"
            type="password"
            show-password
            autocomplete="new-password"
            :placeholder="editingAgent?.hasToken ? t('aiops.tokenLeaveEmpty') : t('aiops.tokenInput')"
          />
        </el-form-item>
        <el-form-item :label="t('aiops.description')">
          <el-input v-model="agentForm.description" type="textarea" :rows="2" :placeholder="t('aiops.descriptionPlaceholder')" />
        </el-form-item>
        <el-form-item :label="t('aiops.options')">
          <el-checkbox v-model="agentForm.enabled">{{ t('aiops.enable') }}</el-checkbox>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="agentDialog = false">{{ t('aiops.cancel') }}</el-button>
        <el-button type="primary" :loading="saveAgent.isPending.value" @click="saveAgent.mutate()">{{ t('aiops.save') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.stat-strip {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
  margin-bottom: 14px;
}

.strip-item {
  display: flex;
  align-items: baseline;
  gap: 8px;
  padding: 9px 14px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--surface);
  font-size: 12px;
  color: var(--ink-3);
}

.strip-item strong {
  font-size: 18px;
  color: var(--ink);
  font-variant-numeric: tabular-nums;
}

.strip-item.ok strong {
  color: var(--ok);
}

.strip-hint {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  margin-left: auto;
  font-size: 12px;
  color: var(--ink-3);
}

.config-card {
  margin-bottom: 14px;
  overflow: hidden;
}

.card-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 14px 18px;
  border-bottom: 1px solid var(--line);
  background: linear-gradient(180deg, var(--surface-2) 0%, var(--surface) 100%);
}

.card-title {
  display: flex;
  align-items: center;
  gap: 11px;
  min-width: 0;
}

.card-icon {
  width: 32px;
  height: 32px;
  flex-shrink: 0;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 9px;
  background: var(--brand-soft);
  color: var(--brand);
  font-size: 16px;
}

.card-title h2 {
  margin: 0;
  font-size: 14.5px;
  font-weight: 650;
  color: var(--ink);
}

.card-sub {
  margin: 2px 0 0;
  font-size: 11.5px;
  color: var(--ink-3);
}

.name-cell {
  display: flex;
  align-items: center;
  gap: 8px;
}

.config-table {
  padding: 4px 6px 6px;
}

.form-hint {
  font-size: 12px;
  color: var(--ink-3);
  line-height: 1.5;
  margin-top: 4px;
}

@media (max-width: 900px) {
  .strip-hint {
    margin-left: 0;
  }
}
</style>

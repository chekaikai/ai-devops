<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Integration, IntegrationTest, Service, ServiceBindings } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'

const { t } = useI18n()
const auth = useAuthStore()
const qc = useQueryClient()
const dialogVisible = ref(false)
const editingId = ref('')
const testingId = ref('')
const saving = ref(false)
const bindVisible = ref(false)

const form = reactive({
  kind: 'jenkins' as 'jenkins' | 'gitlab',
  name: '', baseUrl: '', username: '', secret: '',
  verifySsl: true, enabled: true,
})

const { data, isLoading, refetch, isFetching } = useQuery({
  queryKey: ['integrations'],
  queryFn: () => request<{ items: Integration[] }>('/api/integrations'),
})

const { data: services } = useQuery({
  queryKey: ['services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
})

const jenkinsList = computed(() => data.value?.items.filter((i) => i.kind === 'jenkins') ?? [])
const gitlabList = computed(() => data.value?.items.filter((i) => i.kind === 'gitlab') ?? [])

function openCreate(kind: 'jenkins' | 'gitlab') {
  editingId.value = ''
  Object.assign(form, {
    kind, name: '', baseUrl: '', username: '', secret: '', verifySsl: true, enabled: true,
  })
  dialogVisible.value = true
}

function openEdit(row: Integration) {
  editingId.value = row.id
  Object.assign(form, {
    kind: row.kind, name: row.name, baseUrl: row.baseUrl, username: row.username,
    secret: '', verifySsl: row.verifySsl, enabled: row.enabled,
  })
  dialogVisible.value = true
}

async function save() {
  if (!form.name.trim() || !form.baseUrl.trim()) {
    ElMessage.warning(t('integrations.nameAddrRequired'))
    return
  }
  if (!editingId.value && !form.secret.trim()) {
    ElMessage.warning(t('integrations.tokenRequired'))
    return
  }
  saving.value = true
  try {
    const payload = { ...form }
    await request(editingId.value ? `/api/integrations/${editingId.value}` : '/api/integrations', {
      method: editingId.value ? 'PATCH' : 'POST',
      body: payload,
    })
    ElMessage.success(editingId.value ? t('integrations.updated') : t('integrations.created'))
    dialogVisible.value = false
    qc.invalidateQueries({ queryKey: ['integrations'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('integrations.saveFailed'))
  } finally {
    saving.value = false
  }
}

async function test(row: Integration) {
  testingId.value = row.id
  try {
    const res = await request<{ result: IntegrationTest }>(`/api/integrations/${row.id}/test`, { method: 'POST' })
    if (res.result.ok) {
      ElMessage.success(`${res.result.message}（${res.result.latencyMs}ms）`)
    } else {
      ElMessage.warning(res.result.message || t('integrations.connectFailed'))
    }
    refetch()
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('integrations.testFailed'))
  } finally {
    testingId.value = ''
  }
}

async function remove(row: Integration) {
  try {
    await ElMessageBox.confirm(t('integrations.deleteConfirm', { name: row.name }), t('integrations.deleteTitle'), { type: 'warning' })
  } catch {
    return
  }
  try {
    await request(`/api/integrations/${row.id}`, { method: 'DELETE' })
    ElMessage.success(t('integrations.deleted'))
    qc.invalidateQueries({ queryKey: ['integrations'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('integrations.deleteFailed'))
  }
}

// ── 服务绑定 ────────────────────────────────────────────────
const bindForm = reactive({ serviceId: '', jenkinsIntegrationId: '', gitlabIntegrationId: '', gitlabProject: '', defaultBranch: 'master' })

async function openBind(service: Service) {
  bindForm.serviceId = service.id
  try {
    const res = await request<{ bindings: ServiceBindings }>(`/api/services/${service.id}/bindings`)
    Object.assign(bindForm, res.bindings)
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('integrations.bindReadFailed'))
    return
  }
  bindVisible.value = true
}

const saveBind = useMutation({
  mutationFn: () => request(`/api/services/${bindForm.serviceId}/bindings`, { method: 'PUT', body: { ...bindForm } }),
  onSuccess: () => {
    ElMessage.success(t('integrations.bindSaved'))
    bindVisible.value = false
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : t('integrations.saveFailed')),
})

function statusType(status: string) {
  return status === 'ok' ? 'success' : status === 'failed' ? 'danger' : 'info'
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('integrations.title') }}</h1>
        <p class="page-desc">{{ t('integrations.desc') }}</p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching" @click="refetch()"><el-icon><Refresh /></el-icon></el-button>
        <el-button v-if="auth.canWrite" @click="openCreate('gitlab')"><el-icon><Plus /></el-icon>{{ t('integrations.gitlab') }}</el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate('jenkins')"><el-icon><Plus /></el-icon>{{ t('integrations.jenkins') }}</el-button>
      </div>
    </div>

    <el-alert type="info" :closable="false" show-icon class="tip" :title="t('integrations.howToTitle')">
      <template #default>
        {{ t('integrations.howToDesc') }}
      </template>
    </el-alert>

    <div class="panel" v-loading="isLoading">
      <div class="panel-title">{{ t('integrations.configured') }}</div>
      <el-table :data="data?.items ?? []" row-key="id">
        <el-table-column :label="t('integrations.colType')" width="100">
          <template #default="{ row }">
            <el-tag size="small" :type="row.kind === 'jenkins' ? 'warning' : 'primary'" effect="light">{{ row.kind }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('integrations.colName')" min-width="140">
          <template #default="{ row }">
            <div class="cell-main">{{ row.name }}</div>
            <div class="cell-sub mono">{{ row.baseUrl }}</div>
          </template>
        </el-table-column>
        <el-table-column :label="t('integrations.colAccount')" width="130"><template #default="{ row }">{{ row.username || '—' }}</template></el-table-column>
        <el-table-column :label="t('integrations.colCredential')" width="90">
          <template #default="{ row }"><el-tag size="small" :type="row.hasSecret ? 'success' : 'info'" effect="plain">{{ row.hasSecret ? t('integrations.encrypted') : t('integrations.notConfigured') }}</el-tag></template>
        </el-table-column>
        <el-table-column :label="t('integrations.colConnectivity')" min-width="180">
          <template #default="{ row }">
            <el-tag size="small" :type="statusType(row.lastStatus)" effect="light">{{ row.lastStatus }}</el-tag>
            <span v-if="row.lastError" class="cell-sub err" :title="row.lastError">{{ row.lastError }}</span>
          </template>
        </el-table-column>
        <el-table-column :label="t('integrations.colStatus')" width="80">
          <template #default="{ row }"><el-tag size="small" :type="row.enabled ? 'success' : 'info'" effect="plain">{{ row.enabled ? t('integrations.enabled') : t('integrations.disabled') }}</el-tag></template>
        </el-table-column>
        <el-table-column :label="t('integrations.colActions')" width="220" fixed="right">
          <template #default="{ row }">
            <el-button size="small" text type="primary" :loading="testingId === row.id" @click="test(row)">{{ t('integrations.testConnection') }}</el-button>
            <el-button v-if="auth.canWrite" size="small" text @click="openEdit(row)">{{ t('integrations.edit') }}</el-button>
            <el-button v-if="auth.canWrite" size="small" text type="danger" @click="remove(row)">{{ t('integrations.delete') }}</el-button>
          </template>
        </el-table-column>
        <template #empty><div class="empty">{{ t('integrations.empty') }}</div></template>
      </el-table>
    </div>

    <div class="panel">
      <div class="panel-title">{{ t('integrations.bindTitle') }}</div>
      <el-table :data="services?.items ?? []" row-key="id">
        <el-table-column :label="t('integrations.colService')" min-width="180">
          <template #default="{ row }">
            <div class="cell-main">{{ row.name }}</div>
            <div class="cell-sub mono">{{ row.key }} · {{ row.jenkinsJob }}</div>
          </template>
        </el-table-column>
        <el-table-column :label="t('integrations.colActions')" width="130" fixed="right">
          <template #default="{ row }">
            <el-button v-if="auth.canWrite" size="small" text type="primary" @click="openBind(row)">{{ t('integrations.configBind') }}</el-button>
          </template>
        </el-table-column>
      </el-table>
    </div>

    <el-dialog v-model="dialogVisible" :title="editingId ? t('integrations.editIntegration') : t('integrations.addIntegration', { kind: form.kind })" width="540px" destroy-on-close>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item :label="t('integrations.type')">
            <el-select v-model="form.kind" :disabled="Boolean(editingId)" style="width: 100%">
              <el-option label="Jenkins" value="jenkins" />
              <el-option label="GitLab" value="gitlab" />
            </el-select>
          </el-form-item>
          <el-form-item :label="t('integrations.name')"><el-input v-model="form.name" placeholder="prod-jenkins" /></el-form-item>
        </div>
        <el-form-item :label="t('integrations.address')">
          <el-input v-model="form.baseUrl" placeholder="https://jenkins.example.com 或 https://gitlab.example.com" />
        </el-form-item>
        <el-form-item v-if="form.kind === 'jenkins'" :label="t('integrations.username')">
          <el-input v-model="form.username" :placeholder="t('integrations.usernamePlaceholder')" />
        </el-form-item>
        <el-form-item :label="form.kind === 'jenkins' ? t('integrations.apiToken') : t('integrations.personalToken')">
          <el-input v-model="form.secret" type="password" show-password :placeholder="editingId ? t('integrations.leaveEmpty') : t('integrations.tokenPermission')" />
        </el-form-item>
        <div class="form-grid">
          <el-form-item :label="t('integrations.verifySsl')"><el-switch v-model="form.verifySsl" /></el-form-item>
          <el-form-item :label="t('integrations.enable')"><el-switch v-model="form.enabled" /></el-form-item>
        </div>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">{{ t('integrations.cancel') }}</el-button>
        <el-button type="primary" :loading="saving" @click="save">{{ t('integrations.save') }}</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="bindVisible" :title="t('integrations.bindDialogTitle')" width="560px" destroy-on-close>
      <el-form label-position="top">
        <el-form-item :label="t('integrations.jenkinsIntegration')">
          <el-select v-model="bindForm.jenkinsIntegrationId" clearable :placeholder="t('integrations.notBind')" style="width: 100%">
            <el-option v-for="i in jenkinsList" :key="i.id" :label="i.name + ' · ' + i.baseUrl" :value="i.id" />
          </el-select>
        </el-form-item>
        <el-form-item :label="t('integrations.gitlabIntegration')">
          <el-select v-model="bindForm.gitlabIntegrationId" clearable :placeholder="t('integrations.notBindShort')" style="width: 100%">
            <el-option v-for="i in gitlabList" :key="i.id" :label="i.name + ' · ' + i.baseUrl" :value="i.id" />
          </el-select>
        </el-form-item>
        <div class="form-grid">
          <el-form-item :label="t('integrations.gitlabProject')"><el-input v-model="bindForm.gitlabProject" :placeholder="t('integrations.gitlabProjectPlaceholder')" /></el-form-item>
          <el-form-item :label="t('integrations.defaultBranch')"><el-input v-model="bindForm.defaultBranch" placeholder="master" /></el-form-item>
        </div>
      </el-form>
      <template #footer>
        <el-button @click="bindVisible = false">{{ t('integrations.cancel') }}</el-button>
        <el-button type="primary" :loading="saveBind.isPending.value" @click="saveBind.mutate()">{{ t('integrations.saveBind') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.tip { margin-bottom: 14px; }
.form-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 14px; }
.cell-main { font-weight: 550; }
.cell-sub { color: var(--ink-3); font-size: 12px; }
.err { display: inline-block; max-width: 210px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--danger, #d03050); margin-left: 6px; vertical-align: middle; }
</style>

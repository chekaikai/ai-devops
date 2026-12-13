<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Integration, IntegrationTest, Service, ServiceBindings } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const auth = useAuthStore()
const qc = useQueryClient()
const dialogVisible = ref(false)
const editingId = ref('')
const testingId = ref('')
const saving = ref(false)
const bindVisible = ref(false)

const form = reactive({
  kind: 'jenkins' as 'jenkins' | 'gitlab' | 'gitee',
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

function kindLabel(kind: string): string {
  if (kind === 'jenkins') return 'Jenkins'
  if (kind === 'gitlab') return 'GitLab'
  if (kind === 'gitee') return 'Gitee'
  return kind
}
// 代码仓库类集成：GitLab 与 Gitee 共用同一套项目/分支/提交接口，绑定时一起列出。
const gitlabList = computed(() => data.value?.items.filter((i) => i.kind === 'gitlab' || i.kind === 'gitee') ?? [])

function openCreate(kind: 'jenkins' | 'gitlab' | 'gitee') {
  editingId.value = ''
  Object.assign(form, {
    kind, name: '', baseUrl: '', username: '', secret: '', verifySsl: true, enabled: true,
  })
  dialogVisible.value = true
}

async function openEdit(row: Integration) {
  editingId.value = row.id
  Object.assign(form, {
    kind: row.kind, name: row.name, baseUrl: row.baseUrl, username: row.username,
    secret: '', verifySsl: row.verifySsl, enabled: row.enabled,
  })
  dialogVisible.value = true
  // 编辑时把已保存的凭据取回来填上：只显示「留空表示不修改」等于看不见当前配的是哪个 Token，
  // 想核对或复制给别处都没有入口。接口仅管理员可用且每次查看都落审计。
  try {
    const res = await request<{ secret: string }>(`/api/integrations/${row.id}/secret`)
    if (editingId.value === row.id) form.secret = res.secret ?? ''
  } catch {
    // 无权限或本来就没存过凭据：保持空，不影响其它字段编辑
  }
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
    const payload: Record<string, unknown> = { ...form }
    // 类型创建后不可修改，编辑时不再提交：后端是严格解码，未知字段会直接报错。
    if (editingId.value) delete payload.kind
    await request(editingId.value ? `/api/integrations/${editingId.value}` : '/api/integrations', {
      method: editingId.value ? 'PATCH' : 'POST',
      body: payload,
    })
    ElMessage.success(editingId.value ? t('integrations.updated') : t('integrations.created'))
    dialogVisible.value = false
    qc.invalidateQueries({ queryKey: ['integrations'] })
  } catch (e) {
    toastError(e, t('integrations.saveFailed'))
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
    toastError(e, t('integrations.testFailed'))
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
    toastError(e, t('integrations.deleteFailed'))
  }
}

// ── 服务绑定 ────────────────────────────────────────────────
const bindForm = reactive({ serviceId: '', jenkinsIntegrationId: '', gitlabIntegrationId: '', gitlabProject: '', defaultBranch: 'master' })

// 把用户从仓库页复制来的地址归一化成 owner/repo（去掉 host、协议、.git）。
function normalizeProject(value: string): string {
  let project = value.trim()
  if (!project) return ''
  if (project.includes('://')) {
    try {
      project = new URL(project).pathname
    } catch {
      // 解析失败就按原样处理，交给后端报错。
    }
  } else if (project.startsWith('git@')) {
    const idx = project.indexOf(':')
    if (idx >= 0) project = project.slice(idx + 1)
  }
  project = project.replace(/^\/+|\/+$/g, '')
  project = project.replace(/\.git$/i, '')
  return project.replace(/^\/+|\/+$/g, '')
}

// ── 绑定弹窗里的分支下拉 ────────────────────────────────────
// 选了仓库集成 + 填了项目后自动拉一次分支，让「默认分支」从盲填变成可选。
const bindBranches = ref<string[]>([])
const bindBranchesLoading = ref(false)
const bindBranchesError = ref('')
let branchTimer: ReturnType<typeof setTimeout> | null = null

async function loadBindBranches() {
  bindBranchesError.value = ''
  bindBranches.value = []
  const project = normalizeProject(bindForm.gitlabProject)
  if (!bindForm.gitlabIntegrationId || !project) return
  bindBranchesLoading.value = true
  try {
    const res = await request<{ items: { name: string }[] }>(
      `/api/integrations/${bindForm.gitlabIntegrationId}/branches?project=${encodeURIComponent(project)}`,
    )
    bindBranches.value = (res.items ?? []).map((item) => item.name)
    // 当前默认分支不在列表里时自动选第一个，避免保存一个不存在的分支。
    if (bindBranches.value.length && !bindBranches.value.includes(bindForm.defaultBranch)) {
      bindForm.defaultBranch = bindBranches.value[0]
    }
  } catch (e) {
    bindBranchesError.value = e instanceof Error ? e.message : t('integrations.branchFetchFailed')
  } finally {
    bindBranchesLoading.value = false
  }
}

watch(
  () => [bindForm.gitlabIntegrationId, bindForm.gitlabProject],
  () => {
    if (branchTimer) clearTimeout(branchTimer)
    branchTimer = setTimeout(() => { void loadBindBranches() }, 500)
  },
)

onBeforeUnmount(() => {
  if (branchTimer) clearTimeout(branchTimer)
})

async function openBind(service: Service) {
  bindForm.serviceId = service.id
  bindBranches.value = []
  bindBranchesError.value = ''
  try {
    const res = await request<{ bindings: ServiceBindings }>(`/api/services/${service.id}/bindings`)
    Object.assign(bindForm, res.bindings)
  } catch (e) {
    toastError(e, t('integrations.bindReadFailed'))
    return
  }
  bindVisible.value = true
  // 已有绑定则立即拉分支，不必等用户再改一次输入框。
  void loadBindBranches()
}

const saveBind = useMutation({
  mutationFn: () => request(`/api/services/${bindForm.serviceId}/bindings`, {
    method: 'PUT',
    // 服务 ID 走路径参数，body 只提交绑定字段。
    body: {
      jenkinsIntegrationId: bindForm.jenkinsIntegrationId,
      gitlabIntegrationId: bindForm.gitlabIntegrationId,
      gitlabProject: normalizeProject(bindForm.gitlabProject),
      defaultBranch: bindForm.defaultBranch,
    },
  }),
  onSuccess: () => {
    ElMessage.success(t('integrations.bindSaved'))
    bindVisible.value = false
  },
  onError: (e) => toastError(e, t('integrations.saveFailed')),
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
        <el-button v-if="auth.canWrite" @click="openCreate('gitee')"><el-icon><Plus /></el-icon>{{ t('integrations.gitee') }}</el-button>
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
            <el-tag size="small" :type="row.kind === 'jenkins' ? 'warning' : 'primary'" effect="light">{{ kindLabel(row.kind) }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('integrations.colName')" min-width="140">
          <template #default="{ row }">
            <div class="cell-main">{{ row.name }}</div>
            <div class="cell-sub mono">{{ row.baseUrl }}</div>
          </template>
        </el-table-column>
        <el-table-column :label="t('integrations.colAccount')" width="150" show-overflow-tooltip><template #default="{ row }">{{ row.username || '—' }}</template></el-table-column>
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
        <el-table-column :label="t('integrations.colActions')" width="190" fixed="right">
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
              <el-option label="Gitee" value="gitee" />
            </el-select>
          </el-form-item>
          <el-form-item :label="t('integrations.name')"><el-input v-model="form.name" placeholder="prod-jenkins" /></el-form-item>
        </div>
        <el-form-item :label="t('integrations.address')">
          <el-input v-model="form.baseUrl" :placeholder="form.kind === 'gitee' ? 'https://gitee.com' : 'https://jenkins.example.com 或 https://gitlab.example.com'" />
        </el-form-item>
        <el-form-item v-if="form.kind === 'jenkins'" :label="t('integrations.username')">
          <el-input v-model="form.username" :placeholder="t('integrations.usernamePlaceholder')" />
        </el-form-item>
        <el-form-item :label="form.kind === 'jenkins' ? t('integrations.apiToken') : form.kind === 'gitee' ? t('integrations.giteeToken') : t('integrations.personalToken')">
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
          <el-form-item :label="t('integrations.gitlabProject')">
            <el-input v-model="bindForm.gitlabProject" :placeholder="t('integrations.gitlabProjectPlaceholder')" @blur="loadBindBranches" />
          </el-form-item>
          <el-form-item :label="t('integrations.defaultBranch')">
            <el-select
              v-model="bindForm.defaultBranch"
              filterable
              allow-create
              default-first-option
              :loading="bindBranchesLoading"
              :placeholder="t('integrations.branchPlaceholder')"
              style="width: 100%"
            >
              <el-option v-for="name in bindBranches" :key="name" :label="name" :value="name" />
            </el-select>
            <div class="branch-hint">
              <span v-if="bindBranchesError" class="err">{{ bindBranchesError }}</span>
              <span v-else-if="bindBranches.length">{{ t('integrations.branchCount', { n: bindBranches.length }) }}</span>
              <span v-else>{{ t('integrations.branchHint') }}</span>
              <el-button link size="small" type="primary" :loading="bindBranchesLoading" @click="loadBindBranches">
                {{ t('integrations.refreshBranches') }}
              </el-button>
            </div>
          </el-form-item>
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
.branch-hint {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-top: 4px;
  font-size: 12px;
  color: var(--ink-3);
}

.branch-hint .err {
  color: var(--danger);
}
.tip { margin-bottom: 14px; }
.panel + .panel { margin-top: 14px; }
.form-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 14px; }
.cell-main { font-weight: 550; }
.cell-sub { color: var(--ink-3); font-size: 12px; }
.cell-sub.mono { max-width: 100%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.err { display: inline-block; max-width: 210px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--danger, #d03050); margin-left: 6px; vertical-align: middle; }
</style>

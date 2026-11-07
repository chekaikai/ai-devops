<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { request } from '@/lib/api'
import type { Integration, IntegrationTest, Service, ServiceBindings } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'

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
    ElMessage.warning('请填写名称与地址')
    return
  }
  if (!editingId.value && !form.secret.trim()) {
    ElMessage.warning('请填写 API Token / Personal Access Token')
    return
  }
  saving.value = true
  try {
    const payload = { ...form }
    await request(editingId.value ? `/api/integrations/${editingId.value}` : '/api/integrations', {
      method: editingId.value ? 'PATCH' : 'POST',
      body: payload,
    })
    ElMessage.success(editingId.value ? '已更新，密钥留空表示不修改' : '集成已创建')
    dialogVisible.value = false
    qc.invalidateQueries({ queryKey: ['integrations'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '保存失败')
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
      ElMessage.warning(res.result.message || '连接失败')
    }
    refetch()
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '测试失败')
  } finally {
    testingId.value = ''
  }
}

async function remove(row: Integration) {
  try {
    await ElMessageBox.confirm(`删除后绑定了该集成的服务将回落到内置适配器。确认删除「${row.name}」？`, '删除集成', { type: 'warning' })
  } catch {
    return
  }
  try {
    await request(`/api/integrations/${row.id}`, { method: 'DELETE' })
    ElMessage.success('已删除')
    qc.invalidateQueries({ queryKey: ['integrations'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '删除失败')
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
    ElMessage.error(e instanceof Error ? e.message : '读取绑定失败')
    return
  }
  bindVisible.value = true
}

const saveBind = useMutation({
  mutationFn: () => request(`/api/services/${bindForm.serviceId}/bindings`, { method: 'PUT', body: { ...bindForm } }),
  onSuccess: () => {
    ElMessage.success('服务绑定已保存')
    bindVisible.value = false
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : '保存失败'),
})

function statusType(status: string) {
  return status === 'ok' ? 'success' : status === 'failed' ? 'danger' : 'info'
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">集成管理</h1>
        <p class="page-desc">对接外部 Jenkins 与 GitLab；Token 加密落库且永不回传前端</p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching" @click="refetch()"><el-icon><Refresh /></el-icon></el-button>
        <el-button v-if="auth.canWrite" @click="openCreate('gitlab')"><el-icon><Plus /></el-icon>GitLab</el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate('jenkins')"><el-icon><Plus /></el-icon>Jenkins</el-button>
      </div>
    </div>

    <el-alert type="info" :closable="false" show-icon class="tip" title="如何生效">
      <template #default>
        在下方「服务与 CI/CD 绑定」里给服务指定 Jenkins 集成与 GitLab 项目；绑定后发布流水线第 2 步走真实 Jenkins 构建，
        创建发布单时自动记录 GitLab 分支最新提交。未绑定的服务继续使用内置模拟适配器，界面会明确标注。
      </template>
    </el-alert>

    <div class="panel" v-loading="isLoading">
      <div class="panel-title">已配置集成</div>
      <el-table :data="data?.items ?? []" row-key="id">
        <el-table-column label="类型" width="100">
          <template #default="{ row }">
            <el-tag size="small" :type="row.kind === 'jenkins' ? 'warning' : 'primary'" effect="light">{{ row.kind }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column label="名称" min-width="140">
          <template #default="{ row }">
            <div class="cell-main">{{ row.name }}</div>
            <div class="cell-sub mono">{{ row.baseUrl }}</div>
          </template>
        </el-table-column>
        <el-table-column label="账号" width="130"><template #default="{ row }">{{ row.username || '—' }}</template></el-table-column>
        <el-table-column label="凭据" width="90">
          <template #default="{ row }"><el-tag size="small" :type="row.hasSecret ? 'success' : 'info'" effect="plain">{{ row.hasSecret ? '已加密' : '未配置' }}</el-tag></template>
        </el-table-column>
        <el-table-column label="连通性" min-width="180">
          <template #default="{ row }">
            <el-tag size="small" :type="statusType(row.lastStatus)" effect="light">{{ row.lastStatus }}</el-tag>
            <span v-if="row.lastError" class="cell-sub err" :title="row.lastError">{{ row.lastError }}</span>
          </template>
        </el-table-column>
        <el-table-column label="状态" width="80">
          <template #default="{ row }"><el-tag size="small" :type="row.enabled ? 'success' : 'info'" effect="plain">{{ row.enabled ? '启用' : '停用' }}</el-tag></template>
        </el-table-column>
        <el-table-column label="操作" width="220" fixed="right">
          <template #default="{ row }">
            <el-button size="small" text type="primary" :loading="testingId === row.id" @click="test(row)">测试连接</el-button>
            <el-button v-if="auth.canWrite" size="small" text @click="openEdit(row)">编辑</el-button>
            <el-button v-if="auth.canWrite" size="small" text type="danger" @click="remove(row)">删除</el-button>
          </template>
        </el-table-column>
        <template #empty><div class="empty">还没有集成，点击右上角新增 Jenkins 或 GitLab</div></template>
      </el-table>
    </div>

    <div class="panel">
      <div class="panel-title">服务与 CI/CD 绑定</div>
      <el-table :data="services?.items ?? []" row-key="id">
        <el-table-column label="服务" min-width="180">
          <template #default="{ row }">
            <div class="cell-main">{{ row.name }}</div>
            <div class="cell-sub mono">{{ row.key }} · {{ row.jenkinsJob }}</div>
          </template>
        </el-table-column>
        <el-table-column label="操作" width="130" fixed="right">
          <template #default="{ row }">
            <el-button v-if="auth.canWrite" size="small" text type="primary" @click="openBind(row)">配置对接</el-button>
          </template>
        </el-table-column>
      </el-table>
    </div>

    <el-dialog v-model="dialogVisible" :title="editingId ? '编辑集成' : '新增' + form.kind + ' 集成'" width="540px" destroy-on-close>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item label="类型">
            <el-select v-model="form.kind" :disabled="Boolean(editingId)" style="width: 100%">
              <el-option label="Jenkins" value="jenkins" />
              <el-option label="GitLab" value="gitlab" />
            </el-select>
          </el-form-item>
          <el-form-item label="名称"><el-input v-model="form.name" placeholder="prod-jenkins" /></el-form-item>
        </div>
        <el-form-item label="地址">
          <el-input v-model="form.baseUrl" placeholder="https://jenkins.example.com 或 https://gitlab.example.com" />
        </el-form-item>
        <el-form-item v-if="form.kind === 'jenkins'" label="用户名">
          <el-input v-model="form.username" placeholder="拥有 Overall/Read 权限的账号" />
        </el-form-item>
        <el-form-item :label="form.kind === 'jenkins' ? 'API Token' : 'Personal Access Token'">
          <el-input v-model="form.secret" type="password" show-password :placeholder="editingId ? '留空表示不修改' : '需要 api / read_api 权限'" />
        </el-form-item>
        <div class="form-grid">
          <el-form-item label="校验 TLS 证书"><el-switch v-model="form.verifySsl" /></el-form-item>
          <el-form-item label="启用"><el-switch v-model="form.enabled" /></el-form-item>
        </div>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="save">保存</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="bindVisible" title="配置服务的 CI/CD 对接" width="560px" destroy-on-close>
      <el-form label-position="top">
        <el-form-item label="Jenkins 集成">
          <el-select v-model="bindForm.jenkinsIntegrationId" clearable placeholder="不绑定（使用内置适配器）" style="width: 100%">
            <el-option v-for="i in jenkinsList" :key="i.id" :label="i.name + ' · ' + i.baseUrl" :value="i.id" />
          </el-select>
        </el-form-item>
        <el-form-item label="GitLab 集成">
          <el-select v-model="bindForm.gitlabIntegrationId" clearable placeholder="不绑定" style="width: 100%">
            <el-option v-for="i in gitlabList" :key="i.id" :label="i.name + ' · ' + i.baseUrl" :value="i.id" />
          </el-select>
        </el-form-item>
        <div class="form-grid">
          <el-form-item label="GitLab 项目"><el-input v-model="bindForm.gitlabProject" placeholder="group/app 或数字 ID" /></el-form-item>
          <el-form-item label="默认分支"><el-input v-model="bindForm.defaultBranch" placeholder="master" /></el-form-item>
        </div>
      </el-form>
      <template #footer>
        <el-button @click="bindVisible = false">取消</el-button>
        <el-button type="primary" :loading="saveBind.isPending.value" @click="saveBind.mutate()">保存绑定</el-button>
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

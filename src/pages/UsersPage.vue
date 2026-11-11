<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Role, UserAccount, UserList } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'

const { t } = useI18n()
const auth = useAuthStore()
const qc = useQueryClient()

const roleOptions = computed<{ value: Role; label: string }[]>(() => [
  { value: 'admin', label: t('users.roleAdmin') },
  { value: 'operator', label: t('users.roleOperator') },
  { value: 'approver', label: t('users.roleApprover') },
  { value: 'viewer', label: t('users.roleViewer') },
])

/** 与后端 httpapi.RequireRole / identity.Role 的规则一一对应，改动时要同步。 */
const roleMatrix = computed(() => [
  { role: t('users.roleAdmin'), view: t('users.supported'), write: t('users.supported'), approve: t('users.selfApprove'), users: t('users.supported'), audit: t('users.supported'), desc: t('users.roleAdminDesc') },
  { role: t('users.roleOperator'), view: t('users.supported'), write: t('users.supported'), approve: t('users.notSupported'), users: t('users.notSupported'), audit: t('users.notSupported'), desc: t('users.roleOperatorDesc') },
  { role: t('users.roleApprover'), view: t('users.supported'), write: t('users.notSupported'), approve: t('users.noSelfApprove'), users: t('users.notSupported'), audit: t('users.notSupported'), desc: t('users.roleApproverDesc') },
  { role: t('users.roleViewer'), view: t('users.supported'), write: t('users.notSupported'), approve: t('users.notSupported'), users: t('users.notSupported'), audit: t('users.notSupported'), desc: t('users.roleViewerDesc') },
])

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['users'],
  queryFn: () => request<UserList>('/api/users'),
})
const items = computed(() => data.value?.items ?? [])

const dialogVisible = ref(false)
const editingId = ref('')
const saving = ref(false)
const form = reactive({ email: '', name: '', password: '', role: 'viewer' as Role })

const pwVisible = ref(false)
const pwTarget = ref<UserAccount | null>(null)
const pwSaving = ref(false)
const newPassword = ref('')

const isSelf = (row: UserAccount) => row.id === auth.user?.id
const editingSelf = computed(() => Boolean(editingId.value && editingId.value === auth.user?.id))

// 管理员不能把自己降级：后端也会拒绝，这里提前把选项置灰避免无效提交。
function roleDisabled(role: Role) {
  return Boolean(editingSelf.value && auth.isAdmin && role !== 'admin')
}

function openCreate() {
  editingId.value = ''
  Object.assign(form, { email: '', name: '', password: '', role: 'viewer' })
  dialogVisible.value = true
}

function openEdit(row: UserAccount) {
  editingId.value = row.id
  Object.assign(form, { email: row.email, name: row.name, password: '', role: row.role })
  dialogVisible.value = true
}

async function save() {
  if (!form.email.trim() || !form.name.trim()) { ElMessage.warning(t('users.emailNameRequired')); return }
  if (!editingId.value && form.password.length < 8) { ElMessage.warning(t('users.pwTooShort')); return }
  saving.value = true
  try {
    const body = editingId.value
      ? { email: form.email, name: form.name, role: form.role }
      : { email: form.email, name: form.name, password: form.password, role: form.role }
    await request(editingId.value ? `/api/users/${editingId.value}` : '/api/users', {
      method: editingId.value ? 'PATCH' : 'POST', body,
    })
    ElMessage.success(editingId.value ? t('users.accountUpdated') : t('users.accountCreated'))
    dialogVisible.value = false
    void refetch()
    void qc.invalidateQueries({ queryKey: ['audit'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('users.saveFailed'))
  } finally {
    saving.value = false
  }
}

function openReset(row: UserAccount) {
  if (isSelf(row)) {
    ElMessage.info(t('users.resetSelfHint'))
    return
  }
  pwTarget.value = row
  newPassword.value = ''
  pwVisible.value = true
}

async function submitReset() {
  if (!pwTarget.value) return
  if (newPassword.value.length < 8) { ElMessage.warning(t('users.newPwTooShort')); return }
  pwSaving.value = true
  try {
    await request(`/api/users/${pwTarget.value.id}/password`, {
      method: 'POST', body: { password: newPassword.value },
    })
    ElMessage.success(t('users.pwReset', { name: pwTarget.value.name }))
    pwVisible.value = false
    void qc.invalidateQueries({ queryKey: ['audit'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('users.resetFailed'))
  } finally {
    pwSaving.value = false
  }
}

async function remove(row: UserAccount) {
  try {
    await ElMessageBox.confirm(
      t('users.deleteConfirm', { name: row.name, email: row.email }),
      t('users.deleteTitle'), { type: 'warning', confirmButtonText: t('users.confirmDelete') },
    )
  } catch { return }
  try {
    await request(`/api/users/${row.id}`, { method: 'DELETE' })
    ElMessage.success(t('users.deleted'))
    void refetch()
    void qc.invalidateQueries({ queryKey: ['audit'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('users.deleteFailed'))
  }
}

function roleTag(role: Role) {
  switch (role) {
    case 'admin': return 'danger'
    case 'operator': return 'primary'
    case 'approver': return 'warning'
    default: return 'info'
  }
}

function fmt(value: string) {
  if (!value) return '—'
  const d = new Date(value)
  return Number.isNaN(d.getTime()) ? value : d.toLocaleString('zh-CN', { hour12: false })
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('users.title') }}</h1>
        <p class="page-desc">{{ t('users.desc') }}</p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching" @click="refetch()"><el-icon><Refresh /></el-icon></el-button>
        <el-button type="primary" @click="openCreate"><el-icon><Plus /></el-icon>{{ t('users.newAccount') }}</el-button>
      </div>
    </div>

    <div class="panel role-panel">
      <div class="section-title">{{ t('users.roleMatrixTitle') }}</div>
      <el-table :data="roleMatrix" size="small" class="matrix">
        <el-table-column prop="role" :label="t('users.colRole')" width="100" />
        <el-table-column prop="view" :label="t('users.colView')" width="90" />
        <el-table-column prop="write" :label="t('users.colWrite')" width="100" />
        <el-table-column prop="approve" :label="t('users.colApprove')" width="140" />
        <el-table-column prop="users" :label="t('users.colUsers')" width="100" />
        <el-table-column prop="audit" :label="t('users.colAudit')" width="100" />
        <el-table-column prop="desc" :label="t('users.colDesc')" min-width="220" />
      </el-table>
      <div class="hint">{{ t('users.roleChangeHint') }}</div>
    </div>

    <div class="panel" v-loading="isLoading">
      <el-table :data="items" row-key="id">
        <el-table-column :label="t('users.colName')" min-width="130">
          <template #default="{ row }">
            <span class="cell-main">{{ row.name }}</span>
            <el-tag v-if="isSelf(row)" size="small" effect="plain" class="self">{{ t('users.currentLogin') }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="email" :label="t('users.colEmail')" min-width="210" />
        <el-table-column :label="t('users.colRolePerm')" width="140">
          <template #default="{ row }">
            <el-tag :type="roleTag(row.role)" size="small" effect="light">{{ row.roleLabel }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('users.colCreatedAt')" width="180">
          <template #default="{ row }"><span class="cell-sub">{{ fmt(row.createdAt) }}</span></template>
        </el-table-column>
        <el-table-column :label="t('users.colActions')" width="260" fixed="right">
          <template #default="{ row }">
            <el-button size="small" @click="openEdit(row)">{{ t('users.editPerm') }}</el-button>
            <el-button size="small" :disabled="isSelf(row)" @click="openReset(row)">{{ t('users.resetPassword') }}</el-button>
            <el-button size="small" type="danger" plain :disabled="isSelf(row)" @click="remove(row)">{{ t('users.delete') }}</el-button>
          </template>
        </el-table-column>
        <template #empty><div class="empty">{{ t('users.empty') }}</div></template>
      </el-table>
    </div>

    <el-dialog v-model="dialogVisible" :title="editingId ? t('users.editAccount') : t('users.newAccountTitle')" width="480px" append-to-body>
      <el-form label-width="92px" @submit.prevent="save">
        <el-form-item :label="t('users.email')" required>
          <el-input v-model="form.email" placeholder="name@example.com" autocomplete="off" />
        </el-form-item>
        <el-form-item :label="t('users.name')" required>
          <el-input v-model="form.name" :placeholder="t('users.namePlaceholder')" autocomplete="off" />
        </el-form-item>
        <el-form-item v-if="!editingId" :label="t('users.initPassword')" required>
          <el-input v-model="form.password" type="password" show-password autocomplete="new-password" :placeholder="t('users.pwPlaceholder')" />
        </el-form-item>
        <el-form-item :label="t('users.rolePerm')" required>
          <el-select v-model="form.role" style="width: 100%">
            <el-option
              v-for="opt in roleOptions" :key="opt.value"
              :label="opt.label" :value="opt.value" :disabled="roleDisabled(opt.value)"
            />
          </el-select>
        </el-form-item>
      </el-form>
      <div v-if="editingSelf && auth.isAdmin" class="hint">
        {{ t('users.selfDowngradeHint') }}
      </div>
      <template #footer>
        <el-button @click="dialogVisible = false">{{ t('users.cancel') }}</el-button>
        <el-button type="primary" :loading="saving" @click="save">{{ t('users.save') }}</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="pwVisible" :title="t('users.resetTitle')" width="420px" append-to-body>
      <p class="hint">{{ t('users.resetTarget', { name: pwTarget?.name, email: pwTarget?.email }) }}<br />{{ t('users.resetHint') }}</p>
      <el-input v-model="newPassword" type="password" show-password :placeholder="t('users.newPwPlaceholder')" />
      <template #footer>
        <el-button @click="pwVisible = false">{{ t('users.cancel') }}</el-button>
        <el-button type="primary" :loading="pwSaving" @click="submitReset">{{ t('users.confirmReset') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.page { padding: 4px 0; }
.page-head { display: flex; align-items: flex-start; justify-content: space-between; margin-bottom: 18px; }
.page-title { margin: 0; font-size: 22px; font-weight: 650; }
.page-desc { margin: 6px 0 0; color: var(--ink-3, #8a94a6); font-size: 13px; }
.page-actions { display: flex; gap: 8px; }
.panel {
  background: #fff; border: 1px solid var(--line, #e8edf4);
  border-radius: 10px; margin-bottom: 18px; overflow: hidden;
}
.role-panel { padding: 16px 18px 12px; }
.section-title { font-size: 14px; font-weight: 600; margin-bottom: 12px; }
.matrix { --el-table-border-color: #eef2f7; }
.hint { color: var(--ink-3, #8a94a6); font-size: 12px; line-height: 1.7; margin-top: 10px; }
.cell-main { font-weight: 550; }
.cell-sub { color: var(--ink-3, #8a94a6); font-size: 12px; }
.self { margin-left: 8px; }
.empty { padding: 26px; text-align: center; color: var(--ink-3, #8a94a6); }
</style>

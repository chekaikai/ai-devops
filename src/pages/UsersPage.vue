<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { request } from '@/lib/api'
import type { Role, UserAccount, UserList } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'

const auth = useAuthStore()
const qc = useQueryClient()

const roleOptions: { value: Role; label: string }[] = [
  { value: 'admin', label: '管理员' },
  { value: 'operator', label: '运维' },
  { value: 'approver', label: '审批人' },
  { value: 'viewer', label: '只读' },
]

/** 与后端 httpapi.RequireRole / identity.Role 的规则一一对应，改动时要同步。 */
const roleMatrix = [
  { role: '管理员', view: '支持', write: '支持', approve: '支持（可自审）', users: '支持', audit: '支持', desc: '平台全部权限，可维护账号与分配角色' },
  { role: '运维', view: '支持', write: '支持', approve: '不支持', users: '不支持', audit: '不支持', desc: '主机 / 发布 / 配置 / 集成 / 监控 / K8s 的增删改' },
  { role: '审批人', view: '支持', write: '不支持', approve: '支持（不可自审）', users: '不支持', audit: '不支持', desc: '只负责发布单审批，受职责分离约束' },
  { role: '只读', view: '支持', write: '不支持', approve: '不支持', users: '不支持', audit: '不支持', desc: '仅查看，不能发起任何变更' },
]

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
  if (!form.email.trim() || !form.name.trim()) { ElMessage.warning('请填写邮箱和姓名'); return }
  if (!editingId.value && form.password.length < 8) { ElMessage.warning('初始密码至少 8 个字符'); return }
  saving.value = true
  try {
    const body = editingId.value
      ? { email: form.email, name: form.name, role: form.role }
      : { email: form.email, name: form.name, password: form.password, role: form.role }
    await request(editingId.value ? `/api/users/${editingId.value}` : '/api/users', {
      method: editingId.value ? 'PATCH' : 'POST', body,
    })
    ElMessage.success(editingId.value ? '账号已更新' : '账号已创建')
    dialogVisible.value = false
    void refetch()
    void qc.invalidateQueries({ queryKey: ['audit'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '保存失败')
  } finally {
    saving.value = false
  }
}

function openReset(row: UserAccount) {
  if (isSelf(row)) {
    ElMessage.info('修改自己的密码请用右上角头像菜单里的「修改我的密码」')
    return
  }
  pwTarget.value = row
  newPassword.value = ''
  pwVisible.value = true
}

async function submitReset() {
  if (!pwTarget.value) return
  if (newPassword.value.length < 8) { ElMessage.warning('新密码至少 8 个字符'); return }
  pwSaving.value = true
  try {
    await request(`/api/users/${pwTarget.value.id}/password`, {
      method: 'POST', body: { password: newPassword.value },
    })
    ElMessage.success(`已重置 ${pwTarget.value.name} 的密码，该账号需重新登录`)
    pwVisible.value = false
    void qc.invalidateQueries({ queryKey: ['audit'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '重置失败')
  } finally {
    pwSaving.value = false
  }
}

async function remove(row: UserAccount) {
  try {
    await ElMessageBox.confirm(
      `确认删除账号「${row.name}（${row.email}）」？删除后该账号立即无法登录，历史操作审计仍会保留。`,
      '删除账号', { type: 'warning', confirmButtonText: '确认删除' },
    )
  } catch { return }
  try {
    await request(`/api/users/${row.id}`, { method: 'DELETE' })
    ElMessage.success('已删除')
    void refetch()
    void qc.invalidateQueries({ queryKey: ['audit'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '删除失败')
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
        <h1 class="page-title">用户与权限</h1>
        <p class="page-desc">创建账号、修改资料、分配角色、重置密码。所有变更都会写入操作审计。</p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching" @click="refetch()"><el-icon><Refresh /></el-icon></el-button>
        <el-button type="primary" @click="openCreate"><el-icon><Plus /></el-icon>新建账号</el-button>
      </div>
    </div>

    <div class="panel role-panel">
      <div class="section-title">角色权限对照</div>
      <el-table :data="roleMatrix" size="small" class="matrix">
        <el-table-column prop="role" label="角色" width="100" />
        <el-table-column prop="view" label="查看" width="90" />
        <el-table-column prop="write" label="变更操作" width="100" />
        <el-table-column prop="approve" label="审批" width="140" />
        <el-table-column prop="users" label="用户管理" width="100" />
        <el-table-column prop="audit" label="操作审计" width="100" />
        <el-table-column prop="desc" label="说明" min-width="220" />
      </el-table>
      <div class="hint">角色变更后该账号的全部会话立即失效，需重新登录；系统始终保留至少一个管理员。</div>
    </div>

    <div class="panel" v-loading="isLoading">
      <el-table :data="items" row-key="id">
        <el-table-column label="姓名" min-width="130">
          <template #default="{ row }">
            <span class="cell-main">{{ row.name }}</span>
            <el-tag v-if="isSelf(row)" size="small" effect="plain" class="self">当前登录</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="email" label="登录邮箱" min-width="210" />
        <el-table-column label="角色 / 权限" width="140">
          <template #default="{ row }">
            <el-tag :type="roleTag(row.role)" size="small" effect="light">{{ row.roleLabel }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column label="创建时间" width="180">
          <template #default="{ row }"><span class="cell-sub">{{ fmt(row.createdAt) }}</span></template>
        </el-table-column>
        <el-table-column label="操作" width="260" fixed="right">
          <template #default="{ row }">
            <el-button size="small" @click="openEdit(row)">编辑 / 分配权限</el-button>
            <el-button size="small" :disabled="isSelf(row)" @click="openReset(row)">重置密码</el-button>
            <el-button size="small" type="danger" plain :disabled="isSelf(row)" @click="remove(row)">删除</el-button>
          </template>
        </el-table-column>
        <template #empty><div class="empty">暂无账号</div></template>
      </el-table>
    </div>

    <el-dialog v-model="dialogVisible" :title="editingId ? '编辑账号与权限' : '新建账号'" width="480px" append-to-body>
      <el-form label-width="92px" @submit.prevent="save">
        <el-form-item label="登录邮箱" required>
          <el-input v-model="form.email" placeholder="name@example.com" autocomplete="off" />
        </el-form-item>
        <el-form-item label="姓名" required>
          <el-input v-model="form.name" placeholder="显示名" autocomplete="off" />
        </el-form-item>
        <el-form-item v-if="!editingId" label="初始密码" required>
          <el-input v-model="form.password" type="password" show-password autocomplete="new-password" placeholder="至少 8 个字符" />
        </el-form-item>
        <el-form-item label="角色 / 权限" required>
          <el-select v-model="form.role" style="width: 100%">
            <el-option
              v-for="opt in roleOptions" :key="opt.value"
              :label="opt.label" :value="opt.value" :disabled="roleDisabled(opt.value)"
            />
          </el-select>
        </el-form-item>
      </el-form>
      <div v-if="editingSelf && auth.isAdmin" class="hint">
        不能取消自己的管理员权限；如需改自己的密码，请用右上角头像菜单。
      </div>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="save">保存</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="pwVisible" title="重置登录密码" width="420px" append-to-body>
      <p class="hint">目标账号：{{ pwTarget?.name }}（{{ pwTarget?.email }}）<br />重置后该账号的全部会话立即失效，需重新登录。</p>
      <el-input v-model="newPassword" type="password" show-password placeholder="新密码，至少 8 个字符" />
      <template #footer>
        <el-button @click="pwVisible = false">取消</el-button>
        <el-button type="primary" :loading="pwSaving" @click="submitReset">确认重置</el-button>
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

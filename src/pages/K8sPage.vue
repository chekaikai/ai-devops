<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { request } from '@/lib/api'
import type { K8sCluster, K8sSummary } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'

const auth = useAuthStore()
const qc = useQueryClient()
const dialogVisible = ref(false)
const editingId = ref('')
const saving = ref(false)
const testingId = ref('')
const activeId = ref('')
const namespace = ref('')
const activeTab = ref('deployments')

const form = reactive({
  name: '', apiServer: '', authType: 'token' as 'token' | 'kubeconfig',
  token: '', kubeconfig: '', caCert: '', skipTlsVerify: false,
  defaultNamespace: 'default', enabled: true,
})

const { data, isLoading, refetch } = useQuery({
  queryKey: ['k8s-clusters'],
  queryFn: () => request<{ items: K8sCluster[] }>('/api/k8s'),
})

watch(data, (value) => {
  if (!activeId.value && value?.items.length) activeId.value = value.items[0].id
}, { immediate: true })

const { data: summary, isFetching, refetch: refetchSummary } = useQuery({
  queryKey: ['k8s-summary', activeId, namespace],
  queryFn: () => {
    const params = namespace.value ? `?namespace=${encodeURIComponent(namespace.value)}` : ''
    return request<{ summary: K8sSummary }>(`/api/k8s/${activeId.value}/summary${params}`)
  },
  enabled: computed(() => Boolean(activeId.value)),
  refetchInterval: 30_000,
})

const activeCluster = computed(() => data.value?.items.find((c) => c.id === activeId.value))
const namespaces = computed(() => summary.value?.summary.namespaces.map((n) => n.name) ?? [])

function openCreate() {
  editingId.value = ''
  Object.assign(form, { name: '', apiServer: '', authType: 'token', token: '', kubeconfig: '', caCert: '', skipTlsVerify: false, defaultNamespace: 'default', enabled: true })
  dialogVisible.value = true
}

function openEdit(row: K8sCluster) {
  editingId.value = row.id
  Object.assign(form, {
    name: row.name, apiServer: row.apiServer, authType: row.authType, token: '', kubeconfig: '',
    caCert: '', skipTlsVerify: row.skipTlsVerify, defaultNamespace: row.defaultNamespace, enabled: row.enabled,
  })
  dialogVisible.value = true
}

async function save() {
  if (!form.name.trim()) { ElMessage.warning('请填写集群名称'); return }
  if (form.authType === 'token' && (!form.apiServer.trim() || (!editingId.value && !form.token.trim()))) {
    ElMessage.warning('Token 认证需要 API Server 地址与 Token'); return
  }
  if (form.authType === 'kubeconfig' && !editingId.value && !form.kubeconfig.trim()) {
    ElMessage.warning('请粘贴 kubeconfig 内容'); return
  }
  saving.value = true
  try {
    await request(editingId.value ? `/api/k8s/${editingId.value}` : '/api/k8s', {
      method: editingId.value ? 'PATCH' : 'POST', body: { ...form },
    })
    ElMessage.success('集群配置已保存')
    dialogVisible.value = false
    qc.invalidateQueries({ queryKey: ['k8s-clusters'] })
    refetch()
  } catch (e) { ElMessage.error(e instanceof Error ? e.message : '保存失败') }
  finally { saving.value = false }
}

async function test(row: K8sCluster) {
  testingId.value = row.id
  try {
    const res = await request<{ result: { ok: boolean; message: string; version: string; latencyMs: number } }>(`/api/k8s/${row.id}/test`, { method: 'POST' })
    res.result.ok ? ElMessage.success(`${res.result.message} · ${res.result.version}`) : ElMessage.warning(res.result.message)
    refetch()
  } catch (e) { ElMessage.error(e instanceof Error ? e.message : '测试失败') }
  finally { testingId.value = '' }
}

async function remove(row: K8sCluster) {
  try { await ElMessageBox.confirm(`确认删除集群「${row.name}」？`, '删除集群', { type: 'warning' }) } catch { return }
  try {
    await request(`/api/k8s/${row.id}`, { method: 'DELETE' })
    if (activeId.value === row.id) activeId.value = ''
    ElMessage.success('已删除')
    refetch()
  } catch (e) { ElMessage.error(e instanceof Error ? e.message : '删除失败') }
}

async function scale(row: { name: string; namespace: string; replicas: number }) {
  try {
    const { value } = await ElMessageBox.prompt(`调整 ${row.namespace}/${row.name} 的副本数`, '扩缩容', {
      inputValue: String(row.replicas), inputPattern: /^\d{1,3}$/, inputErrorMessage: '请输入 0-200 的整数',
    })
    const replicas = Number(value)
    if (replicas > 200) { ElMessage.warning('副本数不能超过 200'); return }
    await request(`/api/k8s/${activeId.value}/deployments/${encodeURIComponent(row.name)}/scale`, {
      method: 'POST', body: { namespace: row.namespace, replicas },
    })
    ElMessage.success(`已调整为 ${replicas} 副本`)
    refetchSummary()
  } catch (e) {
    if (e instanceof Error && e.message) ElMessage.error(e.message)
  }
}

async function restart(row: { name: string; namespace: string }) {
  try {
    await ElMessageBox.confirm(`将触发 ${row.namespace}/${row.name} 的滚动重启（更新 template annotation）。`, '滚动重启', { type: 'warning' })
  } catch { return }
  try {
    await request(`/api/k8s/${activeId.value}/deployments/${encodeURIComponent(row.name)}/restart`, {
      method: 'POST', body: { namespace: row.namespace },
    })
    ElMessage.success('已触发滚动重启')
    refetchSummary()
  } catch (e) { ElMessage.error(e instanceof Error ? e.message : '操作失败') }
}

function phaseType(phase: string) {
  if (phase === 'Running') return 'success'
  if (phase === 'Pending') return 'warning'
  return 'danger'
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">K8s 集群管理</h1>
        <p class="page-desc">纳管多集群，查看节点 / 工作负载 / Pod / 事件，受控执行扩缩容与滚动重启</p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching" @click="refetchSummary()"><el-icon><Refresh /></el-icon></el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate"><el-icon><Plus /></el-icon>添加集群</el-button>
      </div>
    </div>

    <div class="grid-layout">
      <div class="panel cluster-list" v-loading="isLoading">
        <div class="panel-title">集群列表</div>
        <div
          v-for="c in data?.items ?? []"
          :key="c.id"
          class="cluster-item"
          :class="{ active: activeId === c.id }"
          @click="activeId = c.id"
        >
          <div class="cluster-name">
            <span class="dot" :class="c.lastStatus === 'ok' ? 'ok' : c.lastStatus === 'failed' ? 'bad' : 'idle'"></span>
            {{ c.name }}
          </div>
          <div class="cluster-sub mono">{{ c.apiServer || 'kubeconfig 内置地址' }}</div>
          <div class="cluster-tags">
            <el-tag size="small" effect="plain">{{ c.authType }}</el-tag>
            <el-tag size="small" :type="c.enabled ? 'success' : 'info'" effect="plain">{{ c.enabled ? '启用' : '停用' }}</el-tag>
          </div>
          <div v-if="c.lastError" class="cluster-err" :title="c.lastError">{{ c.lastError }}</div>
          <div v-if="auth.canWrite" class="cluster-ops" @click.stop>
            <el-button size="small" text type="primary" :loading="testingId === c.id" @click="test(c)">测试</el-button>
            <el-button size="small" text @click="openEdit(c)">编辑</el-button>
            <el-button size="small" text type="danger" @click="remove(c)">删除</el-button>
          </div>
        </div>
        <div v-if="!data?.items.length" class="empty">还没有集群，点击「添加集群」粘贴 Token 或 kubeconfig</div>
      </div>

      <div class="panel detail" v-loading="isFetching">
        <template v-if="activeCluster">
          <div class="panel-title">
            <span>{{ activeCluster.name }} · 集群概览</span>
            <el-select v-model="namespace" clearable filterable placeholder="全部命名空间" size="small" style="width: 190px">
              <el-option v-for="ns in namespaces" :key="ns" :label="ns" :value="ns" />
            </el-select>
          </div>

          <el-alert v-if="summary?.summary.warnings.length" type="warning" :closable="false" show-icon class="warn-box">
            <template #title>部分资源读取受限（{{ summary.summary.warnings.length }} 项）</template>
            <template #default>
              <div v-for="(w, i) in summary.summary.warnings.slice(0, 3)" :key="i" class="tiny">{{ w }}</div>
            </template>
          </el-alert>

          <div class="mini-stats">
            <div><span>节点</span><strong>{{ summary?.summary.nodes.length ?? 0 }}</strong></div>
            <div><span>命名空间</span><strong>{{ namespaces.length }}</strong></div>
            <div><span>Deployment</span><strong>{{ summary?.summary.deployments.length ?? 0 }}</strong></div>
            <div><span>Pod</span><strong>{{ summary?.summary.pods.length ?? 0 }}</strong></div>
          </div>

          <el-tabs v-model="activeTab">
            <el-tab-pane label="工作负载" name="deployments">
              <el-table :data="summary?.summary.deployments ?? []" size="small" max-height="380">
                <el-table-column prop="name" label="名称" min-width="150" />
                <el-table-column prop="namespace" label="命名空间" width="130" />
                <el-table-column label="副本" width="110">
                  <template #default="{ row }">
                    <span :class="row.readyReplicas < row.replicas ? 'crit' : 'ok'">{{ row.readyReplicas }}/{{ row.replicas }}</span>
                  </template>
                </el-table-column>
                <el-table-column label="镜像" min-width="200"><template #default="{ row }"><span class="mono tiny">{{ row.image }}</span></template></el-table-column>
                <el-table-column label="状态" width="120">
                  <template #default="{ row }"><el-tag size="small" :type="row.status === 'Available' ? 'success' : 'warning'" effect="plain">{{ row.status }}</el-tag></template>
                </el-table-column>
                <el-table-column v-if="auth.canWrite" label="操作" width="160" fixed="right">
                  <template #default="{ row }">
                    <el-button size="small" text type="primary" @click="scale(row)">扩缩容</el-button>
                    <el-button size="small" text @click="restart(row)">重启</el-button>
                  </template>
                </el-table-column>
                <template #empty><div class="empty tiny">无工作负载或权限不足</div></template>
              </el-table>
            </el-tab-pane>

            <el-tab-pane label="Pod" name="pods">
              <el-table :data="summary?.summary.pods ?? []" size="small" max-height="380">
                <el-table-column prop="name" label="名称" min-width="210"><template #default="{ row }"><span class="mono">{{ row.name }}</span></template></el-table-column>
                <el-table-column prop="namespace" label="命名空间" width="120" />
                <el-table-column prop="node" label="节点" width="150" />
                <el-table-column label="状态" width="110"><template #default="{ row }"><el-tag size="small" :type="phaseType(row.phase)" effect="plain">{{ row.phase }}</el-tag></template></el-table-column>
                <el-table-column prop="ready" label="就绪" width="80" />
                <el-table-column prop="restarts" label="重启" width="80" />
                <template #empty><div class="empty tiny">无 Pod</div></template>
              </el-table>
            </el-tab-pane>

            <el-tab-pane label="节点" name="nodes">
              <el-table :data="summary?.summary.nodes ?? []" size="small" max-height="380">
                <el-table-column prop="name" label="节点" min-width="180" />
                <el-table-column label="状态" width="100"><template #default="{ row }"><el-tag size="small" :type="row.status === 'Ready' ? 'success' : 'danger'" effect="plain">{{ row.status }}</el-tag></template></el-table-column>
                <el-table-column label="角色" width="140"><template #default="{ row }">{{ row.roles.join(', ') }}</template></el-table-column>
                <el-table-column prop="internalIp" label="内网 IP" width="140" />
                <el-table-column prop="cpu" label="CPU" width="80" />
                <el-table-column prop="memory" label="内存" width="110" />
                <el-table-column prop="version" label="版本" min-width="130" />
                <template #empty><div class="empty tiny">无节点数据（通常需要 cluster 级 RBAC）</div></template>
              </el-table>
            </el-tab-pane>

            <el-tab-pane label="事件" name="events">
              <el-table :data="summary?.summary.events ?? []" size="small" max-height="380">
                <el-table-column label="类型" width="90"><template #default="{ row }"><el-tag size="small" :type="row.type === 'Warning' ? 'warning' : 'info'" effect="plain">{{ row.type }}</el-tag></template></el-table-column>
                <el-table-column prop="reason" label="原因" width="140" />
                <el-table-column prop="name" label="对象" min-width="160" />
                <el-table-column prop="message" label="消息" min-width="260" show-overflow-tooltip />
                <el-table-column prop="lastSeen" label="时间" width="170" />
                <template #empty><div class="empty tiny">近期无事件</div></template>
              </el-table>
            </el-tab-pane>
          </el-tabs>
        </template>
        <div v-else class="empty">从左侧选择一个集群查看详情</div>
      </div>
    </div>

    <el-dialog v-model="dialogVisible" :title="editingId ? '编辑集群' : '添加 K8s 集群'" width="600px" destroy-on-close>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item label="集群名称"><el-input v-model="form.name" placeholder="prod-shanghai" /></el-form-item>
          <el-form-item label="认证方式">
            <el-select v-model="form.authType" style="width: 100%">
              <el-option label="ServiceAccount Token" value="token" />
              <el-option label="粘贴 kubeconfig" value="kubeconfig" />
            </el-select>
          </el-form-item>
        </div>
        <el-form-item v-if="form.authType === 'token'" label="API Server 地址">
          <el-input v-model="form.apiServer" placeholder="https://10.0.0.1:6443" />
        </el-form-item>
        <el-form-item v-if="form.authType === 'token'" label="ServiceAccount Token">
          <el-input v-model="form.token" type="textarea" :rows="3" :placeholder="editingId ? '留空表示不修改' : '需要能读取 nodes / pods / deployments 的 RBAC 权限'" />
        </el-form-item>
        <el-form-item v-else label="kubeconfig 内容">
          <el-input v-model="form.kubeconfig" type="textarea" :rows="7" class="mono" :placeholder="editingId ? '留空表示不修改' : 'apiVersion: v1\nclusters: ...\nusers: ...'" />
          <div class="tiny muted">仅支持 token 型 kubeconfig；客户端证书认证请改用 ServiceAccount Token。</div>
        </el-form-item>
        <div class="form-grid">
          <el-form-item label="默认命名空间"><el-input v-model="form.defaultNamespace" placeholder="default" /></el-form-item>
          <el-form-item label="跳过 TLS 校验（内网自签）"><el-switch v-model="form.skipTlsVerify" /></el-form-item>
        </div>
        <el-form-item label="启用"><el-switch v-model="form.enabled" /></el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="save">保存</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.grid-layout { display: grid; grid-template-columns: 270px 1fr; gap: 14px; align-items: start; }
@media (max-width: 1100px) { .grid-layout { grid-template-columns: 1fr; } }
.cluster-item { border: 1px solid var(--line); border-radius: 9px; padding: 10px 12px; margin-bottom: 9px; cursor: pointer; transition: border-color .12s, background .12s; }
.cluster-item:hover { border-color: #a9c4f5; }
.cluster-item.active { border-color: var(--brand); background: var(--brand-soft); }
.cluster-name { display: flex; align-items: center; gap: 7px; font-weight: 600; font-size: 13px; }
.dot { width: 7px; height: 7px; border-radius: 50%; }
.dot.ok { background: #3ecf8e; } .dot.bad { background: #f2637b; } .dot.idle { background: #9aa9bd; }
.cluster-sub { color: var(--ink-3); font-size: 11px; margin: 4px 0 6px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.cluster-tags { display: flex; gap: 6px; }
.cluster-err { font-size: 10px; color: #d03050; margin-top: 6px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.cluster-ops { margin-top: 6px; margin-left: -8px; }
.warn-box { margin-bottom: 12px; }
.mini-stats { display: grid; grid-template-columns: repeat(4, 1fr); gap: 10px; margin-bottom: 12px; }
.mini-stats > div { border: 1px solid var(--line); border-radius: 8px; padding: 8px 12px; display: flex; flex-direction: column; }
.mini-stats span { font-size: 11px; color: var(--ink-3); }
.mini-stats strong { font-size: 19px; }
.form-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 14px; }
.ok { color: #2eae72; } .crit { color: #d03050; }
</style>

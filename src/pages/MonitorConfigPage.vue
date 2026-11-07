<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useRouter } from 'vue-router'
import { request } from '@/lib/api'
import type { Datasource, MonitorPanel, MetricSeries } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'

const auth = useAuthStore()
const router = useRouter()
const qc = useQueryClient()

const dsVisible = ref(false)
const panelVisible = ref(false)
const editingDs = ref('')
const editingPanel = ref('')
const saving = ref(false)
const testingId = ref('')

const dsForm = reactive({ name: '', baseUrl: '', authType: 'none', username: '', secret: '', isDefault: true, enabled: true })
const panelForm = reactive({ datasourceId: '', title: '', query: '', unit: '', kind: 'line', span: 1, sort: 0, warn: 0, crit: 0 })

const { data: dsData, isLoading, refetch } = useQuery({
  queryKey: ['prom-datasources'],
  queryFn: () => request<{ items: Datasource[] }>('/api/monitoring/datasources'),
})
const { data: panelData } = useQuery({
  queryKey: ['monitor-panels'],
  queryFn: () => request<{ items: MonitorPanel[] }>('/api/monitoring/panels'),
})

// PromQL 试跑：填完表达式先验证有数据，再存成面板。
const tryDsId = ref('')
const tryExpr = ref('up')
const tryResult = ref<MetricSeries[] | null>(null)
const trying = ref(false)
const tryError = ref('')

async function runQuery() {
  if (!tryExpr.value.trim()) return
  trying.value = true
  tryError.value = ''
  tryResult.value = null
  try {
    const params = new URLSearchParams({ query: tryExpr.value, mode: 'range' })
    if (tryDsId.value) params.set('datasourceId', tryDsId.value)
    const res = await request<{ items: MetricSeries[] }>(`/api/monitoring/query?${params}`)
    tryResult.value = res.items
    ElMessage.success(`查询成功，返回 ${res.items.length} 条时间序列`)
  } catch (e) {
    tryError.value = e instanceof Error ? e.message : '查询失败'
  } finally {
    trying.value = false
  }
}

function openDs(row?: Datasource) {
  editingDs.value = row?.id ?? ''
  Object.assign(dsForm, row
    ? { name: row.name, baseUrl: row.baseUrl, authType: row.authType, username: row.username, secret: '', isDefault: row.isDefault, enabled: row.enabled }
    : { name: '', baseUrl: '', authType: 'none', username: '', secret: '', isDefault: true, enabled: true })
  dsVisible.value = true
}

async function saveDs() {
  if (!dsForm.name.trim() || !dsForm.baseUrl.trim()) {
    ElMessage.warning('请填写名称与 Prometheus 地址')
    return
  }
  saving.value = true
  try {
    await request(editingDs.value ? `/api/monitoring/datasources/${editingDs.value}` : '/api/monitoring/datasources', {
      method: editingDs.value ? 'PATCH' : 'POST', body: { ...dsForm },
    })
    ElMessage.success('数据源已保存')
    dsVisible.value = false
    qc.invalidateQueries({ queryKey: ['prom-datasources'] })
    refetch()
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '保存失败')
  } finally {
    saving.value = false
  }
}

async function testDs(row: Datasource) {
  testingId.value = row.id
  try {
    const res = await request<{ result: { ok: boolean; message: string; latencyMs: number } }>(`/api/monitoring/datasources/${row.id}/test`, { method: 'POST' })
    res.result.ok ? ElMessage.success(res.result.message) : ElMessage.warning(res.result.message)
    refetch()
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '测试失败')
  } finally {
    testingId.value = ''
  }
}

async function removeDs(row: Datasource) {
  try {
    await ElMessageBox.confirm(`删除「${row.name}」会同时删除它下面的 ${row.panelCount} 个面板。`, '删除数据源', { type: 'warning' })
  } catch { return }
  try {
    await request(`/api/monitoring/datasources/${row.id}`, { method: 'DELETE' })
    ElMessage.success('已删除')
    qc.invalidateQueries({ queryKey: ['prom-datasources'] })
    qc.invalidateQueries({ queryKey: ['monitor-panels'] })
    refetch()
  } catch (e) { ElMessage.error(e instanceof Error ? e.message : '删除失败') }
}

function openPanel(row?: MonitorPanel) {
  editingPanel.value = row?.id ?? ''
  Object.assign(panelForm, row
    ? { ...row }
    : {
        datasourceId: dsData.value?.items[0]?.id ?? '', title: '', query: '', unit: '',
        kind: 'line', span: 1, sort: (panelData.value?.items.length ?? 0) + 1, warn: 0, crit: 0,
      })
  panelVisible.value = true
}

async function savePanel() {
  if (!panelForm.datasourceId || !panelForm.title.trim() || !panelForm.query.trim()) {
    ElMessage.warning('请填写数据源、标题与 PromQL 表达式')
    return
  }
  saving.value = true
  try {
    const body = {
      datasourceId: panelForm.datasourceId, title: panelForm.title, query: panelForm.query,
      unit: panelForm.unit, kind: panelForm.kind, span: panelForm.span,
      sort: panelForm.sort, warn: panelForm.warn, crit: panelForm.crit,
    }
    await request(editingPanel.value ? `/api/monitoring/panels/${editingPanel.value}` : '/api/monitoring/panels', {
      method: editingPanel.value ? 'PATCH' : 'POST', body,
    })
    ElMessage.success('面板已保存')
    panelVisible.value = false
    qc.invalidateQueries({ queryKey: ['monitor-panels'] })
  } catch (e) { ElMessage.error(e instanceof Error ? e.message : '保存失败') }
  finally { saving.value = false }
}

async function removePanel(row: MonitorPanel) {
  try {
    await request(`/api/monitoring/panels/${row.id}`, { method: 'DELETE' })
    ElMessage.success('已删除')
    qc.invalidateQueries({ queryKey: ['monitor-panels'] })
  } catch (e) { ElMessage.error(e instanceof Error ? e.message : '删除失败') }
}

const dsName = (id: string) => dsData.value?.items.find((d) => d.id === id)?.name ?? '—'
const previewPoints = computed(() => tryResult.value?.[0]?.points ?? [])
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">自定义监控</h1>
        <p class="page-desc">填入 Prometheus 地址即可查询数据、编排面板，并自动出现在监控大屏上</p>
      </div>
      <div class="page-actions">
        <el-button @click="router.push('/monitor')"><el-icon><DataLine /></el-icon>查看大屏</el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openDs()"><el-icon><Plus /></el-icon>新增数据源</el-button>
      </div>
    </div>

    <div class="grid-2">
      <div class="panel" v-loading="isLoading">
        <div class="panel-title">Prometheus 数据源</div>
        <el-table :data="dsData?.items ?? []" row-key="id" size="small">
          <el-table-column label="名称 / 地址" min-width="190">
            <template #default="{ row }">
              <div class="cell-main">{{ row.name }} <el-tag v-if="row.isDefault" size="small" type="primary" effect="plain">默认</el-tag></div>
              <div class="cell-sub mono">{{ row.baseUrl }}</div>
            </template>
          </el-table-column>
          <el-table-column label="状态" width="100">
            <template #default="{ row }">
              <el-tag size="small" :type="row.lastStatus === 'ok' ? 'success' : row.lastStatus === 'failed' ? 'danger' : 'info'" effect="light">{{ row.lastStatus }}</el-tag>
            </template>
          </el-table-column>
          <el-table-column label="面板" width="60"><template #default="{ row }">{{ row.panelCount }}</template></el-table-column>
          <el-table-column label="操作" width="180" fixed="right">
            <template #default="{ row }">
              <el-button size="small" text type="primary" :loading="testingId === row.id" @click="testDs(row)">测试</el-button>
              <el-button v-if="auth.canWrite" size="small" text @click="openDs(row)">编辑</el-button>
              <el-button v-if="auth.canWrite" size="small" text type="danger" @click="removeDs(row)">删除</el-button>
            </template>
          </el-table-column>
          <template #empty><div class="empty">还没有数据源，先填一个 Prometheus 地址</div></template>
        </el-table>
      </div>

      <div class="panel">
        <div class="panel-title">
          <span>PromQL 试跑</span>
          <span class="tiny muted">验证表达式有数据后再存成面板</span>
        </div>
        <div class="try-row">
          <el-select v-model="tryDsId" clearable placeholder="默认数据源" style="width: 160px">
            <el-option v-for="d in dsData?.items ?? []" :key="d.id" :label="d.name" :value="d.id" />
          </el-select>
          <el-input v-model="tryExpr" placeholder="up{job='node'}" class="mono" @keyup.enter="runQuery" />
          <el-button type="primary" :loading="trying" @click="runQuery">执行</el-button>
        </div>
        <el-alert v-if="tryError" type="error" :title="tryError" :closable="false" show-icon class="try-alert" />
        <div v-else-if="tryResult" class="try-result">
          <div class="tiny muted">返回 {{ tryResult.length }} 条序列 · 首个序列 {{ previewPoints.length }} 个点</div>
          <div v-for="(s, idx) in tryResult.slice(0, 4)" :key="idx" class="series-line">
            <span class="mono">{{ Object.entries(s.labels).map(([k, v]) => k + '=' + v).join(', ') || '(scalar)' }}</span>
            <strong>{{ s.value.toFixed(2) }}</strong>
          </div>
          <div v-if="!tryResult.length" class="empty">表达式执行成功，但没有返回数据</div>
        </div>
        <div v-else class="empty">输入表达式并点击执行</div>
      </div>
    </div>

    <div class="panel">
      <div class="panel-title">
        <span>监控面板（大屏按此顺序渲染）</span>
        <el-button v-if="auth.canWrite" size="small" type="primary" plain @click="openPanel()"><el-icon><Plus /></el-icon>新增面板</el-button>
      </div>
      <el-table :data="panelData?.items ?? []" row-key="id" size="small">
        <el-table-column prop="sort" label="排序" width="70" />
        <el-table-column prop="title" label="标题" min-width="140" />
        <el-table-column label="数据源" min-width="130"><template #default="{ row }">{{ dsName(row.datasourceId) }}</template></el-table-column>
        <el-table-column label="PromQL" min-width="240"><template #default="{ row }"><span class="mono tiny">{{ row.query }}</span></template></el-table-column>
        <el-table-column label="告警阈值" width="150">
          <template #default="{ row }"><span class="tiny muted">警告 {{ row.warn || '—' }} / 严重 {{ row.crit || '—' }}</span></template>
        </el-table-column>
        <el-table-column label="操作" width="130" fixed="right">
          <template #default="{ row }">
            <el-button v-if="auth.canWrite" size="small" text @click="openPanel(row)">编辑</el-button>
            <el-button v-if="auth.canWrite" size="small" text type="danger" @click="removePanel(row)">删除</el-button>
          </template>
        </el-table-column>
        <template #empty><div class="empty">还没有面板，添加一个后即可在监控大屏看到实时曲线</div></template>
      </el-table>
    </div>

    <el-dialog v-model="dsVisible" :title="editingDs ? '编辑数据源' : '新增 Prometheus 数据源'" width="520px" destroy-on-close>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item label="名称"><el-input v-model="dsForm.name" placeholder="prod-prometheus" /></el-form-item>
          <el-form-item label="认证方式">
            <el-select v-model="dsForm.authType" style="width: 100%">
              <el-option label="无认证" value="none" />
              <el-option label="Basic" value="basic" />
              <el-option label="Bearer Token" value="bearer" />
            </el-select>
          </el-form-item>
        </div>
        <el-form-item label="Prometheus 地址">
          <el-input v-model="dsForm.baseUrl" placeholder="http://10.0.0.9:9090（不带协议会自动补 http://）" />
        </el-form-item>
        <template v-if="dsForm.authType !== 'none'">
          <el-form-item v-if="dsForm.authType === 'basic'" label="用户名"><el-input v-model="dsForm.username" /></el-form-item>
          <el-form-item :label="dsForm.authType === 'basic' ? '密码' : 'Bearer Token'">
            <el-input v-model="dsForm.secret" type="password" show-password :placeholder="editingDs ? '留空表示不修改' : ''" />
          </el-form-item>
        </template>
        <div class="form-grid">
          <el-form-item label="设为默认"><el-switch v-model="dsForm.isDefault" /></el-form-item>
          <el-form-item label="启用"><el-switch v-model="dsForm.enabled" /></el-form-item>
        </div>
      </el-form>
      <template #footer>
        <el-button @click="dsVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="saveDs">保存</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="panelVisible" :title="editingPanel ? '编辑面板' : '新增监控面板'" width="520px" destroy-on-close>
      <el-form label-position="top">
        <el-form-item label="数据源">
          <el-select v-model="panelForm.datasourceId" style="width: 100%">
            <el-option v-for="d in dsData?.items ?? []" :key="d.id" :label="d.name" :value="d.id" />
          </el-select>
        </el-form-item>
        <el-form-item label="标题"><el-input v-model="panelForm.title" placeholder="集群 CPU 使用率" /></el-form-item>
        <el-form-item label="PromQL 表达式"><el-input v-model="panelForm.query" class="mono" placeholder="100 - avg(irate(node_cpu_seconds_total{mode='idle'}[5m])) * 100" /></el-form-item>
        <div class="form-grid">
          <el-form-item label="单位"><el-input v-model="panelForm.unit" placeholder="% / MB / req/s" /></el-form-item>
          <el-form-item label="图表类型">
            <el-select v-model="panelForm.kind" style="width: 100%">
              <el-option label="折线图" value="line" /><el-option label="数字卡片" value="stat" /><el-option label="仪表盘" value="gauge" />
            </el-select>
          </el-form-item>
        </div>
        <div class="form-grid three">
          <el-form-item label="排序"><el-input-number v-model="panelForm.sort" :min="0" :max="99" /></el-form-item>
          <el-form-item label="警告阈值"><el-input-number v-model="panelForm.warn" :min="0" :precision="1" /></el-form-item>
          <el-form-item label="严重阈值"><el-input-number v-model="panelForm.crit" :min="0" :precision="1" /></el-form-item>
        </div>
      </el-form>
      <template #footer>
        <el-button @click="panelVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="savePanel">保存</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.grid-2 { display: grid; grid-template-columns: 1.2fr 1fr; gap: 14px; margin-bottom: 14px; }
@media (max-width: 1100px) { .grid-2 { grid-template-columns: 1fr; } }
.form-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 14px; }
.form-grid.three { grid-template-columns: repeat(3, 1fr); }
.try-row { display: flex; gap: 8px; align-items: center; }
.try-alert, .try-result { margin-top: 12px; }
.series-line { display: flex; justify-content: space-between; gap: 12px; padding: 5px 0; border-bottom: 1px dashed var(--line); font-size: 12px; }
.series-line span { color: var(--ink-3); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.cell-main { font-weight: 550; }
.cell-sub { color: var(--ink-3); font-size: 12px; }
</style>

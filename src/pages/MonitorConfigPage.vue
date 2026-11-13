<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Datasource, MonitorPanel, MetricSeries } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'

const { t } = useI18n()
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
    ElMessage.success(t('monitorConfig.querySuccess', { n: res.items.length }))
  } catch (e) {
    tryError.value = e instanceof Error ? e.message : t('monitorConfig.queryFailed')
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
    ElMessage.warning(t('monitorConfig.dsRequired'))
    return
  }
  saving.value = true
  try {
    await request(editingDs.value ? `/api/monitoring/datasources/${editingDs.value}` : '/api/monitoring/datasources', {
      method: editingDs.value ? 'PATCH' : 'POST', body: { ...dsForm },
    })
    ElMessage.success(t('monitorConfig.dsSaved'))
    dsVisible.value = false
    qc.invalidateQueries({ queryKey: ['prom-datasources'] })
    refetch()
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('monitorConfig.saveFailed'))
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
    ElMessage.error(e instanceof Error ? e.message : t('monitorConfig.testFailed'))
  } finally {
    testingId.value = ''
  }
}

async function removeDs(row: Datasource) {
  try {
    await ElMessageBox.confirm(t('monitorConfig.deleteConfirm', { name: row.name, count: row.panelCount }), t('monitorConfig.deleteTitle'), { type: 'warning' })
  } catch { return }
  try {
    await request(`/api/monitoring/datasources/${row.id}`, { method: 'DELETE' })
    ElMessage.success(t('monitorConfig.deleted'))
    qc.invalidateQueries({ queryKey: ['prom-datasources'] })
    qc.invalidateQueries({ queryKey: ['monitor-panels'] })
    refetch()
  } catch (e) { ElMessage.error(e instanceof Error ? e.message : t('monitorConfig.deleteFailed')) }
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
    ElMessage.warning(t('monitorConfig.panelRequired'))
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
    ElMessage.success(t('monitorConfig.panelSaved'))
    panelVisible.value = false
    qc.invalidateQueries({ queryKey: ['monitor-panels'] })
  } catch (e) { ElMessage.error(e instanceof Error ? e.message : t('monitorConfig.saveFailed')) }
  finally { saving.value = false }
}

async function removePanel(row: MonitorPanel) {
  try {
    await request(`/api/monitoring/panels/${row.id}`, { method: 'DELETE' })
    ElMessage.success(t('monitorConfig.deleted'))
    qc.invalidateQueries({ queryKey: ['monitor-panels'] })
  } catch (e) { ElMessage.error(e instanceof Error ? e.message : t('monitorConfig.deleteFailed')) }
}

const dsName = (id: string) => dsData.value?.items.find((d) => d.id === id)?.name ?? '—'
const previewPoints = computed(() => tryResult.value?.[0]?.points ?? [])
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('monitorConfig.title') }}</h1>
        <p class="page-desc">{{ t('monitorConfig.desc') }}</p>
      </div>
      <div class="page-actions">
        <el-button @click="router.push('/monitor')"><el-icon><DataLine /></el-icon>{{ t('monitorConfig.viewScreen') }}</el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openDs()"><el-icon><Plus /></el-icon>{{ t('monitorConfig.addDatasource') }}</el-button>
      </div>
    </div>

    <div class="grid-2">
      <div class="panel" v-loading="isLoading">
        <div class="panel-title">{{ t('monitorConfig.promDatasource') }}</div>
        <el-table :data="dsData?.items ?? []" row-key="id" size="small">
          <el-table-column :label="t('monitorConfig.colNameAddr')" min-width="190">
            <template #default="{ row }">
              <div class="cell-main">{{ row.name }} <el-tag v-if="row.isDefault" size="small" type="primary" effect="plain">{{ t('monitorConfig.defaultTag') }}</el-tag></div>
              <div class="cell-sub mono">{{ row.baseUrl }}</div>
            </template>
          </el-table-column>
          <el-table-column :label="t('monitorConfig.colStatus')" width="100">
            <template #default="{ row }">
              <el-tag size="small" :type="row.lastStatus === 'ok' ? 'success' : row.lastStatus === 'failed' ? 'danger' : 'info'" effect="light">{{ row.lastStatus }}</el-tag>
            </template>
          </el-table-column>
          <el-table-column :label="t('monitorConfig.colPanels')" width="60"><template #default="{ row }">{{ row.panelCount }}</template></el-table-column>
          <el-table-column :label="t('monitorConfig.colActions')" width="180" fixed="right">
            <template #default="{ row }">
              <el-button size="small" text type="primary" :loading="testingId === row.id" @click="testDs(row)">{{ t('monitorConfig.test') }}</el-button>
              <el-button v-if="auth.canWrite" size="small" text @click="openDs(row)">{{ t('monitorConfig.edit') }}</el-button>
              <el-button v-if="auth.canWrite" size="small" text type="danger" @click="removeDs(row)">{{ t('monitorConfig.delete') }}</el-button>
            </template>
          </el-table-column>
          <template #empty><div class="empty">{{ t('monitorConfig.emptyDatasource') }}</div></template>
        </el-table>
      </div>

      <div class="panel">
        <div class="panel-title">
          <span>{{ t('monitorConfig.promqlTry') }}</span>
          <span class="tiny muted">{{ t('monitorConfig.promqlTryHint') }}</span>
        </div>
        <div class="try-row">
          <el-select v-model="tryDsId" clearable :placeholder="t('monitorConfig.defaultDatasource')" style="width: 160px">
            <el-option v-for="d in dsData?.items ?? []" :key="d.id" :label="d.name" :value="d.id" />
          </el-select>
          <el-input v-model="tryExpr" placeholder="up{job='node'}" class="mono" @keyup.enter="runQuery" />
          <el-button type="primary" :loading="trying" @click="runQuery">{{ t('monitorConfig.run') }}</el-button>
        </div>
        <el-alert v-if="tryError" type="error" :title="tryError" :closable="false" show-icon class="try-alert" />
        <div v-else-if="tryResult" class="try-result">
          <div class="tiny muted">{{ t('monitorConfig.seriesCount', { n: tryResult.length }) }} · {{ t('monitorConfig.firstSeries', { n: previewPoints.length }) }}</div>
          <div v-for="(s, idx) in tryResult.slice(0, 4)" :key="idx" class="series-line">
            <span class="mono">{{ Object.entries(s.labels).map(([k, v]) => k + '=' + v).join(', ') || '(scalar)' }}</span>
            <strong>{{ s.value.toFixed(2) }}</strong>
          </div>
          <div v-if="!tryResult.length" class="empty">{{ t('monitorConfig.emptyResult') }}</div>
        </div>
        <div v-else class="empty">{{ t('monitorConfig.enterExpr') }}</div>
      </div>
    </div>

    <div class="panel">
      <div class="panel-title">
        <span>{{ t('monitorConfig.panelsTitle') }}</span>
        <el-button v-if="auth.canWrite" size="small" type="primary" plain @click="openPanel()"><el-icon><Plus /></el-icon>{{ t('monitorConfig.addPanel') }}</el-button>
      </div>
      <el-table :data="panelData?.items ?? []" row-key="id" size="small">
        <el-table-column prop="sort" :label="t('monitorConfig.colSort')" width="70" />
        <el-table-column prop="title" :label="t('monitorConfig.colTitle')" min-width="140" />
        <el-table-column :label="t('monitorConfig.colDatasource')" min-width="130"><template #default="{ row }">{{ dsName(row.datasourceId) }}</template></el-table-column>
        <el-table-column :label="t('monitorConfig.colPromql')" min-width="240"><template #default="{ row }"><span class="mono tiny">{{ row.query }}</span></template></el-table-column>
        <el-table-column :label="t('monitorConfig.colThreshold')" width="150">
          <template #default="{ row }"><span class="tiny muted">{{ t('monitorConfig.warning') }} {{ row.warn || '—' }} / {{ t('monitorConfig.critical') }} {{ row.crit || '—' }}</span></template>
        </el-table-column>
        <el-table-column :label="t('monitorConfig.colActions')" width="130" fixed="right">
          <template #default="{ row }">
            <el-button v-if="auth.canWrite" size="small" text @click="openPanel(row)">{{ t('monitorConfig.edit') }}</el-button>
            <el-button v-if="auth.canWrite" size="small" text type="danger" @click="removePanel(row)">{{ t('monitorConfig.delete') }}</el-button>
          </template>
        </el-table-column>
        <template #empty><div class="empty">{{ t('monitorConfig.emptyPanels') }}</div></template>
      </el-table>
    </div>

    <el-dialog v-model="dsVisible" :title="editingDs ? t('monitorConfig.editDatasource') : t('monitorConfig.addDatasourceTitle')" width="520px" destroy-on-close>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item :label="t('monitorConfig.name')"><el-input v-model="dsForm.name" placeholder="prod-prometheus" /></el-form-item>
          <el-form-item :label="t('monitorConfig.authType')">
            <el-select v-model="dsForm.authType" style="width: 100%">
              <el-option :label="t('monitorConfig.authNone')" value="none" />
              <el-option :label="t('monitorConfig.authBasic')" value="basic" />
              <el-option :label="t('monitorConfig.authBearer')" value="bearer" />
            </el-select>
          </el-form-item>
        </div>
        <el-form-item :label="t('monitorConfig.promAddr')">
          <el-input v-model="dsForm.baseUrl" :placeholder="t('monitorConfig.promAddrPlaceholder')" />
        </el-form-item>
        <template v-if="dsForm.authType !== 'none'">
          <el-form-item v-if="dsForm.authType === 'basic'" :label="t('monitorConfig.username')"><el-input v-model="dsForm.username" /></el-form-item>
          <el-form-item :label="dsForm.authType === 'basic' ? t('monitorConfig.password') : t('monitorConfig.authBearer')">
            <el-input v-model="dsForm.secret" type="password" show-password :placeholder="editingDs ? t('k8s.leaveEmpty') : ''" />
          </el-form-item>
        </template>
        <div class="form-grid">
          <el-form-item :label="t('monitorConfig.setDefault')"><el-switch v-model="dsForm.isDefault" /></el-form-item>
          <el-form-item :label="t('monitorConfig.enable')"><el-switch v-model="dsForm.enabled" /></el-form-item>
        </div>
      </el-form>
      <template #footer>
        <el-button @click="dsVisible = false">{{ t('monitorConfig.cancel') }}</el-button>
        <el-button type="primary" :loading="saving" @click="saveDs">{{ t('monitorConfig.save') }}</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="panelVisible" :title="editingPanel ? t('monitorConfig.editPanel') : t('monitorConfig.addPanelTitle')" width="520px" destroy-on-close>
      <el-form label-position="top">
        <el-form-item :label="t('monitorConfig.datasource')">
          <el-select v-model="panelForm.datasourceId" style="width: 100%">
            <el-option v-for="d in dsData?.items ?? []" :key="d.id" :label="d.name" :value="d.id" />
          </el-select>
        </el-form-item>
        <el-form-item :label="t('monitorConfig.titleField')"><el-input v-model="panelForm.title" :placeholder="t('monitorConfig.titlePlaceholder')" /></el-form-item>
        <el-form-item :label="t('monitorConfig.promqlExpr')"><el-input v-model="panelForm.query" class="mono" placeholder="100 - avg(irate(node_cpu_seconds_total{mode='idle'}[5m])) * 100" /></el-form-item>
        <div class="form-grid">
          <el-form-item :label="t('monitorConfig.unit')"><el-input v-model="panelForm.unit" placeholder="% / MB / req/s" /></el-form-item>
          <el-form-item :label="t('monitorConfig.chartType')">
            <el-select v-model="panelForm.kind" style="width: 100%">
              <el-option :label="t('monitorConfig.chartLine')" value="line" /><el-option :label="t('monitorConfig.chartStat')" value="stat" /><el-option :label="t('monitorConfig.chartGauge')" value="gauge" />
            </el-select>
          </el-form-item>
        </div>
        <div class="form-grid three">
          <el-form-item :label="t('monitorConfig.sort')"><el-input-number v-model="panelForm.sort" :min="0" :max="99" /></el-form-item>
          <el-form-item :label="t('monitorConfig.warnThreshold')"><el-input-number v-model="panelForm.warn" :min="0" :precision="1" /></el-form-item>
          <el-form-item :label="t('monitorConfig.critThreshold')"><el-input-number v-model="panelForm.crit" :min="0" :precision="1" /></el-form-item>
        </div>
      </el-form>
      <template #footer>
        <el-button @click="panelVisible = false">{{ t('monitorConfig.cancel') }}</el-button>
        <el-button type="primary" :loading="saving" @click="savePanel">{{ t('monitorConfig.save') }}</el-button>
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

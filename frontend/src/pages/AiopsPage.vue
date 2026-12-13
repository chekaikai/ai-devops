<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { request } from '@/lib/api'
import type { AiopsModel, AiopsRun, AiopsRunRecord, Finding } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import { formatDateTime } from '@/lib/format'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const router = useRouter()
const auth = useAuthStore()
const qc = useQueryClient()
const statusFilter = ref('unresolved')
const severityFilter = ref('')
const useLLM = ref(true)
const reportHtml = ref('')
const autoEnabled = ref(true)
const autoInterval = ref(5)
const selectedCategories = ref<string[]>(['host', 'k8s', 'service', 'release', 'monitoring'])
const lastRunResult = ref<AiopsRun | null>(null)
const displayRun = computed(() => lastRunResult.value ?? lastRun.value?.run ?? null)

function goAgents() {
  router.push('/aiops/agents')
}
const expanded = ref('')

// 模型只读列表：巡检页只用它展示「当前生效的模型」，增删改已移到「智能体配置」页。
const { data: models } = useQuery({
  queryKey: ['aiops-models'],
  queryFn: () => request<{ items: AiopsModel[] }>('/api/aiops/models'),
})

const { data: settingsData } = useQuery({
  queryKey: ['settings'],
  queryFn: () => request<{ groups: { key: string; fields: { key: string; value: string }[] }[] }>('/api/settings'),
})

const inspectionFields = computed(() => settingsData.value?.groups.find((g) => g.key === 'inspection')?.fields ?? [])
watch(inspectionFields, (fields) => {
  if (!fields.length) return
  const enabled = fields.find((f) => f.key === 'aiops_auto_enabled')
  const interval = fields.find((f) => f.key === 'aiops_scan_interval')
  if (enabled) autoEnabled.value = String(enabled.value).toLowerCase() !== 'false'
  if (interval) {
    const n = Number(interval.value)
    if (Number.isFinite(n) && n > 0) autoInterval.value = n
  }
}, { immediate: true })

const savingAuto = ref(false)
async function saveAuto() {
  if (!auth.canWrite || savingAuto.value) return
  savingAuto.value = true
  try {
    await request('/api/settings', {
      method: 'PATCH',
      body: { values: { aiops_auto_enabled: String(autoEnabled.value), aiops_scan_interval: String(autoInterval.value) } },
    })
    ElMessage.success(t('aiops.autoSaved'))
  } catch (e) {
    toastError(e, t('aiops.autoSaveFailed'))
  } finally {
    savingAuto.value = false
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

// 巡检历史：每轮巡检由后端留档，可逐轮下载报告。
const runPage = ref(1)
const RUN_PAGE_SIZE = 10
const { data: runsData, isLoading: runsLoading } = useQuery({
  queryKey: ['aiops-runs', runPage],
  queryFn: () => request<{ items: AiopsRunRecord[]; total: number }>(
    `/api/aiops/runs?limit=${RUN_PAGE_SIZE}&offset=${(runPage.value - 1) * RUN_PAGE_SIZE}`,
  ),
})
const downloadingRun = ref('')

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
  mutationFn: () => {
    const params = new URLSearchParams({ llm: String(useLLM.value) })
    if (selectedCategories.value.length && selectedCategories.value.length < 5) {
      params.set('categories', selectedCategories.value.join(','))
    }
    return request<{ run: AiopsRun }>(`/api/aiops/run?${params}`, { method: 'POST' })
  },
  onSuccess: async (res) => {
    lastRunResult.value = res.run
    ElMessage.success(t('aiops.runDone', { scanned: res.run.scanned, newCount: res.run.newCount, resolved: res.run.resolved }))
    qc.invalidateQueries({ queryKey: ['aiops-findings'] })
    qc.invalidateQueries({ queryKey: ['aiops-stats'] })
    qc.invalidateQueries({ queryKey: ['aiops-last-run'] })
    qc.invalidateQueries({ queryKey: ['aiops-runs'] })
    runPage.value = 1
    const latest = await refetch()
    reportHtml.value = buildReport(latest.data?.items ?? res.run.findings ?? [], res.run)
    ElMessage.success(t('aiops.reportReady'))
  },
  onError: (e) => toastError(e, t('aiops.runFailed')),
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
  onError: (e) => toastError(e, t('aiops.updateFailed')),
})

const analyzeMutation = useMutation({
  mutationFn: (id: string) => request(`/api/aiops/findings/${id}/analyze`, { method: 'POST' }),
  onSuccess: () => {
    ElMessage.success(t('aiops.analyzeDone'))
    refetch()
  },
  onError: (e) => toastError(e, t('aiops.analyzeFailed')),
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

function esc(v: unknown) {
  return String(v ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c] ?? c))
}

function severityText(s: string) {
  return s === 'critical' ? '严重' : s === 'warning' ? '警告' : '提示'
}

/** 生成一份自包含、可直接下载/打印的 HTML 巡检报告。 */
type ReportSummary = Pick<AiopsRun, 'engine' | 'scanned' | 'newCount' | 'resolved' | 'durationMs' | 'llmModel'>

function buildReport(items: Finding[], run?: ReportSummary) {
  const now = new Date()
  const generated = formatDateTime(now)
  const counts = {
    critical: items.filter((i) => i.severity === 'critical').length,
    warning: items.filter((i) => i.severity === 'warning').length,
    info: items.filter((i) => i.severity === 'info').length,
  }
  const rows = items.map((f) => `
    <tr>
      <td><span class="badge ${f.severity}">${severityText(f.severity)}</span></td>
      <td>${esc(f.category)}</td>
      <td><strong>${esc(f.title)}</strong><div class="muted">${esc(f.evidence)}</div></td>
      <td>${esc(f.target)}<div class="muted">${esc(f.metric)}</div></td>
      <td>${esc(f.suggestion)}</td>
      <td>${esc(f.detectedAt)}</td>
    </tr>`).join('')
  const summary = run ? `
    <div class="cards">
      <div class="card"><span>扫描对象</span><strong>${run.scanned}</strong></div>
      <div class="card"><span>新增发现</span><strong>${run.newCount}</strong></div>
      <div class="card"><span>自动恢复</span><strong>${run.resolved}</strong></div>
      <div class="card"><span>耗时</span><strong>${run.durationMs} ms</strong></div>
    </div>` : ''
  return `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>运维平台巡检报告 ${generated}</title>
<style>
  * { box-sizing: border-box; }
  body { margin: 0; padding: 32px; font: 13px/1.6 -apple-system, "PingFang SC", "Microsoft YaHei", sans-serif; color: #1f2937; background: #f5f7fa; }
  .wrap { max-width: 1180px; margin: 0 auto; background: #fff; border-radius: 12px; padding: 32px 36px; box-shadow: 0 8px 30px rgba(15,23,42,.08); }
  h1 { margin: 0 0 4px; font-size: 24px; }
  .sub { color: #6b7280; font-size: 12px; margin-bottom: 22px; }
  .cards { display: grid; grid-template-columns: repeat(4, 1fr); gap: 12px; margin: 18px 0 22px; }
  .card { border: 1px solid #e5e7eb; border-radius: 8px; padding: 12px 14px; background: #f9fafb; }
  .card span { display: block; color: #6b7280; font-size: 11px; }
  .card strong { font-size: 22px; }
  .summary { display: flex; gap: 18px; margin: 14px 0 22px; font-size: 12px; color: #374151; }
  .summary b { font-size: 18px; margin-right: 4px; }
  table { width: 100%; border-collapse: collapse; margin-top: 8px; }
  th, td { text-align: left; vertical-align: top; padding: 9px 10px; border-bottom: 1px solid #eef0f3; font-size: 12px; }
  th { background: #f8fafc; color: #475467; font-weight: 600; }
  .muted { color: #8a94a6; font-size: 11px; margin-top: 2px; }
  .badge { display: inline-block; padding: 1px 8px; border-radius: 10px; font-size: 11px; }
  .badge.critical { background: #fee2e2; color: #b91c1c; }
  .badge.warning { background: #fef3c7; color: #b45309; }
  .badge.info { background: #e0f2fe; color: #0369a1; }
  .foot { margin-top: 28px; color: #9aa3b2; font-size: 11px; border-top: 1px solid #eef0f3; padding-top: 12px; }
  @media print { body { padding: 0; background: #fff; } .wrap { box-shadow: none; padding: 0; } }
</style>
</head>
<body>
<div class="wrap">
  <h1>运维平台巡检报告</h1>
  <div class="sub">生成时间：${generated} · 执行引擎：${esc(run?.engine ?? '规则引擎')}${run?.llmModel ? ' · 模型：' + esc(run.llmModel) : ''}</div>
  ${summary}
  <div class="summary">
    <span><b style="color:#b91c1c">${counts.critical}</b>严重</span>
    <span><b style="color:#b45309">${counts.warning}</b>警告</span>
    <span><b style="color:#0369a1">${counts.info}</b>提示</span>
    <span><b>${items.length}</b>总计</span>
  </div>
  <table>
    <thead><tr><th>级别</th><th>分类</th><th>发现项</th><th>对象 / 指标</th><th>建议</th><th>发现时间</th></tr></thead>
    <tbody>${rows || '<tr><td colspan="6">本次巡检没有发现异常项。</td></tr>'}</tbody>
  </table>
  <div class="foot">本报告由运维管理平台 AIOps 巡检自动生成，可直接打印或另存为 PDF。</div>
</div>
</body>
</html>`
}

function saveReport(html: string, at?: string) {
  const blob = new Blob([html], { type: 'text/html;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  const parsed = at ? new Date(at) : new Date()
  const stamp = (Number.isNaN(parsed.getTime()) ? new Date() : parsed).toISOString().slice(0, 16).replace(/[-:T]/g, '')
  a.href = url
  a.download = `巡检报告-${stamp}.html`
  document.body.appendChild(a)
  a.click()
  document.body.removeChild(a)
  setTimeout(() => URL.revokeObjectURL(url), 1000)
  ElMessage.success(t('aiops.reportDownloaded'))
}

function downloadReport() {
  const items = findings.value?.items ?? []
  if (!items.length) {
    ElMessage.warning(t('aiops.reportEmpty'))
    return
  }
  const html = reportHtml.value || buildReport(items, lastRun.value?.run ?? undefined)
  saveReport(html)
}

/** 下载某一轮历史巡检的报告：明细取该轮留档快照，而不是当前发现项。 */
async function downloadRunReport(runId: string) {
  if (downloadingRun.value) return
  downloadingRun.value = runId
  try {
    const res = await request<{ run: AiopsRunRecord }>(`/api/aiops/runs/${runId}`)
    const rec = res.run
    saveReport(buildReport(rec.findings ?? [], {
      engine: rec.engine,
      scanned: rec.scanned,
      newCount: rec.newCount,
      resolved: rec.resolved,
      durationMs: rec.durationMs,
      llmModel: rec.llmModel,
    }), rec.runAt)
  } catch (e) {
    toastError(e, t('aiops.reportFailed'))
  } finally {
    downloadingRun.value = ''
  }
}

function fmt(v: string) {
  if (!v) return '—'
  return formatDateTime(v, { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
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
        <el-button v-if="auth.canWrite" @click="goAgents">
          <el-icon><Setting /></el-icon>{{ t('aiops.agentConfig') }}
        </el-button>
        <el-checkbox v-model="useLLM" :disabled="!llmEnabled && !lastRun?.run" border size="small">{{ t('aiops.llmEnhance') }}</el-checkbox>
        <el-button :disabled="!findings?.items.length" @click="downloadReport">
          <el-icon><Download /></el-icon>{{ t('aiops.downloadReport') }}
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" :loading="runMutation.isPending.value" @click="runMutation.mutate()">
          <el-icon><MagicStick /></el-icon>{{ t('aiops.runNow') }}
        </el-button>
      </div>
    </div>

    <div class="cat-strip">
      <span class="cat-label">{{ t('aiops.categories') }}</span>
      <el-checkbox-group v-model="selectedCategories">
        <el-checkbox value="host">{{ t('aiops.catHost') }}</el-checkbox>
        <el-checkbox value="k8s">{{ t('aiops.catK8s') }}</el-checkbox>
        <el-checkbox value="service">{{ t('aiops.catService') }}</el-checkbox>
        <el-checkbox value="release">{{ t('aiops.catRelease') }}</el-checkbox>
        <el-checkbox value="monitoring">{{ t('aiops.catMonitoring') }}</el-checkbox>
      </el-checkbox-group>
      <span class="tiny muted">{{ t('aiops.categoriesHint') }}</span>
    </div>

    <div v-if="auth.canWrite" class="auto-strip">
      <el-switch v-model="autoEnabled" @change="saveAuto" />
      <strong>{{ t('aiops.autoInspect') }}</strong>
      <template v-if="autoEnabled">
        <span class="tiny muted">{{ t('aiops.every') }}</span>
        <el-input-number v-model="autoInterval" :min="1" :max="1440" size="small" controls-position="right" @change="saveAuto" />
        <span class="tiny muted">{{ t('aiops.minutes') }}</span>
      </template>
      <span v-else class="tiny muted">{{ t('aiops.autoOff') }}</span>
      <span class="auto-tip tiny muted">{{ t('aiops.autoHint') }}</span>
    </div>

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
      <div class="col-stack">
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

        <div class="panel runs-panel" v-loading="runsLoading">
          <div class="panel-title">
            <span>{{ t('aiops.runHistory') }}</span>
            <span class="tiny muted">{{ t('aiops.runHistoryHint') }}</span>
          </div>
          <el-table :data="runsData?.items ?? []" size="small">
            <el-table-column :label="t('aiops.colRunTime')" width="108">
              <template #default="{ row }">{{ fmt(row.runAt) }}</template>
            </el-table-column>
            <el-table-column :label="t('aiops.colEngine')" min-width="96">
              <template #default="{ row }">
                <div>{{ row.engine }}</div>
                <div v-if="row.llmModel" class="tiny muted">{{ row.llmModel }}</div>
              </template>
            </el-table-column>
            <el-table-column :label="t('aiops.colNewResolved')" width="92" align="center">
              <template #default="{ row }">{{ row.newCount }} / {{ row.resolved }}</template>
            </el-table-column>
            <el-table-column :label="t('aiops.colDuration')" width="80" align="right">
              <template #default="{ row }">{{ row.durationMs }} ms</template>
            </el-table-column>
            <el-table-column :label="t('aiops.colActions')" width="72" fixed="right">
              <template #default="{ row }">
                <el-button size="small" text type="primary" :loading="downloadingRun === row.id" @click="downloadRunReport(row.id)">
                  {{ t('aiops.downloadRunReport') }}
                </el-button>
              </template>
            </el-table-column>
          </el-table>
          <el-pagination
            v-if="(runsData?.total ?? 0) > RUN_PAGE_SIZE"
            v-model:current-page="runPage"
            class="runs-pager"
            layout="prev, pager, next"
            :page-size="RUN_PAGE_SIZE"
            :total="runsData?.total ?? 0"
            small
          />
          <div v-if="!(runsData?.items ?? []).length && !runsLoading" class="empty">{{ t('aiops.runHistoryEmpty') }}</div>
        </div>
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

    <div v-if="displayRun?.hostServices?.length" class="panel inventory-panel">
      <div class="panel-head">
        <h2>{{ t('aiops.inventoryTitle') }}</h2>
        <span class="tiny muted">{{ t('aiops.inventoryHint') }}</span>
      </div>
      <el-table :data="displayRun.hostServices" size="small">
        <el-table-column :label="t('aiops.invHost')" prop="host" min-width="160" />
        <el-table-column :label="t('aiops.invIp')" prop="ip" width="140" />
        <el-table-column :label="t('aiops.invSource')" prop="source" width="120" />
        <el-table-column :label="t('aiops.invServices')">
          <template #default="{ row }">
            <el-tag v-for="s in row.services" :key="s" size="small" effect="plain" class="svc-tag">{{ s }}</el-tag>
          </template>
        </el-table-column>
      </el-table>
    </div>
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
.warn-strip { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; background: rgba(245, 158, 11, 0.14); color: #b9821c; border-radius: 8px; padding: 8px 12px; font-size: 12px; margin-bottom: 14px; }
.grid-2 { display: grid; grid-template-columns: 1.6fr 1fr; gap: 14px; align-items: start; }
@media (max-width: 1100px) { .grid-2 { grid-template-columns: 1fr; } }
.col-stack { display: flex; flex-direction: column; gap: 14px; min-width: 0; }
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
.auto-strip {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 14px;
  margin-bottom: 12px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--surface);
  font-size: 13px;
}
.auto-strip strong { font-size: 13px; }
.cat-strip { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; padding: 8px 14px; margin-bottom: 10px; border: 1px solid var(--line); border-radius: 10px; background: var(--surface); font-size: 12px; }
.cat-label { font-weight: 600; color: var(--ink-2); }
.cat-strip :deep(.el-checkbox) { margin-right: 8px; }
.cat-strip :deep(.el-checkbox__label) { font-size: 12px; }
.inventory-panel { margin-top: 14px; }
.runs-panel .panel-title { flex-direction: column; align-items: flex-start; gap: 2px; line-height: 1.4; }
.runs-pager { display: flex; justify-content: flex-end; margin-top: 8px; }
.inventory-panel .panel-head { display: flex; align-items: baseline; gap: 12px; padding: 12px 16px 4px; }
.inventory-panel .panel-head h2 { margin: 0; font-size: 14px; }
.svc-tag { margin: 2px 4px 2px 0; }
.auto-tip { margin-left: auto; }
</style>

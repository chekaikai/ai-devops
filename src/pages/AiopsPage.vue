<script setup lang="ts">
import { computed, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { request } from '@/lib/api'
import type { AiopsMcpAgent, AiopsModel, AiopsRun, Finding } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'

const auth = useAuthStore()
const qc = useQueryClient()
const statusFilter = ref('unresolved')
const severityFilter = ref('')
const useLLM = ref(true)
const expanded = ref('')
const activeTab = ref<'inspect' | 'agents'>('inspect')

// ── 智能体配置 ──
const modelDialog = ref(false)
const agentDialog = ref(false)
const editingModel = ref<AiopsModel | null>(null)
const editingAgent = ref<AiopsMcpAgent | null>(null)
const modelForm = ref({ name: '', baseUrl: '', apiKey: '', model: '', timeoutMs: 20000, isDefault: false, enabled: true })
const agentForm = ref({ name: '', transport: 'sse' as 'sse' | 'http', url: '', token: '', description: '', enabled: true })

const { data: models, refetch: refetchModels } = useQuery({
  queryKey: ['aiops-models'],
  queryFn: () => request<{ items: AiopsModel[] }>('/api/aiops/models'),
})

const { data: agents, refetch: refetchAgents } = useQuery({
  queryKey: ['aiops-mcp'],
  queryFn: () => request<{ items: AiopsMcpAgent[] }>('/api/aiops/mcp'),
})

function openModelDialog(item?: AiopsModel) {
  editingModel.value = item ?? null
  if (item) {
    modelForm.value = { name: item.name, baseUrl: item.baseUrl, apiKey: '', model: item.model, timeoutMs: item.timeoutMs, isDefault: item.isDefault, enabled: item.enabled }
  } else {
    modelForm.value = { name: '', baseUrl: '', apiKey: '', model: '', timeoutMs: 20000, isDefault: false, enabled: true }
  }
  modelDialog.value = true
}

function openAgentDialog(item?: AiopsMcpAgent) {
  editingAgent.value = item ?? null
  if (item) {
    agentForm.value = { name: item.name, transport: item.transport, url: item.url, token: '', description: item.description, enabled: item.enabled }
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
    ElMessage.success('模型已保存')
    modelDialog.value = false
    refetchModels()
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : '保存失败'),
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
    ElMessage.success('MCP agent 已保存')
    agentDialog.value = false
    refetchAgents()
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : '保存失败'),
})

async function removeModel(item: AiopsModel) {
  await ElMessageBox.confirm(`确定删除模型「${item.name}」？`, '删除确认', { type: 'warning' })
  try {
    await request(`/api/aiops/models/${item.id}`, { method: 'DELETE' })
    ElMessage.success('已删除')
    refetchModels()
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '删除失败')
  }
}

async function removeAgent(item: AiopsMcpAgent) {
  await ElMessageBox.confirm(`确定删除 MCP agent「${item.name}」？`, '删除确认', { type: 'warning' })
  try {
    await request(`/api/aiops/mcp/${item.id}`, { method: 'DELETE' })
    ElMessage.success('已删除')
    refetchAgents()
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '删除失败')
  }
}

async function testModel(item: AiopsModel) {
  try {
    const res = await request<{ message: string }>(`/api/aiops/models/${item.id}/test`, { method: 'POST' })
    ElMessageBox.alert(res.message, '连接成功', { type: 'success', confirmButtonText: '知道了' })
  } catch (e) {
    const msg = e instanceof Error ? e.message : '连接失败'
    ElMessageBox.alert(msg, '连接失败', { type: 'error', confirmButtonText: '知道了' })
  }
}

async function testAgent(item: AiopsMcpAgent) {
  try {
    const res = await request<{ message: string }>(`/api/aiops/mcp/${item.id}/test`, { method: 'POST' })
    ElMessageBox.alert(res.message, '连接成功', { type: 'success', confirmButtonText: '知道了' })
  } catch (e) {
    const msg = e instanceof Error ? e.message : '连接失败'
    ElMessageBox.alert(msg, '连接失败', { type: 'error', confirmButtonText: '知道了' })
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
  mutationFn: () => request<{ run: AiopsRun }>(`/api/aiops/run?llm=${useLLM.value}`, { method: 'POST' }),
  onSuccess: (res) => {
    ElMessage.success(`巡检完成：本轮命中 ${res.run.scanned} 项，新增 ${res.run.newCount} 项，自动收敛 ${res.run.resolved} 项`)
    qc.invalidateQueries({ queryKey: ['aiops-findings'] })
    qc.invalidateQueries({ queryKey: ['aiops-stats'] })
    qc.invalidateQueries({ queryKey: ['aiops-last-run'] })
    refetch()
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : '巡检失败'),
})

const statusMutation = useMutation({
  mutationFn: ({ id, status }: { id: string; status: string }) =>
    request(`/api/aiops/findings/${id}/status`, { method: 'PATCH', body: { status } }),
  onSuccess: () => {
    ElMessage.success('状态已更新')
    qc.invalidateQueries({ queryKey: ['aiops-findings'] })
    qc.invalidateQueries({ queryKey: ['aiops-stats'] })
    refetch()
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : '更新失败'),
})

const analyzeMutation = useMutation({
  mutationFn: (id: string) => request(`/api/aiops/findings/${id}/analyze`, { method: 'POST' }),
  onSuccess: () => {
    ElMessage.success('已完成 LLM 分析')
    refetch()
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : '分析失败'),
})

const severityLabel: Record<string, string> = { critical: '严重', warning: '警告', info: '提示' }
const categoryLabel: Record<string, string> = { host: '主机', release: '发布', k8s: 'K8s', monitoring: '监控' }
const engineLabel = computed(() => lastRun.value?.run?.engine ?? '尚未巡检')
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

function fmt(v: string) {
  if (!v) return '—'
  return new Date(v).toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">AIOps 智能运维</h1>
        <p class="page-desc">规则引擎汇总主机水位、发布失败、K8s 异常与数据源可用性；可选用 LLM 补充根因分析</p>
      </div>
      <div class="page-actions">
        <el-button v-if="auth.canWrite" :type="activeTab === 'agents' ? 'primary' : 'default'" @click="activeTab = 'agents'">
          <el-icon><Setting /></el-icon>智能体配置
        </el-button>
        <el-checkbox v-if="activeTab === 'inspect'" v-model="useLLM" :disabled="!llmEnabled && !lastRun?.run" border size="small">LLM 增强</el-checkbox>
        <el-button v-if="activeTab === 'inspect' && auth.canWrite" type="primary" :loading="runMutation.isPending.value" @click="runMutation.mutate()">
          <el-icon><MagicStick /></el-icon>立即巡检
        </el-button>
      </div>
    </div>

    <el-tabs v-model="activeTab" class="aiops-tabs">
      <el-tab-pane label="巡检" name="inspect">
        <el-alert :type="llmEnabled ? 'success' : 'info'" :closable="false" show-icon class="engine-tip">
          <template #title>当前分析引擎：{{ engineLabel }}</template>
          <template #default>
            <span v-if="hasModel">已配置自定义模型（{{ activeModelLabel }}），巡检时勾选「LLM 增强」即可为高优先级告警补充大模型根因推断；基础判定仍由阈值规则给出。</span>
            <span v-else>当前为纯规则引擎，所有结论都基于可解释的阈值。可在「智能体配置」中添加自定义模型，为告警补充大模型根因推断。</span>
          </template>
        </el-alert>

    <div class="stat-row">
      <div class="stat"><span>待处置</span><strong>{{ stats?.stats.open ?? 0 }}</strong></div>
      <div class="stat crit"><span>严重</span><strong>{{ stats?.stats.critical ?? 0 }}</strong></div>
      <div class="stat warn"><span>警告</span><strong>{{ stats?.stats.warning ?? 0 }}</strong></div>
      <div class="stat"><span>已解决</span><strong>{{ stats?.stats.resolved ?? 0 }}</strong></div>
      <div class="stat"><span>上次巡检</span><strong class="small">{{ lastRun?.run?.lastRunAt ? fmt(lastRun.run.lastRunAt) : '—' }}</strong></div>
      <div class="stat"><span>耗时</span><strong class="small">{{ lastRun?.run ? lastRun.run.durationMs + ' ms' : '—' }}</strong></div>
    </div>

    <div v-if="lastRun?.run?.warnings.length" class="warn-strip">
      <el-icon><Warning /></el-icon>
      <span v-for="(w, i) in lastRun.run.warnings" :key="i">{{ w }}</span>
    </div>

    <div class="grid-2">
      <div class="panel" v-loading="isLoading">
        <div class="panel-title">
          <span>发现项（{{ findings?.total ?? 0 }}）</span>
          <div class="filters">
            <el-select v-model="statusFilter" clearable placeholder="全部状态" size="small" style="width: 120px">
              <el-option label="未解决" value="unresolved" /><el-option label="待处置" value="open" /><el-option label="已确认" value="acknowledged" /><el-option label="已解决" value="resolved" />
            </el-select>
            <el-select v-model="severityFilter" clearable placeholder="全部级别" size="small" style="width: 110px">
              <el-option label="严重" value="critical" /><el-option label="警告" value="warning" /><el-option label="提示" value="info" />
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
            <el-tag v-if="f.status !== 'open'" size="small" type="success" effect="plain">{{ f.status === 'acknowledged' ? '已确认' : '已解决' }}</el-tag>
            <span class="finding-time tiny">{{ fmt(f.detectedAt) }}</span>
          </div>
          <div class="finding-meta tiny muted">{{ f.target }} · {{ f.evidence }}</div>

          <div v-if="expanded === f.id" class="finding-detail" @click.stop>
            <div class="detail-block"><label>判定依据</label><p>{{ f.evidence }}</p></div>
            <div class="detail-block"><label>分析结论</label><p>{{ f.analysis || '—' }}</p></div>
            <div class="detail-block"><label>处置建议</label><p>{{ f.suggestion || '—' }}</p></div>
            <div class="detail-ops">
              <span class="tiny muted">数值 {{ f.value.toFixed(1) }} / 阈值 {{ f.threshold.toFixed(1) }}</span>
              <el-button v-if="auth.canWrite && llmEnabled" size="small" text type="primary" :loading="analyzeMutation.isPending.value" @click="analyzeMutation.mutate(f.id)">重新用 LLM 分析</el-button>
              <el-button v-if="auth.canWrite && f.status === 'open'" size="small" text @click="statusMutation.mutate({ id: f.id, status: 'acknowledged' })">确认</el-button>
              <el-button v-if="auth.canWrite && f.status !== 'resolved'" size="small" text type="success" @click="statusMutation.mutate({ id: f.id, status: 'resolved' })">标记解决</el-button>
            </div>
          </div>
        </div>
        <div v-if="!findings?.items.length && !isLoading" class="empty">暂无发现项，点击「立即巡检」开始扫描</div>
      </div>

      <div class="panel rules-panel">
        <div class="panel-title">巡检规则与阈值</div>
        <p class="tiny muted">规则引擎只用下面这些可解释的阈值判定，界面展示的每条发现项都会带上当时的实际数值。</p>
        <el-table :data="Object.entries(rules?.rules ?? {})" size="small">
          <el-table-column label="规则" min-width="170"><template #default="{ row }">{{ row[0] }}</template></el-table-column>
          <el-table-column label="阈值" width="90"><template #default="{ row }">{{ row[1] }}</template></el-table-column>
        </el-table>
        <div class="rule-note">
          <div class="section-sub">覆盖范围</div>
          <ul>
            <li>主机 CPU / 内存 / 磁盘水位与离线状态</li>
            <li>近 24 小时发布失败率、审批积压</li>
            <li>Prometheus 数据源与 K8s 集群连通性</li>
            <li>K8s 节点未就绪、副本不足、Pod 异常重启</li>
          </ul>
          <div class="section-sub">幂等与收敛</div>
          <p class="tiny muted">同一问题用指纹去重，重复巡检只更新数值；问题消失后自动标记为已解决，不会刷屏。</p>
        </div>
      </div>
    </div>
      </el-tab-pane>

      <el-tab-pane label="智能体配置" name="agents">
        <div class="panel agents-panel">
          <div class="panel-title">
            <span>模型与工具</span>
            <span class="tiny muted">API Key / Token 加密落库，替代 .env 写死；支持连通性测试</span>
          </div>

          <div class="agent-section">
            <div class="agent-section-head">
              <span class="section-sub">自定义模型（OpenAI 兼容）</span>
              <el-button v-if="auth.canWrite" size="small" type="primary" plain @click="openModelDialog()">＋ 新增模型</el-button>
            </div>
            <el-table :data="models?.items ?? []" size="small" empty-text="尚未配置模型，点击右上角「新增模型」添加">
              <el-table-column label="名称" min-width="120">
                <template #default="{ row }">{{ row.name }} <el-tag v-if="row.isDefault" size="small" type="success" effect="plain">默认</el-tag></template>
              </el-table-column>
              <el-table-column label="接口地址" min-width="180"><template #default="{ row }">{{ row.baseUrl }}</template></el-table-column>
              <el-table-column label="模型" width="140"><template #default="{ row }">{{ row.model }}</template></el-table-column>
              <el-table-column label="密钥" width="90"><template #default="{ row }">{{ row.hasApiKey ? '已配置' : '未配置' }}</template></el-table-column>
              <el-table-column label="状态" width="80"><template #default="{ row }"><el-tag size="small" :type="row.enabled ? 'success' : 'info'" effect="plain">{{ row.enabled ? '启用' : '停用' }}</el-tag></template></el-table-column>
              <el-table-column v-if="auth.canWrite" label="操作" width="200" align="right">
                <template #default="{ row }">
                  <el-button size="small" text @click="testModel(row)">测试</el-button>
                  <el-button size="small" text type="primary" @click="openModelDialog(row)">编辑</el-button>
                  <el-button size="small" text type="danger" @click="removeModel(row)">删除</el-button>
                </template>
              </el-table-column>
            </el-table>
          </div>

          <div class="agent-section">
            <div class="agent-section-head">
              <span class="section-sub">自定义 MCP agent</span>
              <el-button v-if="auth.canWrite" size="small" type="primary" plain @click="openAgentDialog()">＋ 新增 Agent</el-button>
            </div>
            <el-table :data="agents?.items ?? []" size="small" empty-text="尚未配置 MCP agent，点击右上角「新增 Agent」添加">
              <el-table-column label="名称" min-width="120"><template #default="{ row }">{{ row.name }}</template></el-table-column>
              <el-table-column label="传输" width="90"><template #default="{ row }">{{ row.transport === 'sse' ? 'SSE' : 'HTTP' }}</template></el-table-column>
              <el-table-column label="地址" min-width="180"><template #default="{ row }">{{ row.url }}</template></el-table-column>
              <el-table-column label="描述" min-width="160"><template #default="{ row }">{{ row.description || '—' }}</template></el-table-column>
              <el-table-column label="状态" width="80"><template #default="{ row }"><el-tag size="small" :type="row.enabled ? 'success' : 'info'" effect="plain">{{ row.enabled ? '启用' : '停用' }}</el-tag></template></el-table-column>
              <el-table-column v-if="auth.canWrite" label="操作" width="200" align="right">
                <template #default="{ row }">
                  <el-button size="small" text @click="testAgent(row)">测试</el-button>
                  <el-button size="small" text type="primary" @click="openAgentDialog(row)">编辑</el-button>
                  <el-button size="small" text type="danger" @click="removeAgent(row)">删除</el-button>
                </template>
              </el-table-column>
            </el-table>
          </div>
        </div>
      </el-tab-pane>
    </el-tabs>

    <el-dialog v-model="modelDialog" :title="editingModel ? '编辑模型' : '新增模型'" width="560px">
      <el-form label-width="90px">
        <el-form-item label="名称"><el-input v-model="modelForm.name" placeholder="例如：DeepSeek、公司 GPT 网关" /></el-form-item>
        <el-form-item label="接口地址">
          <el-input v-model="modelForm.baseUrl" placeholder="https://api.deepseek.com" />
          <div class="form-hint">OpenAI 兼容地址，会自动拼上 <code>/chat/completions</code>；DeepSeek 填 <code>https://api.deepseek.com</code>（带不带 /v1 均可）。</div>
        </el-form-item>
        <el-form-item label="模型名">
          <el-input v-model="modelForm.model" placeholder="例如：deepseek-v4-flash" />
          <div class="form-hint">
            必须与提供商官方模型名一致。常见：DeepSeek → <code>deepseek-v4-flash</code> / <code>deepseek-v4-pro</code>；OpenAI → <code>gpt-4o-mini</code>；通义 → <code>qwen-plus</code>。填错会提示「模型不存在」。
          </div>
        </el-form-item>
        <el-form-item label="API Key">
          <el-input v-model="modelForm.apiKey" type="password" show-password :placeholder="editingModel?.hasApiKey ? '留空表示不修改已存密钥' : '输入 API Key'" />
        </el-form-item>
        <el-form-item label="超时(ms)"><el-input-number v-model="modelForm.timeoutMs" :min="1" :max="300000" :step="1000" /></el-form-item>
        <el-form-item label="选项">
          <el-checkbox v-model="modelForm.isDefault">设为默认模型</el-checkbox>
          <el-checkbox v-model="modelForm.enabled">启用</el-checkbox>
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="modelDialog = false">取消</el-button>
        <el-button type="primary" :loading="saveModel.isPending.value" @click="saveModel.mutate()">保存</el-button>
      </template>
    </el-dialog>

    <el-dialog v-model="agentDialog" :title="editingAgent ? '编辑 MCP agent' : '新增 MCP agent'" width="520px">
      <el-form label-width="90px">
        <el-form-item label="名称"><el-input v-model="agentForm.name" placeholder="例如：日志检索 Agent" /></el-form-item>
        <el-form-item label="传输方式">
          <el-select v-model="agentForm.transport" style="width: 100%">
            <el-option label="SSE 事件流" value="sse" />
            <el-option label="HTTP JSON-RPC" value="http" />
          </el-select>
        </el-form-item>
        <el-form-item label="地址"><el-input v-model="agentForm.url" placeholder="https://mcp.example.com/mcp" /></el-form-item>
        <el-form-item label="Token">
          <el-input v-model="agentForm.token" type="password" show-password :placeholder="editingAgent?.hasToken ? '留空表示不修改已存 Token' : '输入鉴权 Token（可选）'" />
        </el-form-item>
        <el-form-item label="描述"><el-input v-model="agentForm.description" type="textarea" :rows="2" placeholder="这个 agent 能做什么（可选）" /></el-form-item>
        <el-form-item label="选项"><el-checkbox v-model="agentForm.enabled">启用</el-checkbox></el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="agentDialog = false">取消</el-button>
        <el-button type="primary" :loading="saveAgent.isPending.value" @click="saveAgent.mutate()">保存</el-button>
      </template>
    </el-dialog>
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
.warn-strip { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; background: #fff7e8; color: #8a5a10; border-radius: 8px; padding: 8px 12px; font-size: 12px; margin-bottom: 14px; }
.grid-2 { display: grid; grid-template-columns: 1.6fr 1fr; gap: 14px; align-items: start; }
@media (max-width: 1100px) { .grid-2 { grid-template-columns: 1fr; } }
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
</style>

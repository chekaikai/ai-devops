<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Host, HostOverview, HostProbe } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import HostTerminal from '@/components/HostTerminal.vue'

const { t } = useI18n()
const auth = useAuthStore()
const queryClient = useQueryClient()

const keyword = ref('')
const envFilter = ref('')

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['hosts'],
  queryFn: () => request<HostOverview>('/api/hosts'),
  refetchInterval: 30_000,
})

const hosts = computed(() => {
  const items = data.value?.items ?? []
  return items.filter((host) => {
    if (envFilter.value && host.env !== envFilter.value) return false
    if (!keyword.value) return true
    const kw = keyword.value.toLowerCase()
    return host.name.toLowerCase().includes(kw) || host.ip.includes(kw) || host.group.toLowerCase().includes(kw)
  })
})

const sourceLabel = computed(() => {
  switch (data.value?.metricsSource) {
    case 'ssh':
      return t('hosts.sshDirect')
    case 'prometheus':
      return 'Prometheus'
    case 'mock':
      return t('hosts.mockData')
    default:
      return t('hosts.unknown')
  }
})

// ── 表单 ────────────────────────────────────────────────────

const dialogVisible = ref(false)
const editing = ref<Host | null>(null)
const saving = ref(false)

const blankForm = () => ({
  name: '',
  ip: '',
  env: 'prod',
  group: '',
  os: 'Ubuntu 22.04',
  cpuCores: 4,
  memMb: 8192,
  agentVersion: 'v1.4.0',
  status: 'online',
  sshUser: 'root',
  sshPassword: '',
  sshPort: 22,
})

const form = reactive(blankForm())

function openCreate() {
  editing.value = null
  Object.assign(form, blankForm())
  dialogVisible.value = true
}

function openEdit(host: Host) {
  editing.value = host
  Object.assign(form, {
    name: host.name,
    ip: host.ip,
    env: host.env,
    group: host.group,
    os: host.os,
    cpuCores: host.cpuCores,
    memMb: host.memMb,
    agentVersion: host.agentVersion,
    status: host.status === 'degraded' ? 'online' : host.status,
    sshUser: host.ssh.user || 'root',
    sshPassword: '',
    sshPort: host.ssh.port || 22,
  })
  dialogVisible.value = true
}

const createMutation = useMutation({
  mutationFn: (payload: Record<string, unknown>) => request<Host>('/api/hosts', { method: 'POST', body: payload }),
  onSuccess: () => queryClient.invalidateQueries({ queryKey: ['hosts'] }),
})

const updateMutation = useMutation({
  mutationFn: ({ id, payload }: { id: string; payload: Record<string, unknown> }) =>
    request<Host>(`/api/hosts/${id}`, { method: 'PATCH', body: payload }),
  onSuccess: () => queryClient.invalidateQueries({ queryKey: ['hosts'] }),
})

async function save() {
  if (!form.name || !form.ip || !form.group) {
    ElMessage.warning(t('hosts.hostRequired'))
    return
  }

  saving.value = true
  try {
    if (editing.value) {
      const payload: Record<string, unknown> = { ...form }
      // 密码留空表示「不修改」，不能把空串写回去覆盖掉原密码。
      if (!form.sshPassword) delete payload.sshPassword
      delete payload.status
      await updateMutation.mutateAsync({ id: editing.value.id, payload })
      ElMessage.success(t('hosts.hostUpdated'))
    } else {
      await createMutation.mutateAsync({ ...form })
      ElMessage.success(t('hosts.hostAdded'))
    }
    dialogVisible.value = false
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('hosts.saveFailed'))
  } finally {
    saving.value = false
  }
}

async function remove(host: Host) {
  try {
    await ElMessageBox.confirm(
      t('hosts.deleteConfirm', { name: host.name, ip: host.ip }),
      t('hosts.deleteTitle'),
      {
        type: 'warning',
        confirmButtonText: t('common.delete'),
        cancelButtonText: t('common.cancel'),
      },
    )
  } catch {
    return
  }

  try {
    await request(`/api/hosts/${host.id}`, { method: 'DELETE' })
    ElMessage.success(t('hosts.deleted'))
    queryClient.invalidateQueries({ queryKey: ['hosts'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('hosts.deleteFailed'))
  }
}

// ── 探测 ────────────────────────────────────────────────────

const probing = ref<string | null>(null)
const probeResult = reactive<Record<string, HostProbe>>({})

async function probe(host: Host) {
  probing.value = host.id
  try {
    const result = await request<HostProbe>(`/api/hosts/${host.id}/probe`)
    probeResult[host.id] = result
    if (result.reachable && result.sshPort.reachable) {
      ElMessage.success(`${t('hosts.sshReachable')}${result.latencyMs ? `（${result.latencyMs}ms）` : ''}`)
    } else {
      ElMessage.warning(t('hosts.probeUnreachable'))
    }
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('hosts.probeFailed'))
  } finally {
    probing.value = null
  }
}

// ── 终端 ────────────────────────────────────────────────────

const terminalVisible = ref(false)
const terminalHost = ref<{ id: string; name: string; ip: string } | null>(null)

function openTerminal(host: Host) {
  terminalHost.value = { id: host.id, name: host.name, ip: host.ip }
  terminalVisible.value = true
}

// ── 展示辅助 ────────────────────────────────────────────────

function statusDot(status: string) {
  if (status === 'online') return 'dot-ok'
  if (status === 'degraded') return 'dot-warn'
  return 'dot-bad'
}

function statusText(status: string) {
  if (status === 'online') return t('hosts.online')
  if (status === 'degraded') return t('hosts.degraded')
  return t('hosts.offline')
}

function barColor(value: number) {
  if (value >= 85) return '#dc2626'
  if (value >= 70) return '#d97706'
  return '#2f6fed'
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('hosts.title') }}</h1>
        <p class="page-desc">
          {{ t('hosts.desc') }}
          <el-tag :type="data?.metricsSource === 'mock' ? 'warning' : 'success'" size="small" effect="light">
            {{ sourceLabel }}
          </el-tag>
          <span v-if="data?.cached" class="tiny muted cached">（{{ t('hosts.cached') }}）</span>
        </p>
      </div>
      <div class="page-actions">
        <el-input v-model="keyword" :placeholder="t('hosts.searchPlaceholder')" clearable style="width: 240px">
          <template #prefix><el-icon><Search /></el-icon></template>
        </el-input>
        <el-select v-model="envFilter" :placeholder="t('hosts.allEnv')" clearable style="width: 120px">
          <el-option label="prod" value="prod" />
          <el-option label="staging" value="staging" />
          <el-option label="test" value="test" />
        </el-select>
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate">
          <el-icon><Plus /></el-icon>
          <span>{{ t('hosts.addHost') }}</span>
        </el-button>
      </div>
    </div>

    <div class="panel" v-loading="isLoading">
      <el-table :data="hosts" row-key="id" size="default">
        <el-table-column :label="t('hosts.colHost')" min-width="190">
          <template #default="{ row }">
            <div class="host-name">
              <span class="dot" :class="statusDot(row.status)"></span>
              <span>{{ row.name }}</span>
            </div>
            <div class="host-ip mono">{{ row.ip }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('hosts.colEnvGroup')" width="150">
          <template #default="{ row }">
            <el-tag size="small" effect="plain">{{ row.env }}</el-tag>
            <span class="mono group">{{ row.group }}</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('hosts.colSpec')" width="120">
          <template #default="{ row }">
            <span class="tiny">{{ row.cpuCores }}C / {{ Math.round(row.memMb / 1024) }}G</span>
            <div class="tiny muted">{{ row.os }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('hosts.colMetrics')" min-width="230">
          <template #default="{ row }">
            <template v-if="row.metrics">
              <div class="metric-row">
                <span class="metric-label">CPU</span>
                <el-progress
                  :percentage="Math.min(100, Number(row.metrics.cpuPct.toFixed(1)))"
                  :stroke-width="6"
                  :show-text="false"
                  :color="barColor(row.metrics.cpuPct)"
                  class="metric-bar"
                />
                <span class="metric-val mono">{{ row.metrics.cpuPct.toFixed(1) }}%</span>
              </div>
              <div class="metric-row">
                <span class="metric-label">MEM</span>
                <el-progress
                  :percentage="Math.min(100, Number(row.metrics.memPct.toFixed(1)))"
                  :stroke-width="6"
                  :show-text="false"
                  :color="barColor(row.metrics.memPct)"
                  class="metric-bar"
                />
                <span class="metric-val mono">{{ row.metrics.memPct.toFixed(1) }}%</span>
              </div>
            </template>
            <span v-else class="tiny muted">{{ row.metricsError ? t('hosts.collectFailed') + row.metricsError : t('hosts.noData') }}</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('hosts.colSsh')" width="150">
          <template #default="{ row }">
            <span class="mono tiny">{{ row.ssh.user }}@{{ row.ssh.port }}</span>
            <div class="tiny">
              <el-tag v-if="row.ssh.hasPassword" size="small" type="success" effect="plain">{{ t('hosts.hasPassword') }}</el-tag>
              <el-tag v-else size="small" type="info" effect="plain">{{ t('hosts.noCredential') }}</el-tag>
            </div>
          </template>
        </el-table-column>

        <el-table-column :label="t('hosts.colActions')" width="250" fixed="right">
          <template #default="{ row }">
            <el-button
              size="small"
              text
              type="primary"
              :loading="probing === row.id"
              @click="probe(row)"
            >{{ t('hosts.probe') }}</el-button>
            <el-button size="small" text type="primary" @click="openTerminal(row)">{{ t('hosts.terminal') }}</el-button>
            <template v-if="auth.canWrite">
              <el-button size="small" text @click="openEdit(row)">{{ t('hosts.edit') }}</el-button>
              <el-button size="small" text type="danger" @click="remove(row)">{{ t('hosts.delete') }}</el-button>
            </template>
          </template>
        </el-table-column>

        <template #empty>
          <div class="empty">{{ t('hosts.emptyHosts') }}</div>
        </template>
      </el-table>
    </div>

    <el-alert
      v-if="data?.metricsSource === 'mock'"
      type="warning"
      show-icon
      :closable="false"
      :title="t('hosts.mockTitle')"
      :description="t('hosts.mockDesc')"
      class="mock-alert"
    />

    <!-- 新增 / 编辑 -->
    <el-dialog v-model="dialogVisible" :title="editing ? t('hosts.editHost') : t('hosts.addHost')" width="640px" destroy-on-close>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item :label="t('hosts.hostName')">
            <el-input v-model="form.name" placeholder="web-prod-01" />
          </el-form-item>
          <el-form-item :label="t('hosts.ipAddress')">
            <el-input v-model="form.ip" placeholder="10.20.1.11" />
          </el-form-item>
          <el-form-item :label="t('hosts.env')">
            <el-select v-model="form.env" style="width: 100%">
              <el-option label="prod" value="prod" />
              <el-option label="staging" value="staging" />
              <el-option label="test" value="test" />
            </el-select>
          </el-form-item>
          <el-form-item :label="t('hosts.ansibleGroup')">
            <el-input v-model="form.group" placeholder="web" />
          </el-form-item>
          <el-form-item :label="t('hosts.cpuCores')">
            <el-input-number v-model="form.cpuCores" :min="1" :max="256" style="width: 100%" />
          </el-form-item>
          <el-form-item :label="t('hosts.memory')">
            <el-input-number v-model="form.memMb" :min="512" :max="1048576" :step="1024" style="width: 100%" />
          </el-form-item>
        </div>

        <el-divider content-position="left">
          <span class="tiny">{{ t('hosts.sshCred') }}</span>
        </el-divider>

        <div class="form-grid">
          <el-form-item :label="t('hosts.username')">
            <el-input v-model="form.sshUser" placeholder="root" />
          </el-form-item>
          <el-form-item :label="t('hosts.port')">
            <el-input-number v-model="form.sshPort" :min="1" :max="65535" style="width: 100%" />
          </el-form-item>
        </div>

        <el-form-item :label="editing ? t('hosts.passwordEdit') : t('hosts.password')">
          <el-input
            v-model="form.sshPassword"
            type="password"
            show-password
            :placeholder="editing ? t('hosts.passwordNoChange') : t('hosts.passwordCreate')"
          />
        </el-form-item>

        <el-alert
          type="info"
          :closable="false"
          show-icon
          :title="t('hosts.passwordEncryptTip')"
        />
      </el-form>

      <template #footer>
        <el-button @click="dialogVisible = false">{{ t('common.cancel') }}</el-button>
        <el-button type="primary" :loading="saving" @click="save">{{ t('common.save') }}</el-button>
      </template>
    </el-dialog>

    <HostTerminal v-model="terminalVisible" :host="terminalHost" />

    <div class="probe-list" v-if="Object.keys(probeResult).length">
      <div class="panel panel-pad">
        <div class="panel-title" style="padding: 0 0 10px">{{ t('hosts.probeResults') }}</div>
        <div v-for="(result, id) in probeResult" :key="id" class="probe-item">
          <span class="mono tiny">{{ hosts.find((h) => h.id === id)?.name ?? id }}</span>
          <el-tag :type="result.reachable && result.sshPort.reachable ? 'success' : 'danger'" size="small">
            {{ result.reachable && result.sshPort.reachable ? t('hosts.sshReachable') : t('hosts.probeUnreachable') }}
          </el-tag>
          <span v-if="result.latencyMs" class="tiny muted">{{ result.latencyMs }}ms</span>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.host-name {
  font-weight: 550;
  display: flex;
  align-items: center;
}

.host-ip {
  color: var(--ink-3);
  font-size: 12px;
  margin-top: 2px;
}

.group {
  margin-left: 6px;
  font-size: 12px;
  color: var(--ink-3);
}

.metric-row {
  display: flex;
  align-items: center;
  gap: 8px;
  margin: 2px 0;
}

.metric-label {
  width: 30px;
  font-size: 11px;
  color: var(--ink-3);
}

.metric-bar {
  flex: 1;
}

.metric-val {
  width: 48px;
  text-align: right;
  font-size: 11.5px;
}

.cached {
  margin-left: 4px;
}

.mock-alert {
  margin-top: 14px;
}

.form-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 0 16px;
}

.probe-list {
  margin-top: 14px;
}

.probe-item {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 4px 0;
}
</style>

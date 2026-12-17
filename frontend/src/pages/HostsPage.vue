<script setup lang="ts">
import { hostEnvironmentRows } from '@/lib/environmentDistribution'
import { computed, reactive, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Host, HostOverview, HostProbe } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import HostTerminal from '@/components/HostTerminal.vue'
import { toastError } from '@/lib/toast'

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

const envOptions = computed(() => hostEnvironmentRows(data.value?.items ?? []).map(row => row.name))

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
    default:
      return t('hosts.unknown')
  }
})

// ── 表单 ────────────────────────────────────────────────────

const dialogVisible = ref(false)
const editing = ref<Host | null>(null)
const saving = ref(false)

// 规格（OS / CPU / 内存）不在这里猜：留空，添加后点「探测」由后端读远端真实值并回写。
const blankForm = () => ({
  name: '',
  ip: '',
  env: '',
  os: '',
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
    os: host.os,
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
  if (!form.name || !form.ip) {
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
    toastError(e, t('hosts.saveFailed'))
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
    toastError(e, t('hosts.deleteFailed'))
  }
}

// ── 探测 ────────────────────────────────────────────────────

const probing = ref<string | null>(null)
const probeResult = reactive<Record<string, HostProbe>>({})

/** SSH 是否真的连上了：端口通只是第一步，sshError 为空才说明凭据与命令都正常。 */
function sshOk(result: HostProbe) {
  return Boolean(result.sshPort?.reachable) && !result.sshError
}

/** 内存 MB → GB。保留一位小数并去掉多余的 .0：
 *  /proc/meminfo 的 MemTotal 会小于标称值（8G 机器通常 7.2~7.4G），
 *  直接四舍五入成「7G」会让人误判机器规格。 */
function memGb(memMb: number) {
  return (memMb / 1024).toFixed(1).replace(/\.0$/, '')
}

/** 把探测到的真实规格拼成「4C / 8G · openEuler ...」；一项都没有时返回空串。 */
function specText(cpu?: number, memMb?: number, os?: string) {
  const parts: string[] = []
  if (cpu && cpu > 0) parts.push(`${cpu}C`)
  if (memMb && memMb > 0) parts.push(`${memGb(memMb)}G`)
  const cores = parts.join(' / ')
  return [cores, os].filter(Boolean).join(' · ')
}

async function probe(host: Host) {
  probing.value = host.id
  try {
    const result = await request<HostProbe>(`/api/hosts/${host.id}/probe`)
    probeResult[host.id] = result
    if (sshOk(result)) {
      const target = result.remoteHostname ? `：${result.remoteHostname}` : ''
      // 后端已把实际规格回写到主机记录，这里刷新列表让「规格」列立刻变真值。
      const spec = specText(result.actualCpuCores, result.actualMemMb, result.actualOs)
      if (spec) {
        ElMessage.success(`${t('hosts.sshReachable')}${target}（${t('hosts.specSynced')}：${spec}）`)
        void queryClient.invalidateQueries({ queryKey: ['hosts'] })
      } else {
        ElMessage.success(`${t('hosts.sshReachable')}${target}`)
      }
    } else {
      // 把后端给出的具体原因透出来，而不是笼统一句「连接不上」。
      ElMessage.warning(result.sshError || t('hosts.probeUnreachable'))
    }
  } catch (e) {
    toastError(e, t('hosts.probeFailed'))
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
          <el-tag type="success" size="small" effect="light">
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
          <el-option v-for="e in envOptions" :key="e" :label="e" :value="e" />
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
            <span class="tiny" :title="specText(row.cpuCores, row.memMb, row.os)">{{ row.cpuCores > 0 ? `${row.cpuCores}C / ${memGb(row.memMb)}G` : t('hosts.specPending') }}</span>
            <div class="tiny muted" :title="row.os">{{ row.os || t('hosts.specPending') }}</div>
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
              <el-tag v-if="row.ssh.credentialInvalid" size="small" type="danger">{{ t('hosts.invalidCredential') }}</el-tag>
              <el-tag v-else-if="row.ssh.hasPassword" size="small" type="success" effect="plain">{{ t('hosts.hasPassword') }}</el-tag>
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
            <el-select v-model="form.env" filterable allow-create default-first-option style="width: 100%" placeholder="prd / dev / staging">
              <el-option v-for="e in envOptions" :key="e" :label="e" :value="e" />
            </el-select>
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
          <el-tag :type="sshOk(result) ? 'success' : 'danger'" size="small">
            {{ sshOk(result) ? t('hosts.sshReachable') : t('hosts.probeUnreachable') }}
          </el-tag>
          <!-- 连通时展示远端主机名（证明连的就是这台机器）；失败时展示具体原因 -->
          <span v-if="sshOk(result) && result.remoteHostname" class="tiny muted">{{ result.remoteHostname }}</span>
          <span v-else-if="result.sshError" class="tiny muted">{{ result.sshError }}</span>
          <!-- 9100 只影响 node_exporter 拉取；SSH 直连采集用不到，标灰不当失败处理 -->
          <span v-if="!result.exporterPort?.reachable" class="tiny muted" :title="t('hosts.exporterHint')">
            {{ t('hosts.exporterClosed') }}
          </span>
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

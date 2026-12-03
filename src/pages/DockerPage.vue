<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import DockerTerminal from '@/components/DockerTerminal.vue'
import { request } from '@/lib/api'
import type { DockerContainer, DockerHost, DockerImage, DockerSummary } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const auth = useAuthStore()

type TabKey = 'envs' | 'containers' | 'images'

const activeTab = ref<TabKey>('envs')
const activeHostId = ref('')
const hostKeyword = ref('')
const containerKeyword = ref('')
const containerFilter = ref<'all' | 'running' | 'stopped' | 'paused'>('all')
const imageKeyword = ref('')
const imageSelection = ref<DockerImage[]>([])
const updatedAt = ref('')
const actionBusy = ref('')

// ── 环境列表 ────────────────────────────────────────────────

const hostsQuery = useQuery({
  queryKey: ['docker-hosts'],
  queryFn: () => request<{ items: DockerHost[] }>('/api/docker/hosts'),
  refetchInterval: 30_000,
})

const hosts = computed(() => hostsQuery.data.value?.items ?? [])

watch(hosts, (list) => {
  if (!activeHostId.value && list.length) activeHostId.value = list[0].id
  if (activeHostId.value && !list.some((h) => h.id === activeHostId.value)) {
    activeHostId.value = list[0]?.id ?? ''
  }
}, { immediate: true })

const activeHost = computed(() => hosts.value.find((h) => h.id === activeHostId.value) ?? null)

const filteredHosts = computed(() => {
  const kw = hostKeyword.value.trim().toLowerCase()
  if (!kw) return hosts.value
  return hosts.value.filter((h) => [h.name, h.ipAddress, h.description]
    .some((v) => (v ?? '').toLowerCase().includes(kw)))
})

const onlineCount = computed(() => hosts.value.filter((h) => h.status === 'connected').length)

// ── 环境概要 ────────────────────────────────────────────────

const summaryQuery = useQuery({
  queryKey: ['docker-summary', activeHostId],
  queryFn: () => request<{ summary: DockerSummary }>(`/api/docker/hosts/${activeHostId.value}/summary`),
  enabled: computed(() => Boolean(activeHostId.value)),
  retry: false,
  staleTime: 20_000,
})

const summary = computed<DockerSummary | null>(() => summaryQuery.data.value?.summary ?? null)

const overviewStats = computed(() => [
  { label: t('docker.running'), value: summary.value?.containersRunning ?? 0, tab: 'containers' as TabKey },
  { label: t('docker.stopped'), value: summary.value?.containersStopped ?? 0, tab: 'containers' as TabKey },
  { label: t('docker.imagesCount'), value: summary.value?.images ?? 0, tab: 'images' as TabKey },
])

function formatMemory(bytes?: number): string {
  if (!bytes) return '—'
  const gib = bytes / 1024 ** 3
  return gib >= 1 ? `${gib.toFixed(1)} GiB` : `${(bytes / 1024 ** 2).toFixed(0)} MiB`
}

// ── 容器 / 镜像 ─────────────────────────────────────────────

const containersQuery = useQuery({
  queryKey: ['docker-containers', activeHostId],
  queryFn: () => request<{ items: DockerContainer[] }>(`/api/docker/hosts/${activeHostId.value}/containers`),
  enabled: computed(() => Boolean(activeHostId.value) && (activeTab.value === 'containers' || activeTab.value === 'envs')),
  refetchInterval: 20_000,
})

const imagesQuery = useQuery({
  queryKey: ['docker-images', activeHostId],
  queryFn: () => request<{ items: DockerImage[] }>(`/api/docker/hosts/${activeHostId.value}/images`),
  enabled: computed(() => Boolean(activeHostId.value) && activeTab.value === 'images'),
  refetchInterval: 30_000,
})

const containers = computed(() => containersQuery.data.value?.items ?? [])
const images = computed(() => imagesQuery.data.value?.items ?? [])

const filteredContainers = computed(() => {
  const kw = containerKeyword.value.trim().toLowerCase()
  return containers.value.filter((item) => {
    if (containerFilter.value === 'running' && item.state !== 'running') return false
    if (containerFilter.value === 'stopped' && item.state === 'running') return false
    if (containerFilter.value === 'paused' && item.state !== 'paused') return false
    if (!kw) return true
    return [item.name, item.image, item.ports, item.id].some((v) => (v ?? '').toLowerCase().includes(kw))
  })
})

const filteredImages = computed(() => {
  const kw = imageKeyword.value.trim().toLowerCase()
  if (!kw) return images.value
  return images.value.filter((item) => [item.repository, item.tag, item.id]
    .some((v) => (v ?? '').toLowerCase().includes(kw)))
})

function stateTone(state: string): 'success' | 'warning' | 'danger' | 'info' {
  if (state === 'running') return 'success'
  if (state === 'paused' || state === 'restarting') return 'warning'
  if (state === 'dead') return 'danger'
  return 'info'
}

function isDangling(item: DockerImage): boolean {
  return item.dangling
}

function switchTab(tab: TabKey) {
  activeTab.value = tab
  if (tab !== 'envs') refreshResources()
}

function selectHost(id: string) {
  activeHostId.value = id
}

function markUpdated() {
  updatedAt.value = new Date().toLocaleTimeString()
}

async function refreshResources() {
  if (!activeHostId.value) return
  await Promise.all([
    containersQuery.refetch(),
    activeTab.value === 'images' ? imagesQuery.refetch() : Promise.resolve(),
    summaryQuery.refetch(),
  ])
  markUpdated()
}

function refreshAll() {
  hostsQuery.refetch()
  refreshResources()
}

// ── 环境表单 ────────────────────────────────────────────────

const envDialogVisible = ref(false)
const editingHostId = ref('')
const savingEnv = ref(false)
const testingId = ref('')

const envForm = reactive({
  name: '', ipAddress: '', sshPort: 22, sshUser: 'root', sshPassword: '', description: '',
})

function resetEnvForm() {
  Object.assign(envForm, { name: '', ipAddress: '', sshPort: 22, sshUser: 'root', sshPassword: '', description: '' })
}

function openCreateEnv() {
  editingHostId.value = ''
  resetEnvForm()
  envDialogVisible.value = true
}

function openEditEnv(row: DockerHost) {
  editingHostId.value = row.id
  Object.assign(envForm, {
    name: row.name, ipAddress: row.ipAddress, sshPort: row.sshPort || 22,
    sshUser: row.sshUser || 'root', sshPassword: '', description: row.description,
  })
  envDialogVisible.value = true
}

async function saveEnv() {
  if (!envForm.name.trim()) { ElMessage.warning(t('docker.nameRequired')); return }
  if (!/^(\d{1,3}\.){3}\d{1,3}$/.test(envForm.ipAddress.trim()) && !envForm.ipAddress.includes(':')) {
    ElMessage.warning(t('docker.ipRequired')); return
  }
  savingEnv.value = true
  try {
    await request(editingHostId.value ? `/api/docker/hosts/${editingHostId.value}` : '/api/docker/hosts', {
      method: editingHostId.value ? 'PATCH' : 'POST',
      body: { ...envForm },
    })
    ElMessage.success(t('docker.saved'))
    envDialogVisible.value = false
    await hostsQuery.refetch()
  } catch (e) {
    toastError(e, t('docker.opFailed'))
  } finally {
    savingEnv.value = false
  }
}

async function testHost(row: DockerHost) {
  testingId.value = row.id
  try {
    const res = await request<{ result: { ok: boolean; message: string; version: string; latencyMs: number } }>(
      `/api/docker/hosts/${row.id}/test`, { method: 'POST' },
    )
    if (res.result.ok) {
      ElMessage.success(`${res.result.message}${res.result.version ? ' · ' + res.result.version : ''}`)
    } else {
      ElMessage.warning(res.result.message)
    }
    hostsQuery.refetch()
    if (row.id === activeHostId.value) summaryQuery.refetch()
  } catch (e) {
    toastError(e, t('docker.testFail'))
  } finally {
    testingId.value = ''
  }
}

async function removeHost(row: DockerHost) {
  try {
    await ElMessageBox.confirm(t('docker.deleteEnvConfirm', { name: row.name }), t('docker.remove'), { type: 'warning' })
  } catch { return }
  try {
    await request(`/api/docker/hosts/${row.id}`, { method: 'DELETE' })
    ElMessage.success(t('docker.deleted'))
    hostsQuery.refetch()
  } catch (e) {
    toastError(e, t('docker.opFailed'))
  }
}

// ── 容器操作 ────────────────────────────────────────────────

async function containerAction(row: DockerContainer, action: string) {
  actionBusy.value = action
  try {
    await request(`/api/docker/hosts/${activeHostId.value}/containers/${encodeURIComponent(row.id)}/action`, {
      method: 'POST', body: { action },
    })
    ElMessage.success(t('docker.containerActionDone'))
    await refreshResources()
  } catch (e) {
    toastError(e, t('docker.opFailed'))
  } finally {
    actionBusy.value = ''
  }
}

async function removeContainer(row: DockerContainer) {
  try {
    await ElMessageBox.confirm(t('docker.removeContainerConfirm', { name: row.name }), t('docker.remove'), { type: 'warning' })
  } catch { return }
  try {
    await request(`/api/docker/hosts/${activeHostId.value}/containers/${encodeURIComponent(row.id)}`, {
      method: 'DELETE', body: { force: true },
    })
    ElMessage.success(t('docker.deleted'))
    await refreshResources()
  } catch (e) {
    toastError(e, t('docker.opFailed'))
  }
}

// ── 日志 / 详情 / 终端 ──────────────────────────────────────

const logsVisible = ref(false)
const logsLoading = ref(false)
const logTarget = ref<DockerContainer | null>(null)
const logText = ref('')
const logTail = ref(300)

async function openLogs(row: DockerContainer) {
  logTarget.value = row
  logsVisible.value = true
  await loadLogs()
}

async function loadLogs() {
  if (!logTarget.value || !activeHostId.value) return
  logsLoading.value = true
  try {
    const res = await request<{ logs: string }>(
      `/api/docker/hosts/${activeHostId.value}/containers/${encodeURIComponent(logTarget.value.id)}/logs?tail=${logTail.value}`,
    )
    logText.value = res.logs?.trimEnd() || t('docker.emptyContainers')
  } catch (e) {
    logText.value = e instanceof Error ? e.message : t('docker.opFailed')
  } finally {
    logsLoading.value = false
  }
}

const inspectVisible = ref(false)
const inspectLoading = ref(false)
const inspectTarget = ref<DockerContainer | DockerImage | null>(null)
const inspectName = ref('')
const inspectJSON = ref('')

async function openInspect(row: DockerContainer | DockerImage, isImage = false) {
  inspectTarget.value = row
  inspectName.value = isImage ? `${(row as DockerImage).repository}:${(row as DockerImage).tag}` : (row as DockerContainer).name
  inspectJSON.value = ''
  inspectVisible.value = true
  inspectLoading.value = true
  try {
    if (isImage) {
      // 镜像详情没有单独接口：复用镜像列表字段做只读说明。
      inspectJSON.value = JSON.stringify(row, null, 2)
    } else {
      const res = await request<{ inspect: unknown }>(
        `/api/docker/hosts/${activeHostId.value}/containers/${encodeURIComponent((row as DockerContainer).id)}/inspect`,
      )
      inspectJSON.value = JSON.stringify(res.inspect, null, 2)
    }
  } catch (e) {
    inspectJSON.value = e instanceof Error ? e.message : t('docker.opFailed')
  } finally {
    inspectLoading.value = false
  }
}

const terminalVisible = ref(false)
const terminalTarget = ref<DockerContainer | null>(null)

function openTerminal(row: DockerContainer) {
  terminalTarget.value = row
  terminalVisible.value = true
}

async function copyText(text: string) {
  if (!text) return
  try {
    await navigator.clipboard.writeText(text)
    ElMessage.success(t('docker.copied'))
  } catch {
    ElMessage.warning(t('terminal.clipboardDenied'))
  }
}

// ── 镜像操作 ────────────────────────────────────────────────

async function removeSelectedImages() {
  if (!imageSelection.value.length) return
  try {
    await ElMessageBox.confirm(
      t('docker.removeImageConfirm', { n: imageSelection.value.length }), t('docker.remove'), { type: 'warning' },
    )
  } catch { return }
  try {
    await request(`/api/docker/hosts/${activeHostId.value}/images/remove`, {
      method: 'POST', body: { ids: imageSelection.value.map((item) => item.id) },
    })
    ElMessage.success(t('docker.deleted'))
    imageSelection.value = []
    await refreshResources()
  } catch (e) {
    toastError(e, t('docker.opFailed'))
  }
}

async function removeImage(row: DockerImage) {
  imageSelection.value = [row]
  await removeSelectedImages()
}

async function pruneImages() {
  try {
    await ElMessageBox.confirm(t('docker.pruneConfirm'), t('docker.prune'), { type: 'warning' })
  } catch { return }
  try {
    await request(`/api/docker/hosts/${activeHostId.value}/images/prune`, { method: 'POST' })
    ElMessage.success(t('docker.pruneDone'))
    await refreshResources()
  } catch (e) {
    toastError(e, t('docker.opFailed'))
  }
}

function handleContainerCommand(command: string, row: DockerContainer) {
  switch (command) {
    case 'logs': openLogs(row); break
    case 'terminal': openTerminal(row); break
    case 'inspect': openInspect(row); break
    case 'remove': removeContainer(row); break
    default: containerAction(row, command)
  }
}

</script>

<template>
  <div class="page docker-page">
    <section class="hero">
      <div class="hero-main">
        <span class="hero-icon"><el-icon><Platform /></el-icon></span>
        <div>
          <h1 class="hero-title">{{ t('docker.title') }}</h1>
          <p class="hero-desc">{{ t('docker.desc') }}</p>
        </div>
      </div>
      <div class="hero-actions">
        <span class="tiny muted">{{ t('docker.envCount', { n: hosts.length }) }} · {{ t('docker.onlineCount', { n: onlineCount }) }}</span>
        <el-button :loading="hostsQuery.isFetching.value" @click="refreshAll">
          <el-icon><Refresh /></el-icon>{{ t('docker.refresh') }}
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreateEnv">
          <el-icon><Plus /></el-icon>{{ t('docker.addEnv') }}
        </el-button>
      </div>
    </section>

    <div class="tabs-bar">
      <button type="button" class="tab-btn" :class="{ active: activeTab === 'envs' }" @click="switchTab('envs')">
        <el-icon><OfficeBuilding /></el-icon><span>{{ t('docker.tabEnvs') }}</span>
        <span v-if="hosts.length" class="tab-count">{{ hosts.length }}</span>
      </button>
      <button type="button" class="tab-btn" :class="{ active: activeTab === 'containers' }" @click="switchTab('containers')">
        <el-icon><Box /></el-icon><span>{{ t('docker.tabContainers') }}</span>
        <span v-if="containers.length" class="tab-count">{{ containers.length }}</span>
      </button>
      <button type="button" class="tab-btn" :class="{ active: activeTab === 'images' }" @click="switchTab('images')">
        <el-icon><Files /></el-icon><span>{{ t('docker.tabImages') }}</span>
        <span v-if="images.length" class="tab-count">{{ images.length }}</span>
      </button>
    </div>

    <!-- 环境管理 -->
    <section v-if="activeTab === 'envs'" class="cluster-layout">
      <div class="cluster-cards" v-loading="hostsQuery.isLoading.value">
        <div class="cluster-search">
          <el-input v-model="hostKeyword" clearable :placeholder="t('docker.envSearch')">
            <template #prefix><el-icon><Search /></el-icon></template>
          </el-input>
        </div>

        <article
          v-for="h in filteredHosts"
          :key="h.id"
          class="cluster-card"
          :class="{ selected: h.id === activeHostId, offline: h.status !== 'connected' }"
          @click="selectHost(h.id)"
        >
          <header class="cluster-card-head">
            <span class="dot" :class="h.status === 'connected' ? 'dot-ok' : h.status === 'failed' ? 'dot-bad' : 'dot-idle'"></span>
            <strong class="cluster-name" :title="h.name">{{ h.name }}</strong>
            <el-tag size="small" effect="plain" :type="h.status === 'connected' ? 'success' : 'info'">
              {{ h.status === 'connected' ? t('docker.online') : t('docker.offline') }}
            </el-tag>
          </header>
          <div class="cluster-api mono">{{ h.ipAddress }}:{{ h.sshPort || 22 }}</div>
          <p class="cluster-desc">{{ h.description || t('docker.noDescription') }}</p>
          <div v-if="h.lastError" class="tiny err-text">{{ h.lastError }}</div>
          <footer class="cluster-card-foot">
            <span class="tiny muted mono">Docker {{ h.dockerVersion || '—' }}</span>
            <div class="cluster-ops" @click.stop>
              <el-button link size="small" :loading="testingId === h.id" @click="testHost(h)">{{ t('docker.test') }}</el-button>
              <el-button v-if="auth.canWrite" link size="small" @click="openEditEnv(h)">{{ t('docker.editEnv') }}</el-button>
              <el-button v-if="auth.canWrite" link size="small" type="danger" @click="removeHost(h)">{{ t('docker.remove') }}</el-button>
            </div>
          </footer>
        </article>

        <el-empty v-if="!hosts.length && !hostsQuery.isLoading.value" :description="t('docker.emptyEnvs')" :image-size="76">
          <el-button v-if="auth.canWrite" type="primary" @click="openCreateEnv">{{ t('docker.addEnv') }}</el-button>
        </el-empty>
      </div>

      <aside class="cluster-panel" v-loading="summaryQuery.isFetching.value">
        <template v-if="activeHost">
          <div class="panel-head">
            <div class="panel-head-copy">
              <span class="tiny muted">{{ t('docker.selectEnv') }}</span>
              <strong class="panel-cluster-name">{{ activeHost.name }}</strong>
            </div>
            <el-tag effect="plain" :type="activeHost.status === 'connected' ? 'success' : 'info'">
              {{ activeHost.status === 'connected' ? t('docker.online') : t('docker.offline') }}
            </el-tag>
          </div>

          <div class="capacity-title">{{ t('docker.summary') }}</div>
          <div class="capacity-cards">
            <div class="capacity-card">
              <span class="capacity-label">{{ t('docker.serverVersion') }}</span>
              <strong class="capacity-value small">{{ summary?.serverVersion || activeHost.dockerVersion || '—' }}</strong>
            </div>
            <div class="capacity-card">
              <span class="capacity-label">{{ t('docker.cpus') }}</span>
              <strong class="capacity-value">{{ summary?.cpus ?? '—' }}</strong>
            </div>
          </div>

          <div class="stat-mini-grid three">
            <button
              v-for="stat in overviewStats"
              :key="stat.label"
              type="button"
              class="stat-mini btn"
              @click="switchTab(stat.tab)"
            >
              <span>{{ stat.label }}</span>
              <strong>{{ stat.value }}</strong>
            </button>
          </div>

          <dl class="panel-meta">
            <div><dt>{{ t('docker.os') }}</dt><dd :title="summary?.os">{{ summary?.os || '—' }}</dd></div>
            <div><dt>{{ t('docker.kernel') }}</dt><dd :title="summary?.kernel">{{ summary?.kernel || '—' }}</dd></div>
            <div><dt>{{ t('docker.storageDriver') }}</dt><dd>{{ summary?.storageDriver || '—' }}</dd></div>
            <div><dt>{{ t('docker.memory') }}</dt><dd>{{ formatMemory(summary?.memoryBytes) }}</dd></div>
            <div><dt>{{ t('docker.rootDir') }}</dt><dd class="mono" :title="summary?.rootDir">{{ summary?.rootDir || '—' }}</dd></div>
          </dl>
        </template>
        <el-empty v-else :description="t('docker.selectEnvHint')" :image-size="70" />
      </aside>
    </section>

    <!-- 容器 -->
    <section v-else-if="activeTab === 'containers'" class="panel resource-shell">
      <div class="resource-toolbar">
        <el-select v-model="activeHostId" class="cluster-select" :placeholder="t('docker.selectEnv')">
          <el-option v-for="h in hosts" :key="h.id" :value="h.id" :label="`${h.name} · ${h.ipAddress}`" />
        </el-select>
        <el-input v-model="containerKeyword" clearable :placeholder="t('docker.containerSearch')" class="resource-search">
          <template #prefix><el-icon><Search /></el-icon></template>
        </el-input>
        <el-select v-model="containerFilter" class="ns-select">
          <el-option :label="t('docker.all')" value="all" />
          <el-option :label="t('docker.running')" value="running" />
          <el-option :label="t('docker.stopped')" value="stopped" />
          <el-option :label="t('docker.paused')" value="paused" />
        </el-select>
        <div class="toolbar-right">
          <span v-if="updatedAt" class="tiny muted">{{ t('docker.updatedAt', { time: updatedAt }) }}</span>
          <el-button :loading="containersQuery.isFetching.value" @click="refreshResources"><el-icon><Refresh /></el-icon></el-button>
        </div>
      </div>

      <div class="resource-body">
        <el-alert v-if="containersQuery.error.value" type="error" :closable="false" show-icon
          :title="containersQuery.error.value instanceof Error ? containersQuery.error.value.message : String(containersQuery.error.value)" class="resource-alert" />
        <el-table :data="filteredContainers" size="small" v-loading="containersQuery.isFetching.value" row-key="id">
          <el-table-column :label="t('docker.containerName')" min-width="210" show-overflow-tooltip>
            <template #default="{ row }">
              <div class="container-name">
                <span class="dot" :class="row.state === 'running' ? 'dot-ok' : row.state === 'paused' ? 'dot-warn' : 'dot-idle'"></span>
                <button class="name-link" @click.stop="openInspect(row)">{{ row.name }}</button>
              </div>
              <span class="tiny muted mono">{{ String(row.id).slice(0, 12) }}</span>
            </template>
          </el-table-column>
          <el-table-column prop="image" :label="t('docker.imageName')" min-width="200" show-overflow-tooltip />
          <el-table-column :label="t('docker.state')" width="170">
            <template #default="{ row }">
              <el-tag size="small" :type="stateTone(row.state)" effect="plain">{{ row.state }}</el-tag>
              <div class="tiny muted" :title="row.status">{{ row.status }}</div>
            </template>
          </el-table-column>
          <el-table-column prop="ports" :label="t('docker.ports')" min-width="170" show-overflow-tooltip />
          <el-table-column prop="runningFor" :label="t('docker.createdAt')" width="150" show-overflow-tooltip />
          <el-table-column :label="t('docker.actions')" width="150" fixed="right">
            <template #default="{ row }">
              <div class="row-actions">
                <el-button v-if="row.state !== 'running'" link size="small" :loading="actionBusy === 'start'" @click="containerAction(row, 'start')">{{ t('docker.start') }}</el-button>
                <el-button v-else link size="small" :loading="actionBusy === 'stop'" @click="containerAction(row, 'stop')">{{ t('docker.stop') }}</el-button>
                <el-button link size="small" @click="openLogs(row)">{{ t('docker.logs') }}</el-button>
                <el-dropdown trigger="click" @command="(cmd: string) => handleContainerCommand(cmd, row)">
                  <el-button link size="small"><el-icon><MoreFilled /></el-icon></el-button>
                  <template #dropdown>
                    <el-dropdown-menu>
                      <el-dropdown-item command="restart"><el-icon><RefreshRight /></el-icon>{{ t('docker.restart') }}</el-dropdown-item>
                      <el-dropdown-item command="pause"><el-icon><VideoPause /></el-icon>{{ t('docker.pause') }}</el-dropdown-item>
                      <el-dropdown-item command="unpause"><el-icon><VideoPlay /></el-icon>{{ t('docker.unpause') }}</el-dropdown-item>
                      <el-dropdown-item v-if="auth.canWrite" command="terminal"><el-icon><Monitor /></el-icon>{{ t('docker.terminal') }}</el-dropdown-item>
                      <el-dropdown-item command="inspect"><el-icon><Document /></el-icon>{{ t('docker.inspect') }}</el-dropdown-item>
                      <el-dropdown-item v-if="auth.canWrite" command="remove" divided>
                        <span class="danger-text"><el-icon><Delete /></el-icon>{{ t('docker.remove') }}</span>
                      </el-dropdown-item>
                    </el-dropdown-menu>
                  </template>
                </el-dropdown>
              </div>
            </template>
          </el-table-column>
          <template #empty><div class="empty tiny">{{ t('docker.emptyContainers') }}</div></template>
        </el-table>
      </div>
    </section>

    <!-- 镜像 -->
    <section v-else class="panel resource-shell">
      <div class="resource-toolbar">
        <el-select v-model="activeHostId" class="cluster-select" :placeholder="t('docker.selectEnv')">
          <el-option v-for="h in hosts" :key="h.id" :value="h.id" :label="`${h.name} · ${h.ipAddress}`" />
        </el-select>
        <el-input v-model="imageKeyword" clearable :placeholder="t('docker.imageSearch')" class="resource-search">
          <template #prefix><el-icon><Search /></el-icon></template>
        </el-input>
        <div class="toolbar-right">
          <span v-if="updatedAt" class="tiny muted">{{ t('docker.updatedAt', { time: updatedAt }) }}</span>
          <el-button v-if="auth.canWrite" :disabled="!activeHostId" @click="pruneImages">{{ t('docker.prune') }}</el-button>
          <el-button v-if="auth.canWrite" type="danger" plain :disabled="!imageSelection.length" @click="removeSelectedImages">
            {{ t('docker.remove') }} {{ imageSelection.length || '' }}
          </el-button>
          <el-button :loading="imagesQuery.isFetching.value" @click="refreshResources"><el-icon><Refresh /></el-icon></el-button>
        </div>
      </div>

      <div class="resource-body">
        <el-alert v-if="imagesQuery.error.value" type="error" :closable="false" show-icon
          :title="imagesQuery.error.value instanceof Error ? imagesQuery.error.value.message : String(imagesQuery.error.value)" class="resource-alert" />
        <el-table
          :data="filteredImages"
          size="small"
          v-loading="imagesQuery.isFetching.value"
          row-key="id"
          @selection-change="imageSelection = $event"
        >
          <el-table-column v-if="auth.canWrite" type="selection" width="42" />
          <el-table-column :label="t('docker.repository')" min-width="240" show-overflow-tooltip>
            <template #default="{ row }">
              <button class="name-link" @click.stop="openInspect(row, true)">{{ row.repository }}</button>
              <span class="tiny muted mono">{{ String(row.id).slice(0, 19) }}</span>
            </template>
          </el-table-column>
          <el-table-column :label="t('docker.tag')" width="150">
            <template #default="{ row }">
              <el-tag size="small" effect="plain" :type="isDangling(row) ? 'warning' : 'info'">{{ row.tag }}</el-tag>
            </template>
          </el-table-column>
          <el-table-column prop="size" :label="t('docker.size')" width="110" />
          <el-table-column prop="createdSince" :label="t('docker.createdAt')" min-width="160" show-overflow-tooltip />
          <el-table-column :label="t('docker.actions')" width="110" fixed="right">
            <template #default="{ row }">
              <div class="row-actions">
                <el-button link size="small" @click="openInspect(row, true)">{{ t('docker.inspect') }}</el-button>
                <el-button v-if="auth.canWrite" link size="small" type="danger" @click="removeImage(row)">{{ t('docker.remove') }}</el-button>
              </div>
            </template>
          </el-table-column>
          <template #empty><div class="empty tiny">{{ t('docker.emptyImages') }}</div></template>
        </el-table>
      </div>
    </section>

    <!-- 环境表单 -->
    <el-dialog v-model="envDialogVisible" :title="editingHostId ? t('docker.editEnv') : t('docker.addEnv')" width="560px" destroy-on-close>
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item :label="t('docker.name')">
            <el-input v-model="envForm.name" :placeholder="t('docker.namePlaceholder')" maxlength="80" />
          </el-form-item>
          <el-form-item :label="t('docker.ip')">
            <el-input v-model="envForm.ipAddress" placeholder="10.0.0.10" />
          </el-form-item>
        </div>
        <div class="form-grid">
          <el-form-item :label="t('docker.sshPort')">
            <el-input-number v-model="envForm.sshPort" :min="1" :max="65535" controls-position="right" style="width: 100%" />
          </el-form-item>
          <el-form-item :label="t('docker.sshUser')">
            <el-input v-model="envForm.sshUser" placeholder="root" />
          </el-form-item>
        </div>
        <el-form-item :label="t('docker.sshPassword')">
          <el-input v-model="envForm.sshPassword" type="password" show-password autocomplete="new-password"
            :placeholder="editingHostId ? t('docker.passwordKeep') : '••••••••'" />
        </el-form-item>
        <el-form-item :label="t('docker.description')">
          <el-input v-model="envForm.description" type="textarea" :rows="2" maxlength="200" />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="envDialogVisible = false">{{ t('docker.cancel') }}</el-button>
        <el-button type="primary" :loading="savingEnv" @click="saveEnv">{{ t('docker.save') }}</el-button>
      </template>
    </el-dialog>

    <!-- 日志 -->
    <el-dialog v-model="logsVisible" :title="t('docker.logTitle', { name: logTarget?.name })" width="960px" top="5vh" destroy-on-close>
      <div class="log-toolbar">
        <el-select v-model="logTail" size="small" class="tail-select" @change="loadLogs">
          <el-option :label="`${100}`" :value="100" />
          <el-option :label="`${300}`" :value="300" />
          <el-option :label="`${500}`" :value="500" />
          <el-option :label="`${1000}`" :value="1000" />
        </el-select>
        <span class="tiny muted mono">{{ logTarget?.name }}</span>
        <div class="log-toolbar-right">
          <el-button size="small" :loading="logsLoading" @click="loadLogs"><el-icon><Refresh /></el-icon>{{ t('docker.refresh') }}</el-button>
        </div>
      </div>
      <pre v-loading="logsLoading" class="log-view pod-log-view">{{ logText }}</pre>
      <template #footer>
        <div class="dialog-foot">
          <span></span>
          <div class="dialog-actions">
            <el-button size="small" type="primary" :disabled="!logText" @click="copyText(logText)">{{ t('docker.copy') }}</el-button>
            <el-button size="small" @click="logsVisible = false">{{ t('docker.close') }}</el-button>
          </div>
        </div>
      </template>
    </el-dialog>

    <!-- 详情 -->
    <el-dialog v-model="inspectVisible" :title="t('docker.detailTitle', { name: inspectName })" width="880px" top="5vh" destroy-on-close>
      <pre v-loading="inspectLoading" class="inspect-json mono">{{ inspectJSON }}</pre>
      <template #footer>
        <div class="dialog-foot">
          <span></span>
          <div class="dialog-actions">
            <el-button size="small" type="primary" :disabled="!inspectJSON" @click="copyText(inspectJSON)">{{ t('docker.copy') }}</el-button>
            <el-button size="small" @click="inspectVisible = false">{{ t('docker.close') }}</el-button>
          </div>
        </div>
      </template>
    </el-dialog>

    <DockerTerminal
      v-model="terminalVisible"
      :host-id="activeHostId"
      :container="terminalTarget ? { id: terminalTarget.id, name: terminalTarget.name } : null"
    />
  </div>
</template>

<style scoped>
.container-name {
  display: flex;
  align-items: center;
  gap: 6px;
}

.row-actions {
  display: flex;
  align-items: center;
  gap: 2px;
}

.capacity-value.small {
  font-size: 14px;
  word-break: break-all;
}

.stat-mini.btn {
  cursor: pointer;
  text-align: left;
  transition: border-color 0.16s ease, background 0.16s ease;
}

.stat-mini.btn:hover {
  border-color: rgba(96, 165, 250, 0.5);
  background: var(--surface-3);
}

.inspect-json {
  margin: 0;
  max-height: 62vh;
  overflow: auto;
  padding: 14px 16px;
  border-radius: 10px;
  background: #0b1220;
  color: #d7e0ee;
  font-size: 12px;
  line-height: 1.6;
  white-space: pre-wrap;
}
</style>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRouter } from 'vue-router'
import { useQuery } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import { deploymentRows, hostEnvironmentRows } from '@/lib/environmentDistribution'
import type { HostOverview, K8sCluster, K8sResourceList, OverviewResponse, Release, Service, Approval, Finding } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import ReleaseStatusTag from '@/components/ReleaseStatusTag.vue'

const { t } = useI18n()
const router = useRouter()
const auth = useAuthStore()

const { data, isLoading } = useQuery({
  queryKey: ['dashboard'],
  queryFn: () => request<OverviewResponse>('/api/dashboard/overview'),
  refetchInterval: 20_000,
})

const { data: releaseData } = useQuery({
  queryKey: ['dashboard-releases'],
  queryFn: () => request<{ items: Release[] }>('/api/releases?limit=200'),
  refetchInterval: 60_000,
})
const { data: serviceData, isPending: servicesPending, isError: servicesError } = useQuery({
  queryKey: ['dashboard-services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
  refetchInterval: 60_000,
})
const { data: approvalData } = useQuery({
  queryKey: ['dashboard-approvals'],
  queryFn: () => request<{ items: Approval[] }>('/api/approvals?status=pending'),
  refetchInterval: 30_000,
})
const { data: aiopsStats } = useQuery({
  queryKey: ['dashboard-aiops-stats'],
  queryFn: () => request<{ stats: Record<string, number> }>('/api/aiops/stats'),
  refetchInterval: 30_000,
})
const { data: findingData } = useQuery({
  queryKey: ['dashboard-findings'],
  queryFn: () => request<{ items: Finding[] }>('/api/aiops/findings?status=open&limit=5'),
  refetchInterval: 30_000,
})

const sourceLabel = computed(() => {
  switch (data.value?.metricsSource) {
    case 'ssh':
      return t('dashboard.sourceSsh')
    case 'prometheus':
      return t('dashboard.sourcePrometheus')
    default:
      return t('dashboard.sourceUnknown')
  }
})

function openRelease(release: Release) {
  router.push({ name: 'release-detail', params: { id: release.id } })
}

function shortTime(value: string | null) {
  if (!value) return '—'
  const d = new Date(value)
  return `${d.getMonth() + 1}/${d.getDate()} ${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

const hostBar = computed(() => {
  const h = data.value?.hosts
  if (!h || h.total === 0) return 0
  return Math.round((h.online / h.total) * 100)
})

/** 最近 14 天发布趋势：成功 / 失败按天聚合。 */
const trend = computed(() => {
  const map = new Map<string, { success: number; failed: number }>()
  const days: { key: string; label: string; success: number; failed: number }[] = []
  for (let i = 13; i >= 0; i--) {
    const d = new Date()
    d.setDate(d.getDate() - i)
    const key = `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`
    map.set(key, { success: 0, failed: 0 })
    days.push({ key, label: `${d.getMonth() + 1}/${d.getDate()}`, success: 0, failed: 0 })
  }
  for (const r of releaseData.value?.items ?? []) {
    const key = (r.createdAt || '').slice(0, 10)
    const bucket = map.get(key)
    if (!bucket) continue
    if (r.status === 'success') bucket.success++
    else if (r.status === 'failed') bucket.failed++
  }
  for (const day of days) {
    const b = map.get(day.key)
    if (b) { day.success = b.success; day.failed = b.failed }
  }
  return days
})
const trendMax = computed(() => Math.max(1, ...trend.value.map((d) => d.success + d.failed)))

const trendBar = (day: { success: number; failed: number }, index: number) => {
  const total = day.success + day.failed
  const w = 300 / 14
  return { x: 6 + index * w + 2, w: Math.max(2, w - 5), h: (total / trendMax.value) * 70 }
}
const barX = (index: number) => 6 + index * (300 / 14) + 2
const barH = (value: number) => (value / trendMax.value) * 70
const envPct = (count: number) => Math.round((count / envMax.value) * 100)

const envSource = ref<'hosts' | 'k8s' | 'targets'>('hosts')
const live = computed(() => envSource.value === 'k8s')
const showHosts = computed(() => envSource.value === 'hosts')
const { data: hostData, isPending: hostsPending, isError: hostsError } = useQuery({
  queryKey: ['hosts'],
  queryFn: () => request<HostOverview>('/api/hosts'),
  enabled: showHosts,
  refetchInterval: 30_000,
})
const { data: runtime, isError: runtimeError, isPending: runtimePending } = useQuery({
  queryKey: ['dashboard-deployments'],
  enabled: live,
  refetchInterval: 30_000,
  retry: false,
  queryFn: async () => {
    const { items } = await request<{ items: K8sCluster[] }>('/api/k8s')
    const clusters = items.filter(c => c.enabled)
    const results = await Promise.allSettled(clusters.map(async c => {
      const { list } = await request<{ list: K8sResourceList }>(`/api/k8s/${c.id}/resources/deployments`)
      return deploymentRows(list.items).map(row => ({
        ...row, name: clusters.length > 1 ? `${c.name} / ${row.name}` : row.name,
      }))
    }))
    return {
      rows: results.flatMap(r => r.status === 'fulfilled' ? r.value : []),
      failed: clusters.filter((_, i) => results[i].status === 'rejected').map(c => c.name),
      enabled: clusters.length,
    }
  },
})
const envRows = computed<{ name: string; total: number; ready?: number }[]>(() => {
  if (showHosts.value) return hostEnvironmentRows(hostData.value?.items ?? [])
  if (live.value) return runtimeError.value ? [] : runtime.value?.rows ?? []
  const counts = new Map<string, number>()
  for (const svc of serviceData.value?.items ?? []) {
    for (const env of new Set(svc.targets?.map(target => target.env))) {
      counts.set(env, (counts.get(env) ?? 0) + 1)
    }
  }
  return [...counts].map(([name, total]) => ({ name, total }))
})
const envMax = computed(() => Math.max(1, ...envRows.value.map(row => row.total)))

const pendingApprovals = computed(() => (approvalData.value?.items ?? []).slice(0, 4))
const topFindings = computed(() => (findingData.value?.items ?? []).slice(0, 4))
const serviceCount = computed(() => serviceData.value?.items?.length ?? 0)

/** 欢迎语：展示用户名。 */
const userName = computed(() => auth.user?.name || auth.user?.email || '')
</script>

<template>
  <div class="page" v-loading="isLoading">
    <div class="dash-top">
      <div class="dash-hero">
        <div class="dash-hello">
          <h1 class="dash-greet">{{ t('dashboard.welcome') }}<span v-if="userName">，{{ userName }}</span></h1>
          <p class="dash-sub">{{ t('dashboard.desc') }}</p>
        </div>
      </div>

      <div class="panel quick-panel">
        <div class="panel-title"><span>{{ t('dashboard.quickTitle') }}</span></div>
        <div class="quick-entry">
          <button class="qentry" type="button" @click="router.push({ name: 'releases', query: { create: '1' } })">
            <span class="qentry-icon qi-blue"><el-icon :size="18"><Promotion /></el-icon></span>
            <span>{{ t('dashboard.quickRelease') }}</span>
          </button>
          <button class="qentry" type="button" @click="router.push('/monitor')">
            <span class="qentry-icon qi-green"><el-icon :size="18"><DataLine /></el-icon></span>
            <span>{{ t('dashboard.quickMonitor') }}</span>
          </button>
          <button class="qentry" type="button" @click="router.push('/k8s')">
            <span class="qentry-icon qi-orange"><el-icon :size="18"><Connection /></el-icon></span>
            <span>{{ t('dashboard.quickK8s') }}</span>
          </button>
          <button class="qentry" type="button" @click="router.push('/aiops')">
            <span class="qentry-icon qi-purple"><el-icon :size="18"><MagicStick /></el-icon></span>
            <span>{{ t('dashboard.quickAiops') }}</span>
          </button>
          <button class="qentry" type="button" @click="router.push('/approvals')">
            <span class="qentry-icon qi-cyan"><el-icon :size="18"><Stamp /></el-icon></span>
            <span>{{ t('dashboard.myApprovals') }}</span>
          </button>
        </div>
      </div>
    </div>

    <div class="stat-grid">
      <div class="stat">
        <span class="stat-ic si-blue"><el-icon :size="18"><Promotion /></el-icon></span>
        <div class="stat-body">
          <div class="stat-label">{{ t('dashboard.totalReleases') }}</div>
          <div class="stat-value">{{ data?.releases.total ?? 0 }}</div>
          <div class="stat-foot">
            {{ t('dashboard.successRate') }}
            <strong :class="(data?.releases.successRate ?? 0) >= 90 ? 'ok' : 'warn'">
              ↑ {{ (data?.releases.successRate ?? 0).toFixed(1) }}%
            </strong>
          </div>
        </div>
      </div>

      <div class="stat">
        <span class="stat-ic si-green"><el-icon :size="18"><Monitor /></el-icon></span>
        <div class="stat-body">
          <div class="stat-label">{{ t('dashboard.managedHosts') }}</div>
          <div class="stat-value">{{ data?.hosts.total ?? 0 }}</div>
          <div class="stat-foot">
            <span class="dot dot-ok"></span>{{ t('dashboard.online') }} {{ data?.hosts.online ?? 0 }}
            <span class="sep">·</span>
            <span class="dot dot-bad"></span>{{ t('dashboard.offline') }} {{ data?.hosts.offline ?? 0 }}
          </div>
        </div>
      </div>

      <div class="stat">
        <span class="stat-ic si-orange"><el-icon :size="18"><Loading /></el-icon></span>
        <div class="stat-body">
          <div class="stat-label">{{ t('dashboard.running') }}</div>
          <div class="stat-value">{{ data?.releases.running ?? 0 }}</div>
          <div class="stat-foot">{{ t('dashboard.pendingApprovals') }} {{ data?.releases.pending ?? 0 }} {{ t('dashboard.pendingUnit') }}</div>
        </div>
      </div>

      <div class="stat">
        <span class="stat-ic si-purple"><el-icon :size="18"><Stamp /></el-icon></span>
        <div class="stat-body">
          <div class="stat-label">{{ t('dashboard.myApprovals') }}</div>
          <div class="stat-value">{{ data?.approvals.pending ?? 0 }}</div>
          <div class="stat-foot">
            <el-link type="primary" :underline="false" @click="router.push('/approvals')">{{ t('dashboard.goHandle') }}</el-link>
          </div>
        </div>
      </div>

      <div class="stat">
        <span class="stat-ic si-cyan"><el-icon :size="18"><Box /></el-icon></span>
        <div class="stat-body">
          <div class="stat-label">{{ t('dashboard.statServices') }}</div>
          <div class="stat-value">{{ serviceCount }}</div>
          <div class="stat-foot">{{ t('dashboard.statServicesSub') }}</div>
        </div>
      </div>

      <div class="stat">
        <span class="stat-ic si-blue"><el-icon :size="18"><Warning /></el-icon></span>
        <div class="stat-body">
          <div class="stat-label">{{ t('dashboard.statFindings') }}</div>
          <div class="stat-value">{{ aiopsStats?.stats.open ?? 0 }}</div>
          <div class="stat-foot">
            <el-link type="primary" :underline="false" @click="router.push('/aiops')">{{ t('dashboard.viewAiops') }}</el-link>
          </div>
        </div>
      </div>
    </div>

    <div class="insight-grid">
      <div class="panel">
        <div class="panel-title">
          <span>{{ t('dashboard.trendTitle') }}</span>
          <span class="trend-legend">
            <span><i class="ok"></i>{{ t('dashboard.trendSuccess') }}</span>
            <span><i class="bad"></i>{{ t('dashboard.trendFailed') }}</span>
          </span>
        </div>
        <div class="panel-pad">
          <svg class="trend" viewBox="0 0 320 88" preserveAspectRatio="none">
            <line v-for="n in 4" :key="n" x1="6" x2="314" :y1="82 - n * 17.5" :y2="82 - n * 17.5" class="trend-grid" />
            <g v-for="(d, i) in trend" :key="d.key">
              <rect :x="barX(i)" :y="82 - barH(d.success)" :width="Math.max(2, 300 / 14 - 5)" :height="barH(d.success)" fill="var(--ok)" rx="1" />
              <rect :x="barX(i)" :y="82 - barH(d.success) - barH(d.failed)" :width="Math.max(2, 300 / 14 - 5)" :height="barH(d.failed)" fill="var(--danger)" rx="1" />
            </g>
          </svg>
          <div class="trend-x">
            <span v-for="(d, i) in trend" :key="'x' + d.key">{{ i % 3 === 0 || i === trend.length - 1 ? d.label : '' }}</span>
          </div>
        </div>
      </div>

      <div class="panel">
        <div class="panel-title">
          <span>{{ t('dashboard.envTitle') }}</span>
          <el-radio-group v-model="envSource" size="small" :aria-label="t('dashboard.envTitle')">
            <el-radio-button value="hosts">{{ t('hosts.title') }}</el-radio-button>
            <el-radio-button value="k8s">K8s</el-radio-button>
            <el-radio-button value="targets">{{ t('dashboard.envSub') }}</el-radio-button>
          </el-radio-group>
        </div>
        <div class="panel-pad">
          <div v-if="showHosts ? hostsPending : live ? runtimePending : servicesPending" class="muted">{{ t('common.loading') }}</div>
          <div v-else-if="showHosts ? hostsError : live ? runtimeError : servicesError" role="alert">{{ t('common.requestFailed') }}</div>
          <template v-else>
            <div v-if="live && runtime?.failed.length" role="alert">
              {{ t('dashboard.envFailure', { names: runtime.failed.join(', ') }) }}
            </div>
            <div v-if="live && !runtime?.enabled" class="muted">{{ t('dashboard.envDisabled') }}</div>
            <div v-else-if="!envRows.length && !(live && runtime?.failed.length)" class="muted">{{ t('common.empty') }}</div>
            <div v-for="row in envRows" :key="row.name" class="env-row">
              <span class="env-name" :title="row.name">{{ row.name }}</span>
              <div class="env-bar">
                <div :style="{ width: envPct(row.total) + '%' }">
                  <i :style="{ width: row.ready !== undefined ? (row.ready / row.total * 100) + '%' : '100%' }"></i>
                </div>
              </div>
              <b>{{ row.ready !== undefined ? row.ready + ' / ' : '' }}{{ row.total }}</b>
            </div>
            <div class="env-tip">{{ t(showHosts ? 'dashboard.envHosts' : live ? 'dashboard.envRuntime' : 'dashboard.envTip') }}</div>
          </template>
        </div>
      </div>
    </div>

    <div class="grid-2">
      <div class="panel">
        <div class="panel-title">
          <span>{{ t('dashboard.recentReleases') }}</span>
          <el-link type="primary" :underline="false" class="tiny" @click="router.push('/release-history')">{{ t('dashboard.allRecords') }}</el-link>
        </div>
        <el-table :data="data?.recentReleases ?? []" size="default" @row-click="openRelease" class="clickable">
          <el-table-column :label="t('dashboard.colService')" min-width="150">
            <template #default="{ row }">
              <div class="cell-main">{{ row.serviceName }}</div>
              <div class="cell-sub mono">{{ row.serviceKey }}</div>
            </template>
          </el-table-column>
          <el-table-column prop="env" :label="t('dashboard.colEnv')" width="80">
            <template #default="{ row }">
              <el-tag size="small" effect="plain">{{ row.env }}</el-tag>
            </template>
          </el-table-column>
          <el-table-column prop="version" :label="t('dashboard.colVersion')" width="110">
            <template #default="{ row }"><span class="mono">{{ row.version }}</span></template>
          </el-table-column>
          <el-table-column :label="t('dashboard.colStatus')" width="110">
            <template #default="{ row }">
              <ReleaseStatusTag :status="row.status" :dry-run="row.dryRun" />
            </template>
          </el-table-column>
          <el-table-column :label="t('dashboard.colSubmit')" width="150">
            <template #default="{ row }">
              <div class="cell-main">{{ row.requestedByName }}</div>
              <div class="cell-sub">{{ shortTime(row.createdAt) }}</div>
            </template>
          </el-table-column>
          <template #empty>
            <div class="empty">{{ t('dashboard.emptyReleases') }}</div>
          </template>
        </el-table>
      </div>

      <div class="panel">
        <div class="panel-title">
          <span>{{ t('dashboard.resourceLevel') }}</span>
          <span class="tiny muted">{{ sourceLabel }}</span>
        </div>
        <div class="panel-pad">
          <div class="meter">
            <div class="meter-head">
              <span>{{ t('dashboard.cpuAvg') }}</span>
              <span class="mono">{{ (data?.hosts.cpuPct ?? 0).toFixed(1) }}%</span>
            </div>
            <el-progress :percentage="Math.min(100, data?.hosts.cpuPct ?? 0)" :stroke-width="8" :show-text="false" />
          </div>
          <div class="meter">
            <div class="meter-head">
              <span>{{ t('dashboard.memAvg') }}</span>
              <span class="mono">{{ (data?.hosts.memPct ?? 0).toFixed(1) }}%</span>
            </div>
            <el-progress
              :percentage="Math.min(100, data?.hosts.memPct ?? 0)"
              :stroke-width="8"
              :show-text="false"
              color="#22b8cf"
            />
          </div>
          <div class="meter">
            <div class="meter-head">
              <span>{{ t('dashboard.diskAvg') }}</span>
              <span class="mono">{{ (data?.hosts.diskPct ?? 0).toFixed(1) }}%</span>
            </div>
            <el-progress
              :percentage="Math.min(100, data?.hosts.diskPct ?? 0)"
              :stroke-width="8"
              :show-text="false"
              :color="(data?.hosts.diskPct ?? 0) > 85 ? '#dc2626' : '#d97706'"
            />
          </div>
        </div>
      </div>
    </div>

    <div class="grid-2">
      <div class="panel">
        <div class="panel-title">
          <span>{{ t('dashboard.approvalsTitle') }}</span>
          <el-link type="primary" :underline="false" class="tiny" @click="router.push('/approvals')">{{ t('dashboard.viewAll') }}</el-link>
        </div>
        <div class="list-pad">
          <div v-for="a in pendingApprovals" :key="a.id" class="list-row" @click="router.push('/approvals')">
            <span class="env-tag">{{ a.env }}</span>
            <div class="list-main">
              <strong>{{ a.serviceName }}</strong>
              <small>{{ a.version }} · {{ a.requestedByName }}</small>
            </div>
            <span class="list-time">{{ shortTime(a.createdAt) }}</span>
          </div>
          <div v-if="!pendingApprovals.length" class="list-empty">{{ t('dashboard.noApprovals') }}</div>
        </div>
      </div>

      <div class="panel">
        <div class="panel-title">
          <span>{{ t('dashboard.findingsTitle') }}</span>
          <el-link type="primary" :underline="false" class="tiny" @click="router.push('/aiops')">{{ t('dashboard.viewAll') }}</el-link>
        </div>
        <div class="list-pad">
          <div v-for="f in topFindings" :key="f.id" class="list-row" @click="router.push('/aiops')">
            <i class="sev" :class="f.severity"></i>
            <div class="list-main">
              <strong>{{ f.title }}</strong>
              <small>{{ f.target }} · {{ f.metric }}</small>
            </div>
            <span class="list-time">{{ f.severity }}</span>
          </div>
          <div v-if="!topFindings.length" class="list-empty">{{ t('dashboard.noFindings') }}</div>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.sep {
  margin: 0 6px;
  color: var(--line);
}

.bar {
  margin-top: 10px;
}

.ok {
  color: var(--ok);
}

.warn {
  color: var(--warn);
}

.insight-grid {
  display: grid;
  grid-template-columns: 1.6fr 1fr;
  gap: 14px;
  margin-bottom: 14px;
}
@media (max-width: 1100px) { .insight-grid { grid-template-columns: 1fr; } }
.trend { width: 100%; height: 120px; }
.trend-grid { stroke: var(--line); stroke-dasharray: 2 3; stroke-width: 1; }
.trend-x { display: flex; justify-content: space-between; font-size: 10px; color: var(--ink-3); margin-top: 2px; }
.trend-x span { flex: 1; text-align: center; }
.trend-legend { margin-left: auto; display: flex; gap: 12px; font-size: 11px; color: var(--ink-3); }
.trend-legend i, .list-row .sev { display: inline-block; width: 7px; height: 7px; border-radius: 2px; margin-right: 4px; }
.trend-legend i.ok { background: var(--ok); }
.trend-legend i.bad { background: var(--danger); }
.env-row { display: grid; grid-template-columns: minmax(0, 30%) 1fr auto; align-items: center; gap: 10px; margin: 12px 0; font-size: 12px; }
.env-name { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--ink-2); font-weight: 600; }
.env-bar { height: 8px; border-radius: 4px; background: var(--surface-3); overflow: hidden; }
.env-bar > div { height: 100%; background: #609bff45; border-radius: 4px; }
.env-bar i { display: block; height: 100%; border-radius: 4px; background: var(--brand); }
.env-row b { text-align: right; font-variant-numeric: tabular-nums; }
.env-tip { margin-top: 14px; font-size: 11px; color: var(--ink-3); }
.list-pad { padding: 4px 16px 12px; }
.list-row { display: flex; align-items: center; gap: 10px; padding: 9px 0; border-bottom: 1px solid var(--line); cursor: pointer; }
.list-row:last-child { border-bottom: 0; }
.list-main { display: flex; flex-direction: column; min-width: 0; }
.list-main strong { font-size: 12px; font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.list-main small { font-size: 11px; color: var(--ink-3); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.list-time { margin-left: auto; font-size: 10px; color: var(--ink-3); white-space: nowrap; }
.env-tag { font-size: 10px; padding: 1px 6px; border-radius: 4px; background: var(--brand-soft); color: var(--brand); }
.list-empty { padding: 16px 0; text-align: center; font-size: 12px; color: var(--ink-3); }
.list-row .sev.critical { background: var(--danger); }
.list-row .sev.warning { background: var(--warn); }
.list-row .sev.info { background: var(--info, #3b82f6); }

.grid-2 {
  display: grid;
  grid-template-columns: 1.55fr 1fr;
  gap: 14px;
}

@media (max-width: 1100px) {
  .grid-2 {
    grid-template-columns: 1fr;
  }
}

.cell-main {
  font-weight: 550;
}

.cell-sub {
  color: var(--ink-3);
  font-size: 12px;
}

.clickable :deep(tbody tr) {
  cursor: pointer;
}

.meter {
  margin-bottom: 18px;
}

.meter-head {
  display: flex;
  justify-content: space-between;
  margin-bottom: 7px;
  font-size: 13px;
  color: var(--ink-2);
}

/* ── 首屏两栏：欢迎横幅（左） + 快捷入口（右） ── */
.dash-top {
  display: grid;
  grid-template-columns: 1.9fr 1fr;
  gap: 14px;
  margin-bottom: 14px;
}

/* ── 欢迎横幅：浅蓝渐变（参考企业后台风格） ── */
.dash-hero {
  position: relative;
  display: flex;
  align-items: center;
  padding: 26px 28px;
  border-radius: var(--radius);
  background:
    radial-gradient(420px 160px at 88% 20%, rgba(255, 255, 255, 0.22), transparent 65%),
    linear-gradient(112deg, #2f6fed 0%, #4f8bff 55%, #6aa6ff 100%);
  box-shadow: 0 10px 26px rgba(47, 111, 237, 0.22);
}

.dash-greet {
  margin: 0;
  font-size: 24px;
  font-weight: 700;
  letter-spacing: -0.01em;
  color: #fff;
}

.dash-sub {
  margin: 7px 0 0;
  font-size: 13px;
  color: rgba(255, 255, 255, 0.82);
}

.src-tag {
  background: rgba(255, 255, 255, 0.16) !important;
  border-color: rgba(255, 255, 255, 0.3) !important;
  color: #fff !important;
}

/* ── 快捷入口：白卡 + 彩色圆角图标块 ── */
.quick-panel {
  padding: 14px 16px 12px;
}

.quick-entry {
  display: grid;
  grid-template-columns: repeat(3, 1fr);
  gap: 8px;
}

.qentry {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 7px;
  padding: 10px 4px 9px;
  border: 1px solid transparent;
  border-radius: 10px;
  background: transparent;
  color: var(--ink-2);
  font-size: 12px;
  font-weight: 550;
  cursor: pointer;
  transition: background 0.15s ease, color 0.15s ease, transform 0.15s ease;
}

.qentry:hover {
  background: var(--brand-soft);
  color: var(--brand);
  transform: translateY(-1px);
}

.qentry-icon {
  width: 36px;
  height: 36px;
  display: flex;
  align-items: center;
  justify-content: center;
  border-radius: 10px;
  color: #fff;
}

.qi-blue { background: linear-gradient(135deg, #4f8bff, #2f6fed); }
.qi-green { background: linear-gradient(135deg, #34d399, #059669); }
.qi-orange { background: linear-gradient(135deg, #fbbf24, #ea8a0c); }
.qi-purple { background: linear-gradient(135deg, #a78bfa, #7c3aed); }
.qi-cyan { background: linear-gradient(135deg, #22d3ee, #0891b2); }

/* ── 统计卡：白底 + 左侧彩色图标块 ── */
.stat {
  display: flex;
  align-items: flex-start;
  gap: 12px;
}

.stat-ic {
  width: 40px;
  height: 40px;
  flex: 0 0 40px;
  display: flex;
  align-items: center;
  justify-content: center;
  border-radius: 11px;
  color: #fff;
  margin-top: 2px;
}

.si-blue { background: linear-gradient(135deg, #4f8bff, #2f6fed); }
.si-green { background: linear-gradient(135deg, #34d399, #059669); }
.si-orange { background: linear-gradient(135deg, #fbbf24, #ea8a0c); }
.si-purple { background: linear-gradient(135deg, #a78bfa, #7c3aed); }
.si-cyan { background: linear-gradient(135deg, #22d3ee, #0891b2); }

.stat-body {
  display: flex;
  flex-direction: column;
  gap: 3px;
  min-width: 0;
}

@media (max-width: 1100px) {
  .dash-top {
    grid-template-columns: 1fr;
  }

  .quick-entry {
    grid-template-columns: repeat(3, 1fr);
  }
}
</style>

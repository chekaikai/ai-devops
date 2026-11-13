<script setup lang="ts">
import { computed } from 'vue'
import { useRouter } from 'vue-router'
import { useQuery } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { OverviewResponse, Release } from '@/lib/types'
import ReleaseStatusTag from '@/components/ReleaseStatusTag.vue'

const { t } = useI18n()
const router = useRouter()

const { data, isLoading, refetch, isFetching } = useQuery({
  queryKey: ['dashboard'],
  queryFn: () => request<OverviewResponse>('/api/dashboard/overview'),
  refetchInterval: 20_000,
})

const sourceLabel = computed(() => {
  switch (data.value?.metricsSource) {
    case 'ssh':
      return t('dashboard.sourceSsh')
    case 'prometheus':
      return t('dashboard.sourcePrometheus')
    case 'mock':
      return t('dashboard.sourceMock')
    default:
      return t('dashboard.sourceUnknown')
  }
})

const sourceType = computed(() => (data.value?.metricsSource === 'mock' ? 'warning' : 'success'))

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
</script>

<template>
  <div class="page" v-loading="isLoading">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('dashboard.title') }}</h1>
        <p class="page-desc">
          {{ t('dashboard.desc') }}
          <el-tag :type="sourceType" size="small" effect="light" class="src-tag">{{ sourceLabel }}</el-tag>
        </p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
          <span>{{ t('dashboard.refresh') }}</span>
        </el-button>
      </div>
    </div>

    <div class="quick-grid">
      <button class="quick" @click="router.push({ name: 'releases', query: { create: '1' } })">
        <span class="quick-icon"><el-icon><Promotion /></el-icon></span>
        <span class="quick-body">
          <strong>{{ t('dashboard.quickRelease') }}</strong>
          <small>{{ t('dashboard.quickReleaseSub') }}</small>
        </span>
        <el-icon class="quick-arrow"><ArrowRight /></el-icon>
      </button>
      <button class="quick" @click="router.push('/monitor')">
        <span class="quick-icon"><el-icon><DataLine /></el-icon></span>
        <span class="quick-body">
          <strong>{{ t('dashboard.quickMonitor') }}</strong>
          <small>{{ t('dashboard.quickMonitorSub') }}</small>
        </span>
        <el-icon class="quick-arrow"><ArrowRight /></el-icon>
      </button>
      <button class="quick" @click="router.push('/k8s')">
        <span class="quick-icon"><el-icon><Connection /></el-icon></span>
        <span class="quick-body">
          <strong>{{ t('dashboard.quickK8s') }}</strong>
          <small>{{ t('dashboard.quickK8sSub') }}</small>
        </span>
        <el-icon class="quick-arrow"><ArrowRight /></el-icon>
      </button>
      <button class="quick" @click="router.push('/aiops')">
        <span class="quick-icon"><el-icon><MagicStick /></el-icon></span>
        <span class="quick-body">
          <strong>{{ t('dashboard.quickAiops') }}</strong>
          <small>{{ t('dashboard.quickAiopsSub') }}</small>
        </span>
        <el-icon class="quick-arrow"><ArrowRight /></el-icon>
      </button>
    </div>

    <div class="stat-grid">
      <div class="stat">
        <div class="stat-label"><el-icon><Monitor /></el-icon> {{ t('dashboard.managedHosts') }}</div>
        <div class="stat-value">{{ data?.hosts.total ?? 0 }}</div>
        <div class="stat-foot">
          <span class="dot dot-ok"></span>{{ t('dashboard.online') }} {{ data?.hosts.online ?? 0 }}
          <span class="sep">·</span>
          <span class="dot dot-bad"></span>{{ t('dashboard.offline') }} {{ data?.hosts.offline ?? 0 }}
        </div>
        <el-progress :percentage="hostBar" :show-text="false" :stroke-width="4" class="bar" color="#2f6fed" />
      </div>

      <div class="stat">
        <div class="stat-label"><el-icon><Promotion /></el-icon> {{ t('dashboard.totalReleases') }}</div>
        <div class="stat-value">{{ data?.releases.total ?? 0 }}</div>
        <div class="stat-foot">
          {{ t('dashboard.successRate') }}
          <strong :class="(data?.releases.successRate ?? 0) >= 90 ? 'ok' : 'warn'">
            {{ (data?.releases.successRate ?? 0).toFixed(1) }}%
          </strong>
        </div>
      </div>

      <div class="stat">
        <div class="stat-label"><el-icon><Loading /></el-icon> {{ t('dashboard.running') }}</div>
        <div class="stat-value">{{ data?.releases.running ?? 0 }}</div>
        <div class="stat-foot">{{ t('dashboard.pendingApprovals') }} {{ data?.releases.pending ?? 0 }} {{ t('dashboard.pendingUnit') }}</div>
      </div>

      <div class="stat">
        <div class="stat-label"><el-icon><Stamp /></el-icon> {{ t('dashboard.myApprovals') }}</div>
        <div class="stat-value">{{ data?.approvals.pending ?? 0 }}</div>
        <div class="stat-foot">
          <el-link type="primary" :underline="false" @click="router.push('/approvals')">{{ t('dashboard.goHandle') }}</el-link>
        </div>
      </div>
    </div>

    <div class="grid-2">
      <div class="panel">
        <div class="panel-title">
          <span>{{ t('dashboard.recentReleases') }}</span>
          <el-link type="primary" :underline="false" class="tiny" @click="router.push('/releases')">{{ t('dashboard.allRecords') }}</el-link>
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

          <el-alert
            v-if="data?.metricsSource === 'mock'"
            type="warning"
            :closable="false"
            show-icon
            :title="t('dashboard.mockTitle')"
            :description="t('dashboard.mockDesc')"
            class="mock-alert"
          />
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.src-tag {
  margin-left: 8px;
  vertical-align: 1px;
}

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

.mock-alert {
  margin-top: 4px;
}

.quick-grid {
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: 12px;
  margin-bottom: 16px;
}

.quick {
  display: flex;
  align-items: center;
  gap: 11px;
  text-align: left;
  padding: 13px 14px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--surface);
  cursor: pointer;
  transition: transform 0.12s ease, box-shadow 0.12s ease;
}

.quick:hover {
  transform: translateY(-2px);
  box-shadow: 0 8px 20px rgba(15, 35, 70, 0.09);
}

.quick-icon {
  width: 34px;
  height: 34px;
  flex: 0 0 34px;
  border-radius: 9px;
  display: flex;
  align-items: center;
  justify-content: center;
  background: var(--brand-soft);
  color: var(--brand);
  font-size: 17px;
}

.quick-body {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.quick-body strong {
  font-size: 13px;
  font-weight: 650;
}

.quick-body small {
  font-size: 11px;
  opacity: 0.72;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.quick-arrow {
  margin-left: auto;
  opacity: 0.55;
}

@media (max-width: 1100px) {
  .quick-grid {
    grid-template-columns: repeat(2, 1fr);
  }
}
</style>

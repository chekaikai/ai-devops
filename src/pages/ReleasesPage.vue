<script setup lang="ts">
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { DeployTargetType, Release } from '@/lib/types'
import ReleaseStatusTag from '@/components/ReleaseStatusTag.vue'
import PublishDialog from '@/components/PublishDialog.vue'
import { useAuthStore } from '@/stores/auth'

const { t } = useI18n()
const router = useRouter()
const route = useRoute()
const auth = useAuthStore()
const queryClient = useQueryClient()

const statusFilter = ref('')
const envFilter = ref('')
const keyword = ref('')
const serviceIdFilter = ref('')

const { data, isLoading, refetch } = useQuery({
  queryKey: ['releases', { status: statusFilter, env: envFilter, keyword, serviceId: serviceIdFilter }],
  queryFn: () => {
    const params = new URLSearchParams()
    if (statusFilter.value) params.set('status', statusFilter.value)
    if (envFilter.value) params.set('env', envFilter.value)
    if (keyword.value) params.set('keyword', keyword.value)
    if (serviceIdFilter.value) params.set('serviceId', serviceIdFilter.value)
    params.set('limit', '100')
    return request<{ items: Release[] }>(`/api/releases?${params.toString()}`)
  },
  // 只在有「进行中」的发布单时轮询；空闲时不再每 10 秒整表刷新一次，
  // 避免固定列/状态标签在无意义的重渲染里闪烁。
  refetchInterval: (query) => {
    const active = (query.state.data?.items ?? []).some((r) =>
      ['pending_approval', 'approved', 'deploying', 'rolling_back'].includes(r.status),
    )
    return active ? 4000 : false
  },
})

// 手动刷新单独跟踪 loading，避免轮询时工具栏的刷新图标一直闪。
const refreshing = ref(false)
async function refresh() {
  refreshing.value = true
  try {
    await refetch()
  } finally {
    refreshing.value = false
  }
}

// ── 发布弹窗 ────────────────────────────────────────────────
const dialogVisible = ref(false)
const dialogReleaseId = ref<string | undefined>(undefined)
const dialogServiceId = ref<string | undefined>(undefined)
// 新建发布由入口决定目标类型：K8s 与虚拟机是两条独立流程。
const dialogMode = ref<DeployTargetType>('k8s')

/** 新建发布：mode 决定是 K8s 还是虚拟机，弹窗内不再切换。 */
function openCreate(mode: DeployTargetType = 'k8s', serviceId?: string) {
  dialogReleaseId.value = undefined
  dialogServiceId.value = serviceId
  dialogMode.value = mode
  dialogVisible.value = true
}

/** 立即发布：以这条终态发布单为模板，改完参数直接执行。 */
function quickDeploy(release: Release) {
  dialogReleaseId.value = release.id
  dialogServiceId.value = undefined
  dialogVisible.value = true
}

function onDeployed(created: Release) {
  void queryClient.invalidateQueries({ queryKey: ['releases'] })
  void router.push({ name: 'release-detail', params: { id: created.id } })
}

// 快捷入口解析：
//   - ?create=k8s|vm      → 打开对应类型的「新建发布」弹窗
//   - ?create=1           → 兼容旧入口，默认 K8s
//   - ?serviceId=xxx      → 按服务过滤发布记录列表（服务目录「查看发布记录」用）
// 两者用不同参数，避免「查看发布记录」误触发新建发布弹窗。
watch(
  () => [route.query.create, route.query.serviceId] as const,
  ([create, serviceId]) => {
    if (create && auth.canWrite) {
      openCreate(create === 'vm' ? 'vm' : 'k8s')
      void router.replace({ path: route.path, query: {} })
      return
    }
    if (typeof serviceId === 'string' && serviceId) {
      serviceIdFilter.value = serviceId
    }
  },
  { immediate: true },
)

async function retry(release: Release) {
  try {
    await request(`/api/releases/${release.id}/retry`, { method: 'POST' })
    ElMessage.success(t('releases.retryQueued'))
    queryClient.invalidateQueries({ queryKey: ['releases'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('releases.retryFailed'))
  }
}

// ── 回滚（下拉选择历史版本）────────────────────────────────
const rollbackVisible = ref(false)
const rollbackLoading = ref(false)
const rollbackSubmitting = ref(false)
const rollbackTarget = ref<Release | null>(null)
const rollbackVersions = ref<{ version: string; env: string; finishedAt: string | null }[]>([])
const rollbackToVersion = ref('')

/** 打开回滚弹窗：拉取同一服务 + 环境的成功历史版本供下拉选择。 */
async function rollback(release: Release) {
  rollbackTarget.value = release
  rollbackToVersion.value = ''
  rollbackVersions.value = []
  rollbackVisible.value = true
  rollbackLoading.value = true
  try {
    const params = new URLSearchParams()
    params.set('serviceId', release.serviceId)
    params.set('env', release.env)
    params.set('status', 'success')
    params.set('limit', '200')
    const res = await request<{ items: Release[] }>(`/api/releases?${params.toString()}`)
    // 只保留非回滚单的成功版本，并按时间倒序；去重。
    const seen = new Set<string>()
    const versions = res.items
      .filter((r) => !r.rollbackFrom)
      .map((r) => ({ version: r.version, env: r.env, finishedAt: r.finishedAt }))
      .filter((v) => (seen.has(v.version) ? false : (seen.add(v.version), true)))
      .sort((a, b) => (a.finishedAt && b.finishedAt ? b.finishedAt.localeCompare(a.finishedAt) : 0))
    rollbackVersions.value = versions
    if (versions.length) rollbackToVersion.value = versions[0].version
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('releases.loadVersionsFailed'))
    rollbackVisible.value = false
  } finally {
    rollbackLoading.value = false
  }
}

/** 确认回滚到选中的版本。 */
async function confirmRollback() {
  if (!rollbackTarget.value || !rollbackToVersion.value) return
  rollbackSubmitting.value = true
  try {
    await request(`/api/releases/${rollbackTarget.value.id}/rollback`, {
      method: 'POST',
      body: { toVersion: rollbackToVersion.value },
    })
    ElMessage.success(t('releases.rollbackStarted'))
    rollbackVisible.value = false
    queryClient.invalidateQueries({ queryKey: ['releases'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('releases.rollbackFailed'))
  } finally {
    rollbackSubmitting.value = false
  }
}

async function cancel(release: Release) {
  try {
    await ElMessageBox.confirm(
      release.status === 'pending_approval' ? t('releases.cancelConfirmPending') : t('releases.cancelConfirmRunning'),
      t('releases.cancelTitle'),
      { type: 'warning', confirmButtonText: t('releases.cancelConfirm'), cancelButtonText: t('releases.cancelThink') },
    )
  } catch {
    return
  }

  try {
    await request(`/api/releases/${release.id}/cancel`, { method: 'POST' })
    ElMessage.success(t('releases.cancelRequested'))
    queryClient.invalidateQueries({ queryKey: ['releases'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('releases.cancelFailed'))
  }
}

function fmt(value: string | null) {
  if (!value) return '—'
  const d = new Date(value)
  return `${d.getMonth() + 1}/${d.getDate()} ${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}:${String(d.getSeconds()).padStart(2, '0')}`
}

function goDetail(release: Release) {
  router.push({ name: 'release-detail', params: { id: release.id } })
}

function targetText(release: Release) {
  if (release.targetType === 'k8s') {
    const kind = release.target.workloadKind === 'StatefulSet' ? 'STS' : 'Deploy'
    const coords = `${release.target.namespace ?? ''}/${release.target.deployment ?? ''}`.replace(/^\//, '')
    return coords ? `${kind} ${coords}` : '—'
  }
  const count = release.target.hostIds?.length ?? 0
  return count ? t('releases.hostsCount', { n: count }) : (release.target.ansibleGroup || '—')
}

const canCancel = (release: Release) =>
  auth.canWrite && ['pending_approval', 'approved', 'deploying'].includes(release.status)
const canRetry = (release: Release) => auth.canWrite && ['failed', 'cancelled'].includes(release.status)
const canQuickDeploy = (release: Release) =>
  auth.canWrite && ['success', 'failed', 'cancelled', 'rejected'].includes(release.status)
const canRollback = (release: Release) =>
  auth.canWrite && release.status === 'success' && !release.dryRun && !release.rollbackFrom
// 只有已经结束的发布单可以删：进行中的删掉后 runner 会失去归属。
const canDelete = (release: Release) =>
  auth.canWrite && ['success', 'failed', 'cancelled', 'rejected'].includes(release.status)

async function removeRelease(release: Release) {
  try {
    await ElMessageBox.confirm(
      t('releases.deleteConfirm', { name: release.serviceName, version: release.version }),
      t('releases.deleteTitle'),
      { type: 'warning', confirmButtonText: t('releases.delete'), cancelButtonText: t('releases.cancelThink') },
    )
  } catch { return }
  try {
    await request(`/api/releases/${release.id}`, { method: 'DELETE' })
    ElMessage.success(t('releases.deleteSuccess'))
    void queryClient.invalidateQueries({ queryKey: ['releases'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : t('releases.deleteFailed'))
  }
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('releases.title') }}</h1>
        <p class="page-desc">{{ t('releases.desc') }}</p>
      </div>
      <div class="page-actions">
        <el-input v-model="keyword" :placeholder="t('releases.searchPlaceholder')" clearable style="width: 200px">
          <template #prefix><el-icon><Search /></el-icon></template>
        </el-input>
        <el-select v-model="statusFilter" :placeholder="t('releases.allStatus')" clearable style="width: 140px">
          <el-option :label="t('releases.statusPending')" value="pending_approval" />
          <el-option :label="t('releases.statusDeploying')" value="deploying" />
          <el-option :label="t('releases.statusSuccess')" value="success" />
          <el-option :label="t('releases.statusFailed')" value="failed" />
          <el-option :label="t('releases.statusCancelled')" value="cancelled" />
          <el-option :label="t('releases.statusRejected')" value="rejected" />
        </el-select>
        <el-select v-model="envFilter" :placeholder="t('releases.allEnv')" clearable style="width: 120px">
          <el-option label="prod" value="prod" />
          <el-option label="staging" value="staging" />
          <el-option label="test" value="test" />
        </el-select>
        <el-button :loading="refreshing" @click="refresh()">
          <el-icon><Refresh /></el-icon>
        </el-button>
        <el-button @click="router.push('/integrations')">
          <el-icon><Link /></el-icon>
          <span>{{ t('releases.ciLink') }}</span>
        </el-button>
        <el-button @click="router.push('/registries')">
          <el-icon><Box /></el-icon>
          <span>{{ t('releases.registry') }}</span>
        </el-button>
        <el-button v-if="auth.canWrite" @click="openCreate('vm')">
          <el-icon><Monitor /></el-icon>
          <span>{{ t('releases.newVmRelease') }}</span>
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate('k8s')">
          <el-icon><Promotion /></el-icon>
          <span>{{ t('releases.newK8sRelease') }}</span>
        </el-button>
      </div>
    </div>

    <div class="panel" v-loading="isLoading">
      <el-table :data="data?.items ?? []" row-key="id" class="clickable" @row-click="goDetail">
        <el-table-column :label="t('releases.colService')" min-width="170">
          <template #default="{ row }">
            <div class="cell-main">{{ row.serviceName }}</div>
            <div class="cell-sub mono">{{ row.serviceKey }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('releases.colVersionTarget')" min-width="190">
          <template #default="{ row }">
            <span class="mono">{{ row.version }}</span>
            <div class="cell-sub">
              <el-tag size="small" :type="row.targetType === 'k8s' ? 'success' : 'warning'" effect="plain">
                {{ row.targetType === 'k8s' ? 'K8s' : 'VM' }}
              </el-tag>
              <span class="mono target-text">{{ targetText(row) }}</span>
            </div>
          </template>
        </el-table-column>

        <el-table-column prop="env" :label="t('releases.colEnv')" width="90">
          <template #default="{ row }"><el-tag size="small" effect="plain">{{ row.env }}</el-tag></template>
        </el-table-column>

        <el-table-column :label="t('releases.colStatus')" width="110">
          <template #default="{ row }">
            <ReleaseStatusTag :status="row.status" :dry-run="row.dryRun" />
          </template>
        </el-table-column>

        <el-table-column :label="t('releases.colSubmitApprove')" width="170">
          <template #default="{ row }">
            <div class="cell-main">{{ row.requestedByName }}</div>
            <div class="cell-sub">
              {{ row.approvedByName ? `${row.approvedByName} ${t('releases.approvedBy')}` : t('releases.pendingApproval') }}
            </div>
          </template>
        </el-table-column>

        <el-table-column :label="t('releases.colDuration')" width="130">
          <template #default="{ row }">
            <span class="tiny muted">{{ fmt(row.startedAt) }}</span>
            <div class="tiny muted">{{ row.finishedAt ? '→ ' + fmt(row.finishedAt) : '' }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('releases.colCreatedAt')" width="110">
          <template #default="{ row }"><span class="tiny muted">{{ fmt(row.createdAt) }}</span></template>
        </el-table-column>

        <el-table-column :label="t('releases.colActions')" width="250" fixed="right">
          <template #default="{ row }">
            <el-button size="small" text type="primary" @click.stop="goDetail(row)">{{ t('releases.detail') }}</el-button>
            <el-button
              v-if="canQuickDeploy(row)"
              size="small"
              text
              type="success"
              @click.stop="quickDeploy(row)"
            >{{ t('releases.quickDeploy') }}</el-button>
            <el-button v-if="canRollback(row)" size="small" text type="warning" @click.stop="rollback(row)">{{ t('releases.rollback') }}</el-button>
            <el-button v-if="canRetry(row)" size="small" text type="primary" @click.stop="retry(row)">{{ t('releases.retry') }}</el-button>
            <el-button v-if="canCancel(row)" size="small" text type="danger" @click.stop="cancel(row)">{{ t('releases.cancel') }}</el-button>
            <el-button v-if="canDelete(row)" size="small" text type="danger" @click.stop="removeRelease(row)">{{ t('releases.delete') }}</el-button>
          </template>
        </el-table-column>

        <template #empty><div class="empty">{{ t('releases.empty') }}</div></template>
      </el-table>
    </div>

    <PublishDialog
      v-model="dialogVisible"
      :release-id="dialogReleaseId"
      :service-id="dialogServiceId"
      :mode="dialogReleaseId ? undefined : dialogMode"
      @deployed="onDeployed"
    />

    <!-- 指定版本回滚 -->
    <el-dialog v-model="rollbackVisible" :title="t('releases.rollbackTitle')" width="520px" destroy-on-close>
      <div v-loading="rollbackLoading">
        <p class="rollback-tip">
          {{ t('releases.rollbackTip', { name: rollbackTarget?.serviceName, env: rollbackTarget?.env }) }}
        </p>
        <el-form label-position="top">
          <el-form-item :label="t('releases.rollbackTargetVersion')">
            <el-select
              v-model="rollbackToVersion"
              :placeholder="t('releases.selectVersion')"
              style="width: 100%"
              :loading="rollbackLoading"
            >
              <el-option
                v-for="v in rollbackVersions"
                :key="v.version"
                :label="v.version"
                :value="v.version"
              >
                <span class="mono">{{ v.version }}</span>
                <span v-if="v.finishedAt" class="tiny muted" style="float: right">
                  {{ fmt(v.finishedAt) }}
                </span>
              </el-option>
            </el-select>
          </el-form-item>
        </el-form>
        <el-alert
          v-if="!rollbackLoading && rollbackVersions.length === 0"
          type="info"
          :closable="false"
          show-icon
          :title="t('releases.noRollbackVersion')"
          :description="t('releases.noRollbackVersionDesc')"
        />
      </div>
      <template #footer>
        <el-button @click="rollbackVisible = false">{{ t('common.cancel') }}</el-button>
        <el-button
          type="primary"
          :loading="rollbackSubmitting"
          :disabled="!rollbackToVersion || rollbackVersions.length === 0"
          @click="confirmRollback"
        >{{ t('releases.confirmRollback') }}</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.cell-main {
  font-weight: 550;
}

.cell-sub {
  display: flex;
  align-items: center;
  gap: 6px;
  color: var(--ink-3);
  font-size: 12px;
  margin-top: 2px;
}

.target-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.clickable :deep(tbody tr) {
  cursor: pointer;
}

.rollback-tip {
  margin: 0 0 16px;
  color: var(--ink-2);
  font-size: 13px;
  line-height: 1.6;
}
</style>

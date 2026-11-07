<script setup lang="ts">
import { ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { request } from '@/lib/api'
import type { Release } from '@/lib/types'
import ReleaseStatusTag from '@/components/ReleaseStatusTag.vue'
import PublishDialog from '@/components/PublishDialog.vue'
import { useAuthStore } from '@/stores/auth'

const router = useRouter()
const route = useRoute()
const auth = useAuthStore()
const queryClient = useQueryClient()

const statusFilter = ref('')
const envFilter = ref('')
const keyword = ref('')

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['releases', { status: statusFilter, env: envFilter, keyword }],
  queryFn: () => {
    const params = new URLSearchParams()
    if (statusFilter.value) params.set('status', statusFilter.value)
    if (envFilter.value) params.set('env', envFilter.value)
    if (keyword.value) params.set('keyword', keyword.value)
    params.set('limit', '100')
    return request<{ items: Release[] }>(`/api/releases?${params.toString()}`)
  },
  refetchInterval: 10_000,
})

// ── 发布弹窗 ────────────────────────────────────────────────
const dialogVisible = ref(false)
const dialogReleaseId = ref<string | undefined>(undefined)
const dialogServiceId = ref<string | undefined>(undefined)

/** 新建发布：从零开始填参数，走审批。 */
function openCreate(serviceId?: string) {
  dialogReleaseId.value = undefined
  dialogServiceId.value = serviceId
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

// 总览页 / 服务目录的快捷入口：?create=1 或 ?service=xxx 直接打开参数化发布。
watch(
  () => [route.query.create, route.query.service] as const,
  ([create, service]) => {
    if ((!create && !service) || !auth.canWrite) return
    openCreate(typeof service === 'string' ? service : undefined)
    void router.replace({ path: route.path, query: {} })
  },
  { immediate: true },
)

async function retry(release: Release) {
  try {
    await request(`/api/releases/${release.id}/retry`, { method: 'POST' })
    ElMessage.success('已重新排队执行')
    queryClient.invalidateQueries({ queryKey: ['releases'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '重试失败')
  }
}

async function cancel(release: Release) {
  try {
    await ElMessageBox.confirm(
      release.status === 'pending_approval' ? '撤回后该发布单将关闭，需要重新提交。' : '执行中的发布会在下一个检查点停止。',
      '确认取消发布',
      { type: 'warning', confirmButtonText: '取消发布', cancelButtonText: '再想想' },
    )
  } catch {
    return
  }

  try {
    await request(`/api/releases/${release.id}/cancel`, { method: 'POST' })
    ElMessage.success('已请求取消')
    queryClient.invalidateQueries({ queryKey: ['releases'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '取消失败')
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
    return `${release.target.namespace ?? ''}/${release.target.deployment ?? ''}`.replace(/^\//, '') || '—'
  }
  const count = release.target.hostIds?.length ?? 0
  return count ? `${count} 台主机` : (release.target.ansibleGroup || '—')
}

const canCancel = (release: Release) =>
  auth.canWrite && ['pending_approval', 'approved', 'deploying'].includes(release.status)
const canRetry = (release: Release) => auth.canWrite && ['failed', 'cancelled'].includes(release.status)
const canQuickDeploy = (release: Release) =>
  auth.canWrite && ['success', 'failed', 'cancelled', 'rejected'].includes(release.status)
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">服务发布</h1>
        <p class="page-desc">每条发布都是一条五阶段流水线；K8s 只需选命名空间 + 服务名称，虚拟机只需选版本</p>
      </div>
      <div class="page-actions">
        <el-input v-model="keyword" placeholder="搜索服务 / 版本" clearable style="width: 200px">
          <template #prefix><el-icon><Search /></el-icon></template>
        </el-input>
        <el-select v-model="statusFilter" placeholder="全部状态" clearable style="width: 140px">
          <el-option label="待审批" value="pending_approval" />
          <el-option label="发布中" value="deploying" />
          <el-option label="成功" value="success" />
          <el-option label="失败" value="failed" />
          <el-option label="已取消" value="cancelled" />
          <el-option label="已驳回" value="rejected" />
        </el-select>
        <el-select v-model="envFilter" placeholder="全部环境" clearable style="width: 120px">
          <el-option label="prod" value="prod" />
          <el-option label="staging" value="staging" />
          <el-option label="test" value="test" />
        </el-select>
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
        <el-button @click="router.push('/integrations')">
          <el-icon><Link /></el-icon>
          <span>CI 对接</span>
        </el-button>
        <el-button @click="router.push('/registries')">
          <el-icon><Box /></el-icon>
          <span>镜像仓库</span>
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate()">
          <el-icon><Promotion /></el-icon>
          <span>新建发布</span>
        </el-button>
      </div>
    </div>

    <div class="panel" v-loading="isLoading">
      <el-table :data="data?.items ?? []" row-key="id" class="clickable" @row-click="goDetail">
        <el-table-column label="服务" min-width="170">
          <template #default="{ row }">
            <div class="cell-main">{{ row.serviceName }}</div>
            <div class="cell-sub mono">{{ row.serviceKey }}</div>
          </template>
        </el-table-column>

        <el-table-column label="版本 / 目标" min-width="190">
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

        <el-table-column prop="env" label="环境" width="90">
          <template #default="{ row }"><el-tag size="small" effect="plain">{{ row.env }}</el-tag></template>
        </el-table-column>

        <el-table-column label="状态" width="110">
          <template #default="{ row }"><ReleaseStatusTag :status="row.status" /></template>
        </el-table-column>

        <el-table-column label="提交 / 审批" width="170">
          <template #default="{ row }">
            <div class="cell-main">{{ row.requestedByName }}</div>
            <div class="cell-sub">
              {{ row.approvedByName ? `${row.approvedByName} 已批准` : '待审批' }}
            </div>
          </template>
        </el-table-column>

        <el-table-column label="耗时" width="130">
          <template #default="{ row }">
            <span class="tiny muted">{{ fmt(row.startedAt) }}</span>
            <div class="tiny muted">{{ row.finishedAt ? '→ ' + fmt(row.finishedAt) : '' }}</div>
          </template>
        </el-table-column>

        <el-table-column label="提交时间" width="110">
          <template #default="{ row }"><span class="tiny muted">{{ fmt(row.createdAt) }}</span></template>
        </el-table-column>

        <el-table-column label="操作" width="200" fixed="right">
          <template #default="{ row }">
            <el-button size="small" text type="primary" @click.stop="goDetail(row)">详情</el-button>
            <el-button
              v-if="canQuickDeploy(row)"
              size="small"
              text
              type="success"
              @click.stop="quickDeploy(row)"
            >立即发布</el-button>
            <el-button v-if="canRetry(row)" size="small" text type="primary" @click.stop="retry(row)">重试</el-button>
            <el-button v-if="canCancel(row)" size="small" text type="danger" @click.stop="cancel(row)">取消</el-button>
          </template>
        </el-table-column>

        <template #empty><div class="empty">暂无发布单</div></template>
      </el-table>
    </div>

    <PublishDialog
      v-model="dialogVisible"
      :release-id="dialogReleaseId"
      :service-id="dialogServiceId"
      @deployed="onDeployed"
    />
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
</style>

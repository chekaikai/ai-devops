<script setup lang="ts">
import { ref } from 'vue'
import { useRouter } from 'vue-router'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { ElMessage, ElMessageBox } from 'element-plus'
import { request } from '@/lib/api'
import type { Release, Service } from '@/lib/types'
import PublishDialog from '@/components/PublishDialog.vue'
import QuickReleaseDialog from '@/components/QuickReleaseDialog.vue'
import RollbackDialog from '@/components/RollbackDialog.vue'
import ServiceBuildDialog from '@/components/ServiceBuildDialog.vue'
import { useAuthStore } from '@/stores/auth'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const router = useRouter()
const auth = useAuthStore()
const queryClient = useQueryClient()

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
})

// ── 参数化发布 ──────────────────────────────────────────────
// 点服务的「发布」直接打开参数化弹窗：K8s 选命名空间 + 服务名称，
// 虚拟机选版本，其余沿用上一次发布。
const quickVisible = ref(false)
const quickService = ref<Service | null>(null)
const quickEnv = ref('')

// 服务目录的「发布」= 选分支 + 选命名空间，镜像由平台自动构建：
//   - 有 K8s 发布历史 → 打开快速发布弹窗（沿用集群/命名空间/工作负载，只改分支）；
//   - 没有 K8s 历史（或虚拟机服务）→ 打开完整发布表单，先完成首次发布。
const quickReleaseVisible = ref(false)
const quickReleaseService = ref<Service | null>(null)
const quickReleaseEnv = ref('')

// 回滚：选一个历史成功版本，默认上一个版本。
const rollbackVisible = ref(false)
const rollbackService = ref<Service | null>(null)

function openRollback(svc: Service) {
  rollbackService.value = svc
  rollbackVisible.value = true
}

async function findK8sEnv(svc: Service): Promise<string> {
  const envs = svc.targets.map((target) => target.env)
  const preferred = envs[0] ?? ''
  const candidates = [preferred, ...envs.filter((env) => env !== preferred)]
  for (const env of candidates) {
    try {
      const res = await request<{ release: Release }>(
        `/api/releases/latest?serviceId=${encodeURIComponent(svc.id)}&env=${encodeURIComponent(env)}`,
      )
      if (res.release.targetType === 'k8s') return env
    } catch {
      // 该环境没有历史发布，继续看下一个环境。
    }
  }
  return ''
}

async function openQuick(svc: Service) {
  const historyEnv = await findK8sEnv(svc)
  if (historyEnv) {
    quickReleaseService.value = svc
    quickReleaseEnv.value = historyEnv
    quickReleaseVisible.value = true
    return
  }
  quickService.value = svc
  quickEnv.value = svc.targets[0]?.env ?? ''
  quickVisible.value = true
}

function onQuickDeployed(release: Release) {
  void queryClient.invalidateQueries({ queryKey: ['releases'] })
  void router.push({ name: 'release-detail', params: { id: release.id } })
}

// ── 构建配置编辑 ────────────────────────────────────────────
const buildVisible = ref(false)
const buildService = ref<Service | null>(null)

function openBuild(svc: Service) {
  buildService.value = svc
  buildVisible.value = true
}

function onBuildSaved() {
  void queryClient.invalidateQueries({ queryKey: ['services'] })
}

// ── 删除服务 ────────────────────────────────────────────────
// 删除会连同该服务的发布历史一起清理，必须二次确认；
// 有进行中的发布单时后端会拒绝，前端只负责把原因显示出来。
async function removeService(svc: Service) {
  try {
    await ElMessageBox.confirm(
      t('services.deleteConfirm', { name: svc.name }),
      t('services.deleteTitle'),
      { type: 'warning', confirmButtonText: t('services.confirmDelete'), cancelButtonText: t('common.cancel') },
    )
  } catch { return }
  try {
    await request(`/api/services/${svc.id}`, { method: 'DELETE' })
    ElMessage.success(t('services.deleted'))
    void queryClient.invalidateQueries({ queryKey: ['services'] })
    void queryClient.invalidateQueries({ queryKey: ['publish-services'] })
  } catch (e) {
    toastError(e, t('services.deleteFailed'))
  }
}

function artifactLabel(type: string) {
  switch (type) {
    case 'image': return t('services.artifactImage')
    case 'jar': return t('services.artifactJar')
    case 'war': return t('services.artifactWar')
    default: return type
  }
}

// K8s 目标一行展示「集群 / 命名空间 / 工作负载」；集群名拿不到时退回 ID 前 8 位。
function k8sTargetText(target: NonNullable<Service['k8sTarget']>) {
  const cluster = target.clusterName || target.clusterId.slice(0, 8)
  return `${cluster} / ${target.namespace} / ${target.deployment}`
}

// 部署方式按最近一次成功发布推导：K8s 发布显示 K8s，
// 其余沿用服务目录里的历史值，避免存量服务因为没有发布记录而显示空白。
function deployModeLabel(svc: Service) {
  return svc.lastTargetType === 'k8s' ? 'K8s' : svc.deployMode
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('services.title') }}</h1>
        <p class="page-desc">{{ t('services.desc') }}</p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
      </div>
    </div>

    <div v-loading="isLoading" class="cards">
      <div v-for="svc in data?.items ?? []" :key="svc.id" class="card panel">
        <div class="card-head">
          <div>
            <div class="card-title">{{ svc.name }}</div>
            <div class="card-key mono">{{ svc.key }}</div>
          </div>
          <div class="card-tags">
            <el-tag size="small" effect="plain">{{ svc.runtime }}</el-tag>
            <el-tag size="small" :type="svc.artifactType === 'image' ? 'info' : 'warning'" effect="plain">
              {{ artifactLabel(svc.artifactType) }}
            </el-tag>
          </div>
        </div>

        <div class="card-meta">
          <div class="meta-row"><span class="meta-label">{{ t('services.owner') }}</span><span>{{ svc.owner }}</span></div>
          <div class="meta-row"><span class="meta-label">{{ t('services.jenkins') }}</span><span class="mono tiny">{{ svc.jenkinsJob }}</span></div>
          <div class="meta-row"><span class="meta-label">{{ t('services.deployMode') }}</span><span>{{ deployModeLabel(svc) }}</span></div>
          <div v-if="svc.k8sTarget" class="meta-row">
            <span class="meta-label">{{ t('services.k8sTarget') }}</span>
            <span class="mono tiny meta-ellipsis" :title="k8sTargetText(svc.k8sTarget)">{{ k8sTargetText(svc.k8sTarget) }}</span>
          </div>
        </div>

        <div class="card-foot">
          <el-button
            v-if="auth.canWrite"
            size="small"
            type="success"
            plain
            @click="openQuick(svc)"
          >{{ t('services.publish') }}</el-button>
          <el-button
            v-if="auth.canWrite"
            size="small"
            type="warning"
            plain
            @click="openRollback(svc)"
          >{{ t('services.rollback') }}</el-button>
          <div class="foot-right">
            <el-button
              v-if="auth.canWrite"
              size="small"
              text
              type="danger"
              @click="removeService(svc)"
            >{{ t('common.delete') }}</el-button>
            <el-button
              v-if="auth.canWrite"
              size="small"
              text
              @click="openBuild(svc)"
            >{{ t('services.buildConfig') }}</el-button>
            <el-link type="primary" :underline="false" @click="$router.push({ path: '/releases', query: { serviceId: svc.id } })">
              {{ t('services.viewReleases') }}
            </el-link>
          </div>
        </div>
      </div>

      <div v-if="!isLoading && !(data?.items ?? []).length" class="empty panel">{{ t('services.empty') }}</div>
    </div>

    <PublishDialog
      v-model="quickVisible"
      :service-id="quickService?.id"
      :env="quickEnv"
      @deployed="onQuickDeployed"
    />

    <QuickReleaseDialog
      v-model="quickReleaseVisible"
      :service="quickReleaseService"
      :initial-env="quickReleaseEnv"
      @deployed="onQuickDeployed"
    />

    <RollbackDialog
      v-model="rollbackVisible"
      :service="rollbackService"
      @deployed="onQuickDeployed"
    />

    <ServiceBuildDialog
      v-model="buildVisible"
      :service="buildService"
      @saved="onBuildSaved"
    />
  </div>
</template>

<style scoped>
.cards {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(300px, 1fr));
  gap: 14px;
}

.card {
  padding: 16px 18px;
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.card-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 10px;
}

.card-title {
  font-size: 15px;
  font-weight: 650;
}

.card-tags {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  justify-content: flex-end;
}

.card-key {
  color: var(--ink-3);
  font-size: 12px;
  margin-top: 2px;
}

.card-meta {
  display: grid;
  gap: 6px;
}

.meta-row {
  display: flex;
  justify-content: space-between;
  gap: 10px;
  font-size: 12.5px;
}

.meta-row > span:last-child { min-width: 0; }
.meta-ellipsis { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

.meta-label {
  color: var(--ink-3);
}

.card-foot {
  margin-top: auto;
  border-top: 1px solid var(--line);
  padding-top: 12px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}

.foot-right {
  display: flex;
  align-items: center;
  gap: 10px;
}
</style>

<script setup lang="ts">
import { ref } from 'vue'
import { useRouter } from 'vue-router'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Release, Service } from '@/lib/types'
import PublishDialog from '@/components/PublishDialog.vue'
import ServiceBuildDialog from '@/components/ServiceBuildDialog.vue'
import { useAuthStore } from '@/stores/auth'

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

function openQuick(svc: Service) {
  quickService.value = svc
  quickEnv.value = svc.targets[0]?.env ?? 'prod'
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

function artifactLabel(type: string) {
  switch (type) {
    case 'image': return t('services.artifactImage')
    case 'jar': return t('services.artifactJar')
    case 'war': return t('services.artifactWar')
    default: return type
  }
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
          <div class="meta-row"><span class="meta-label">{{ t('services.deployMode') }}</span><span>{{ svc.deployMode }}</span></div>
        </div>

        <div class="targets">
          <div class="targets-title tiny muted">{{ t('services.envTargets') }}</div>
          <div v-for="target in svc.targets" :key="target.env" class="target">
            <el-tag size="small" :type="target.env === 'prod' ? 'danger' : target.env === 'staging' ? 'warning' : 'info'" effect="light">
              {{ target.env }}
            </el-tag>
            <span class="mono tiny">{{ target.ansibleGroup }}-{{ target.env }}</span>
            <span class="tiny muted">:{{ target.port }} × {{ target.replicas }}</span>
          </div>
          <div v-if="!svc.targets.length" class="tiny muted">{{ t('services.noTargets') }}</div>
        </div>

        <div class="card-foot">
          <el-button
            v-if="auth.canWrite"
            size="small"
            type="success"
            plain
            @click="openQuick(svc)"
          >{{ t('services.publish') }}</el-button>
          <div class="foot-right">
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
  font-size: 12.5px;
}

.meta-label {
  color: var(--ink-3);
}

.targets {
  border-top: 1px dashed var(--line);
  padding-top: 12px;
  display: grid;
  gap: 7px;
}

.targets-title {
  margin-bottom: 2px;
}

.target {
  display: flex;
  align-items: center;
  gap: 8px;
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

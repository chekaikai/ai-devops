<script setup lang="ts">
/**
 * 服务目录的「快速发布」。
 *
 * 和完整发布表单的区别：这里只回答两个问题——发布哪个分支、发布到哪个命名空间；
 * 镜像由平台按分支自动构建（Kaniko），版本号自动生成，其余坐标沿用该服务上次的
 * K8s 发布（集群 / 命名空间 / 工作负载 / 容器 / 镜像仓库）。
 *
 * 首次发布（没有任何历史发布）不在这里做：创建工作负载需要 YAML，
 * 请走完整发布表单。
 */
import { computed, reactive, ref, watch } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { ElMessage } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { K8sCluster, K8sOptions, RegistryOptions, Release, Service } from '@/lib/types'
import { toastError } from '@/lib/toast'

const { t } = useI18n()

const props = defineProps<{
  modelValue: boolean
  service: Service | null
  /** 有 K8s 历史发布的环境，打开时直接落在这个环境。 */
  initialEnv?: string
  /** 「立即发布」按某条历史发布单打开时，沿用它的分支与目标坐标。 */
  initialBranch?: string
  initialClusterId?: string
  initialNamespace?: string
}>()

const emit = defineEmits<{
  'update:modelValue': [value: boolean]
  deployed: [release: Release]
}>()

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

const form = reactive({
  env: '',
  branch: 'master',
  clusterId: '',
  namespace: '',
  deployment: '',
  container: '',
  workloadKind: 'Deployment' as 'Deployment' | 'StatefulSet',
  dryRun: false,
})

const imageRepo = ref('')
const registryId = ref('')
const submitting = ref(false)

const serviceId = computed(() => props.service?.id ?? '')
const serviceKey = computed(() => props.service?.key ?? '')

// ── 分支 ────────────────────────────────────────────────────
const { data: branchData, isFetching: branchesLoading, error: branchError } = useQuery({
  queryKey: ['quick-branches', () => props.service?.repoUrl, serviceId],
  queryFn: () => {
    const qs = new URLSearchParams({ repoUrl: props.service?.repoUrl ?? '' })
    if (serviceId.value) qs.set('serviceId', serviceId.value)
    return request<{ items: string[] }>(`/api/services/branches?${qs.toString()}`)
  },
  enabled: computed(() => visible.value && Boolean(props.service?.repoUrl)),
  retry: false,
})

const branchOptions = computed(() => branchData.value?.items ?? [])
const branchErrorText = computed(() => {
  const err = branchError.value
  return err instanceof Error ? err.message : ''
})

// ── 集群 / 命名空间 ─────────────────────────────────────────
const { data: clusters } = useQuery({
  queryKey: ['quick-clusters'],
  queryFn: () => request<{ items: K8sCluster[] }>('/api/k8s'),
  enabled: computed(() => visible.value),
  retry: false,
})

const { data: k8sOptions, isFetching: optionsLoading } = useQuery({
  queryKey: ['quick-k8s-options', () => form.clusterId],
  queryFn: () => request<K8sOptions>(`/api/k8s/${form.clusterId}/options`),
  enabled: computed(() => visible.value && Boolean(form.clusterId)),
  retry: false,
})

const namespaces = computed(() => k8sOptions.value?.namespaces?.map((item) => item.name) ?? [])
const workloads = computed(() =>
  (k8sOptions.value?.deployments ?? []).filter((item) => item.namespace === form.namespace),
)

// 当前选中的工作负载是否被缩到 0 副本（服务被关闭）。发布后平台会自动拉起。
const selectedWorkload = computed(() =>
  workloads.value.find((item) => item.name === form.deployment.trim()) ?? null,
)
const stoppedWorkload = computed(() => selectedWorkload.value?.replicas === 0)

// ── 镜像仓库 ────────────────────────────────────────────────
const { data: registryOptions } = useQuery({
  queryKey: ['quick-registry-options'],
  queryFn: () => request<RegistryOptions>('/api/registries/options'),
  enabled: computed(() => visible.value),
  retry: false,
})

async function fillImageRepo() {
  if (imageRepo.value) return
  const key = serviceKey.value
  const registry = registryId.value || registryOptions.value?.defaultId || ''
  if (!key || !registry) return
  try {
    const res = await request<{ imageRepo: string }>(
      `/api/registries/${registry}/image-repo?service=${encodeURIComponent(key)}`,
    )
    imageRepo.value = res.imageRepo
  } catch {
    // 仓库不可达不挡发布：后端会用默认镜像库兜底。
  }
}

// ── 上次发布坐标 ────────────────────────────────────────────
async function applyLatest(env: string) {
  if (!serviceId.value) return
  try {
    const res = await request<{ release: Release }>(
      `/api/releases/latest?serviceId=${encodeURIComponent(serviceId.value)}&env=${encodeURIComponent(env)}`,
    )
    const release = res.release
    if (release.target?.clusterId) form.clusterId = release.target.clusterId
    if (release.target?.namespace) form.namespace = release.target.namespace
    if (release.target?.deployment) form.deployment = release.target.deployment
    if (release.target?.container) form.container = release.target.container
    if (release.target?.workloadKind) form.workloadKind = release.target.workloadKind
    if (release.target?.imageRepo) imageRepo.value = release.target.imageRepo
    if (release.registryId) registryId.value = release.registryId
  } catch {
    // 该环境没有历史发布：保留默认值，提交时后端会给出明确错误。
  }
}

// 工作负载必须已经存在：快速发布只改镜像，不创建新工作负载。
const workloadMissing = computed(() => {
  // 集群不可达时拿不到清单，交给后端报错，不在这里误判。
  if (!k8sOptions.value || !form.namespace) return false
  return !workloads.value.some((item) => item.name === form.deployment.trim())
})

const imagePreview = computed(() => {
  const repo = imageRepo.value || `harbor.pcxx.internal/${serviceKey.value || 'service'}`
  return `${repo}:自动`
})

// ── 打开时初始化 ────────────────────────────────────────────
watch(
  () => [props.modelValue, props.service?.id] as const,
  async ([open]) => {
    if (!open || !props.service) return
    const targets = props.service.targets ?? []
    const envs = targets.map((target) => target.env)
    form.env = props.initialEnv || envs[0] || ''
    form.branch = props.initialBranch || props.service.defaultBranch || 'master'
    form.clusterId = ''
    form.namespace = ''
    form.deployment = props.service.key
    form.container = ''
    form.workloadKind = 'Deployment'
    form.dryRun = false
    imageRepo.value = ''
    registryId.value = registryOptions.value?.defaultId || ''

    await applyLatest(form.env)
    if (props.initialClusterId) form.clusterId = props.initialClusterId
    if (props.initialNamespace) form.namespace = props.initialNamespace
    if (!form.clusterId) {
      form.clusterId = clusters.value?.items?.[0]?.id ?? ''
    }
    if (!form.namespace) {
      form.namespace = k8sOptions.value?.defaultNamespace || 'default'
    }
    await fillImageRepo()
  },
)

// 环境切换时重新套用该环境的历史坐标。
watch(() => form.env, (env) => {
  if (visible.value) void applyLatest(env)
})

// 集群切换：命名空间回落到该集群默认值。
watch(() => form.clusterId, (id, previous) => {
  if (!id || id === previous) return
  form.namespace = ''
  form.deployment = form.deployment || serviceKey.value
})

watch([() => form.clusterId, namespaces], () => {
  if (!form.namespace && namespaces.value.length) {
    form.namespace = k8sOptions.value?.defaultNamespace || namespaces.value[0]
  }
})

watch(registryOptions, () => {
  if (!registryId.value) registryId.value = registryOptions.value?.defaultId || ''
  void fillImageRepo()
})

/**
 * 命名空间里没有同名工作负载时，按默认配置生成一份最小 YAML 交给部署器创建：
 * 1 副本 + ClusterIP Service，镜像由部署阶段替换成本次构建产物。
 * 快速发布不暴露 YAML 编辑，想要自定义副本/探针请走完整发布表单。
 */
function buildManifest(): string {
  const name = form.deployment.trim()
  const ns = form.namespace
  const container = form.container.trim() || name
  const image = `${imageRepo.value || `harbor.pcxx.internal/${serviceKey.value}`}:${form.branch || 'latest'}`
  const replicas = form.workloadKind === 'StatefulSet' ? '' : 'replicas: 1\n'
  const serviceName = form.workloadKind === 'StatefulSet' ? `serviceName: ${name}\n` : ''
  return `apiVersion: apps/v1
kind: ${form.workloadKind}
metadata:
  name: ${name}
  namespace: ${ns}
  labels:
    app: ${name}
spec:
  ${serviceName}${replicas}  selector:
    matchLabels:
      app: ${name}
  template:
    metadata:
      labels:
        app: ${name}
    spec:
      containers:
        - name: ${container}
          image: ${image}
          ports:
            - containerPort: 80
---
apiVersion: v1
kind: Service
metadata:
  name: ${name}
  namespace: ${ns}
  labels:
    app: ${name}
spec:
  type: ClusterIP
  selector:
    app: ${name}
  ports:
    - name: http
      port: 80
      targetPort: 80
`
}

async function submit() {
  if (!props.service) return
  if (!props.service.repoUrl) {
    ElMessage.warning(t('publish.repoMissing'))
    return
  }
  if (!form.branch) { ElMessage.warning(t('publish.branchRequired')); return }
  if (!form.clusterId) { ElMessage.warning(t('publish.clusterRequired')); return }
  if (!form.namespace) { ElMessage.warning(t('publish.namespaceRequired')); return }
  if (!form.deployment.trim()) { ElMessage.warning(t('publish.deploymentRequired')); return }

  submitting.value = true
  try {
    const res = await request<{ release: Release }>('/api/releases', {
      method: 'POST',
      body: {
        serviceId: props.service.id,
        env: form.env,
        // 版本号留空：后端按提交时间生成，并作为镜像 tag。
        version: '',
        branch: form.branch,
        target: {
          type: 'k8s',
          clusterId: form.clusterId,
          namespace: form.namespace,
          deployment: form.deployment.trim(),
          container: form.container.trim() || undefined,
          workloadKind: form.workloadKind,
          imageRepo: imageRepo.value || undefined,
          registryId: registryId.value || undefined,
          // 工作负载不存在时由平台按默认配置创建，避免快速发布直接失败。
          manifest: workloadMissing.value ? buildManifest() : undefined,
        },
        dryRun: form.dryRun,
        skipBuild: false,
      },
    })
    ElMessage.success(t('publish.submitted'))
    visible.value = false
    emit('deployed', res.release)
  } catch (e) {
    toastError(e, t('publish.submitFailed'))
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <el-dialog
    v-model="visible"
    :title="t('publish.quickTitle', { name: service?.name ?? '' })"
    width="640px"
    top="8vh"
    destroy-on-close
    class="quick-release-dialog"
  >
    <div class="quick-head">
      <div class="quick-service">
        <span class="service-name">{{ service?.name }}</span>
        <span class="mono tiny">{{ service?.repoUrl || t('publish.repoMissingShort') }}</span>
      </div>
      <el-tag size="small" effect="plain" type="success">{{ t('publish.quickBadge') }}</el-tag>
    </div>

    <el-form label-position="top" class="quick-form">
      <div class="grid-2">
        <el-form-item :label="t('publish.branch')">
          <el-select
            v-model="form.branch"
            filterable
            allow-create
            default-first-option
            :loading="branchesLoading"
            :placeholder="t('publish.branchPlaceholder')"
            style="width: 100%"
          >
            <el-option v-for="name in branchOptions" :key="name" :label="name" :value="name" />
          </el-select>
          <div v-if="branchErrorText" class="field-error">{{ branchErrorText }}</div>
          <div v-else-if="branchOptions.length" class="field-hint">{{ t('publish.branchCount', { n: branchOptions.length }) }}</div>
        </el-form-item>

        <el-form-item :label="t('publish.k8sCluster')">
          <el-select v-model="form.clusterId" style="width: 100%" :placeholder="t('publish.clusterRequired')">
            <el-option v-for="cluster in clusters?.items ?? []" :key="cluster.id" :label="cluster.name" :value="cluster.id" />
          </el-select>
        </el-form-item>
      </div>

      <div class="grid-2">
        <el-form-item :label="t('publish.namespace')">
          <el-select
            v-model="form.namespace"
            filterable
            allow-create
            default-first-option
            :loading="optionsLoading"
            :placeholder="t('publish.selectNamespace')"
            style="width: 100%"
          >
            <el-option v-for="name in namespaces" :key="name" :label="name" :value="name" />
          </el-select>
        </el-form-item>

        <el-form-item :label="t('publish.serviceName')">
          <el-select
            v-model="form.deployment"
            filterable
            allow-create
            default-first-option
            :placeholder="t('publish.selectDeployment')"
            style="width: 100%"
          >
            <el-option
              v-for="item in workloads"
              :key="item.name"
              :label="item.replicas === 0 ? `${item.name}（已停止）` : item.name"
              :value="item.name"
            />
          </el-select>
        </el-form-item>
      </div>

      <div class="grid-2">
        <el-form-item :label="t('publish.containerOptional')">
          <el-input v-model="form.container" :placeholder="t('publish.containerAuto')" />
        </el-form-item>
      </div>

      <div class="auto-grid">
        <div class="auto-item">
          <span>{{ t('publish.version') }}</span>
          <strong>{{ t('publish.autoTag') }}</strong>
        </div>
        <div class="auto-item">
          <span>{{ t('publish.image') }}</span>
          <strong class="mono">{{ imagePreview }}</strong>
        </div>
      </div>

      <div class="dry-run-row">
        <el-switch v-model="form.dryRun" />
        <span>{{ t('publish.dryRunLabel') }}</span>
      </div>

      <el-alert type="info" :closable="false" show-icon class="quick-tip" :title="t('publish.quickHint')" />
      <el-alert
        v-if="stoppedWorkload"
        type="success"
        :closable="false"
        show-icon
        class="quick-tip"
        :title="t('publish.quickWorkloadStopped')"
      />
      <el-alert
        v-if="workloadMissing"
        type="warning"
        :closable="false"
        show-icon
        class="quick-tip"
        :title="t('publish.quickWorkloadMissing')"
      />
      <el-alert
        v-if="service && !service.repoUrl"
        type="warning"
        :closable="false"
        show-icon
        class="quick-tip"
        :title="t('publish.repoMissing')"
      />
    </el-form>

    <template #footer>
      <el-button @click="visible = false">{{ t('common.cancel') }}</el-button>
      <el-button type="primary" :loading="submitting" @click="submit">{{ t('publish.submit') }}</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.quick-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 12px;
  padding: 10px 12px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--surface-2);
}

.quick-service {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.service-name {
  font-weight: 650;
  font-size: 14px;
}

.quick-form :deep(.el-form-item) {
  margin-bottom: 14px;
}

.grid-2 {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 0 14px;
}

.auto-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
  margin-bottom: 12px;
}

.auto-item {
  display: flex;
  flex-direction: column;
  gap: 3px;
  padding: 9px 11px;
  border: 1px dashed var(--line);
  border-radius: 9px;
  background: var(--surface-2);
  font-size: 11.5px;
  color: var(--ink-3);
}

.auto-item strong {
  font-size: 12.5px;
  color: var(--ink-2);
  word-break: break-all;
}

.dry-run-row {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 12px;
  font-size: 12.5px;
  color: var(--ink-2);
}

.field-hint {
  margin-top: 3px;
  font-size: 11.5px;
  color: var(--ink-3);
}

.field-error {
  margin-top: 3px;
  font-size: 11.5px;
  color: var(--danger);
}

.quick-tip {
  margin-top: 6px;
}

@media (max-width: 720px) {
  .grid-2,
  .auto-grid {
    grid-template-columns: 1fr;
  }
}
</style>

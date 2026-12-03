<script setup lang="ts">
/**
 * 服务目录的「回滚」：从成功的历史版本里选一个回滚，默认上一个版本。
 *
 * 版本选择用下拉框（与发布列表 / 发布详情页的回滚保持一致），
 * 回滚走后端 /api/releases/{id}/rollback：复用该版本的目标坐标与镜像仓库，
 * 自动放行并立即执行。
 */
import { computed, ref, watch } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Release, Service } from '@/lib/types'
import { toastError } from '@/lib/toast'

const { t } = useI18n()

const props = defineProps<{
  modelValue: boolean
  service: Service | null
}>()

const emit = defineEmits<{
  'update:modelValue': [value: boolean]
  deployed: [release: Release]
}>()

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

const selectedId = ref('')
const submitting = ref(false)

const { data, isFetching } = useQuery({
  queryKey: ['rollback-releases', () => props.service?.id],
  queryFn: () => request<{ items: Release[] }>(
    `/api/releases?serviceId=${encodeURIComponent(props.service?.id ?? '')}&status=success&limit=200`,
  ),
  enabled: computed(() => visible.value && Boolean(props.service?.id)),
})

// 只保留「成功 + 非预演 + 非回滚单」，按时间倒序并按版本去重。
const succeeded = computed(() => (data.value?.items ?? [])
  .filter((release) => release.status === 'success' && !release.dryRun && !release.rollbackFrom)
  .sort((a, b) => (b.finishedAt ?? b.createdAt).localeCompare(a.finishedAt ?? a.createdAt)))

// 回滚只在「当前版本所在环境」内进行，避免把 qas 的版本回滚到 dev。
const scopeEnv = computed(() => succeeded.value[0]?.env ?? '')

const candidates = computed(() => {
  const seen = new Set<string>()
  return succeeded.value
    .filter((release) => release.env === scopeEnv.value)
    .filter((release) => {
      if (seen.has(release.version)) return false
      seen.add(release.version)
      return true
    })
    .slice(0, 50)
})

const current = computed(() => candidates.value[0] ?? null)
const selected = computed(() => candidates.value.find((release) => release.id === selectedId.value) ?? null)
const canRollback = computed(() => candidates.value.length >= 2 && Boolean(selectedId.value))

watch(
  () => [props.modelValue, candidates.value] as const,
  ([open, list]) => {
    if (!open) return
    // 默认上一个版本（第二条记录）。
    selectedId.value = list[1]?.id ?? ''
  },
  { immediate: true },
)

function fmt(value: string | null): string {
  if (!value) return '—'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString()
}

function imageTag(release: Release): string {
  const image = release.image || ''
  const slash = image.lastIndexOf('/')
  const idx = image.lastIndexOf(':')
  return idx > slash ? image.slice(idx + 1) : '—'
}

async function submit() {
  const target = selected.value
  if (!target) return
  try {
    await ElMessageBox.confirm(
      t('publish.rollbackConfirm', { version: target.version }),
      t('publish.rollbackTitle', { name: props.service?.name ?? '' }),
      { type: 'warning' },
    )
  } catch {
    return
  }
  submitting.value = true
  try {
    const res = await request<{ release: Release }>(`/api/releases/${target.id}/rollback`, {
      method: 'POST',
      body: {},
    })
    ElMessage.success(t('publish.rollbackDone'))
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
    :title="t('publish.rollbackTitle', { name: service?.name ?? '' })"
    width="560px"
    top="10vh"
    destroy-on-close
  >
    <div class="rb-head">
      <div class="rb-service">
        <span class="rb-name">{{ service?.name }}</span>
        <span class="tiny mono">{{ service?.repoUrl || t('publish.repoMissingShort') }}</span>
      </div>
      <el-tag v-if="current" size="small" effect="plain" type="success">
        {{ t('publish.rollbackCurrent') }} {{ current.version }}
      </el-tag>
    </div>

    <el-alert type="warning" :closable="false" show-icon class="rb-tip" :title="t('publish.rollbackHint')" />

    <el-form label-position="top">
      <el-form-item :label="t('publish.rollbackVersion')">
        <el-select
          v-model="selectedId"
          filterable
          :loading="isFetching"
          :placeholder="t('publish.rollbackSelect')"
          style="width: 100%"
          :disabled="candidates.length < 2"
        >
          <el-option
            v-for="(release, index) in candidates"
            :key="release.id"
            :label="`${release.version} · ${release.env} · ${fmt(release.finishedAt || release.createdAt)}`"
            :value="release.id"
          >
            <div class="rb-option">
              <span class="rb-version mono">{{ release.version }}</span>
              <el-tag v-if="index === 0" size="small" effect="plain">{{ t('publish.rollbackCurrent') }}</el-tag>
              <el-tag v-else-if="index === 1" size="small" type="warning" effect="plain">
                {{ t('publish.rollbackDefault') }}
              </el-tag>
              <el-tag size="small" effect="plain" type="info">{{ release.env }}</el-tag>
              <span class="rb-meta">{{ fmt(release.finishedAt || release.createdAt) }}</span>
            </div>
          </el-option>
        </el-select>
        <div v-if="!isFetching && candidates.length < 2" class="rb-empty">
          {{ t('publish.rollbackEmpty') }}
        </div>
      </el-form-item>

      <div v-if="selected" class="rb-detail">
        <div><span>{{ t('publish.image') }}</span><strong class="mono">{{ selected.image || imageTag(selected) }}</strong></div>
        <div v-if="selected.target?.namespace"><span>{{ t('publish.namespace') }}</span><strong>{{ selected.target.namespace }}</strong></div>
        <div v-if="selected.target?.deployment"><span>{{ t('publish.serviceName') }}</span><strong>{{ selected.target.deployment }}</strong></div>
      </div>
    </el-form>

    <template #footer>
      <el-button @click="visible = false">{{ t('common.cancel') }}</el-button>
      <el-button type="danger" :loading="submitting" :disabled="!canRollback" @click="submit">
        {{ t('publish.rollbackSubmit') }}
      </el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.rb-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 10px;
  padding: 10px 12px;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--surface-2);
}

.rb-service {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.rb-name {
  font-weight: 650;
  font-size: 14px;
}

.rb-tip {
  margin-bottom: 12px;
}

.rb-option {
  display: flex;
  align-items: center;
  gap: 8px;
}

.rb-version {
  font-weight: 600;
  color: var(--ink);
}

.rb-meta {
  margin-left: auto;
  font-size: 11.5px;
  color: var(--ink-3);
}

.rb-empty {
  margin-top: 4px;
  font-size: 12px;
  color: var(--warn);
}

.rb-detail {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 10px 12px;
  border: 1px dashed var(--line);
  border-radius: 9px;
  background: var(--surface-2);
}

.rb-detail > div {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 12px;
  font-size: 12px;
  color: var(--ink-3);
}

.rb-detail strong {
  color: var(--ink-2);
  font-weight: 500;
  word-break: break-all;
  text-align: right;
}
</style>

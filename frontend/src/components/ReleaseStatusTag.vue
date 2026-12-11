<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ReleaseStatus } from '@/lib/types'

const { t } = useI18n()

const props = defineProps<{
  status: ReleaseStatus | string
  /** 预演单没有真正下发到目标环境，不能显示成「成功」。 */
  dryRun?: boolean
}>()

const map: Record<string, { type: 'success' | 'warning' | 'danger' | 'info' | 'primary' }> = {
  pending_approval: { type: 'warning' },
  approved: { type: 'primary' },
  deploying: { type: 'primary' },
  rolling_back: { type: 'danger' },
  success: { type: 'success' },
  failed: { type: 'danger' },
  rejected: { type: 'info' },
  cancelled: { type: 'info' },
}

const view = computed(() => {
  // 预演只验证流程，没有触碰真实环境：显示「预演通过」而不是绿色的「成功」。
  if (props.dryRun && props.status === 'success') {
    return { label: t('releaseStatus.dryRunSuccess'), type: 'info' as const }
  }
  const label = t(`releaseStatus.${props.status}`, props.status as string)
  const entry = map[props.status]
  return { label, type: entry?.type ?? ('info' as const) }
})

const inProgress = computed(() =>
  !props.dryRun && (props.status === 'deploying' || props.status === 'rolling_back'),
)
</script>

<template>
  <el-tag :type="view.type" size="small" effect="light" round>
    <span v-if="inProgress" class="running-dot"></span>{{ view.label }}
  </el-tag>
</template>

<style scoped>
/* 用静态圆点表示进行中：之前 1.1s 的闪烁动画会让人觉得页面在闪。 */
.running-dot {
  display: inline-block;
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
  margin-right: 5px;
}
</style>

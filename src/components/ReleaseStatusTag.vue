<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ReleaseStatus } from '@/lib/types'

const { t } = useI18n()

const props = defineProps<{ status: ReleaseStatus | string }>()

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
  const label = t(`releaseStatus.${props.status}`, props.status as string)
  const entry = map[props.status]
  return { label, type: entry?.type ?? ('info' as const) }
})
</script>

<template>
  <el-tag :type="view.type" size="small" effect="light" round>
    <span v-if="status === 'deploying' || status === 'rolling_back'" class="pulse"></span>{{ view.label }}
  </el-tag>
</template>

<style scoped>
.pulse {
  display: inline-block;
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
  margin-right: 5px;
  animation: blink 1.1s ease-in-out infinite;
}

@keyframes blink {
  0%,
  100% {
    opacity: 0.3;
  }
  50% {
    opacity: 1;
  }
}
</style>

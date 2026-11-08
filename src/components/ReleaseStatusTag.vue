<script setup lang="ts">
import { computed } from 'vue'
import type { ReleaseStatus } from '@/lib/types'

const props = defineProps<{ status: ReleaseStatus | string }>()

const map: Record<string, { label: string; type: 'success' | 'warning' | 'danger' | 'info' | 'primary' }> = {
  pending_approval: { label: '待审批', type: 'warning' },
  approved: { label: '已批准', type: 'primary' },
  deploying: { label: '发布中', type: 'primary' },
  rolling_back: { label: '回滚中', type: 'danger' },
  success: { label: '成功', type: 'success' },
  failed: { label: '失败', type: 'danger' },
  rejected: { label: '已驳回', type: 'info' },
  cancelled: { label: '已取消', type: 'info' },
}

const view = computed(() => map[props.status] ?? { label: props.status, type: 'info' as const })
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

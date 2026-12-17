<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'

/**
 * 流水线状态标签。
 *
 * 三层（执行 / 阶段 / 步骤）共用同一套状态，所以只做一个组件：
 * 否则「运行中」在三个地方会各自用不同颜色，页面看起来像三套系统。
 */
const props = defineProps<{ status: string }>()

const { t } = useI18n()

const TYPES: Record<string, 'success' | 'warning' | 'danger' | 'info' | 'primary'> = {
  pending: 'info',
  queued: 'info',
  running: 'primary',
  success: 'success',
  failed: 'danger',
  canceled: 'info',
  timeout: 'danger',
  waiting_approval: 'warning',
  skipped: 'info',
}

const type = computed(() => TYPES[props.status] ?? 'info')
const label = computed(() => t(`pipelineStatus.${props.status}`, props.status))
/** 只有执行中才显示脉冲点：静止的状态加动画会让人以为页面在卡。 */
const active = computed(() => props.status === 'running')
</script>

<template>
  <el-tag :type="type" size="small" effect="light" round>
    <span v-if="active" class="run-dot" />{{ label }}
  </el-tag>
</template>

<style scoped>
.run-dot {
  display: inline-block;
  width: 6px;
  height: 6px;
  margin-right: 5px;
  border-radius: 50%;
  background: currentColor;
}
</style>

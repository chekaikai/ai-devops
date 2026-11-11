<script setup lang="ts">
/**
 * Jenkins 风格的流水线阶段视图：横向 stage 卡片 + 连接箭头。
 *
 * 与 el-steps 的竖排不同，这里刻意保持「一条 pipeline 从左到右推进」的读法，
 * 和 Jenkins Blue Ocean / 经典 stage view 一致：看一眼就知道卡在第几段、
 * 哪一段失败、每段花了多久。
 *
 * 弹窗里的「本次将执行的阶段」预览和详情页的实跑进度共用这个组件，
 * 保证用户点发布前看到的阶段名和跑起来的阶段名完全一致。
 */
import { useI18n } from 'vue-i18n'

export interface StageItem {
  name: string
  status: string
  startedAt?: string | null
  finishedAt?: string | null
}

const props = withDefaults(defineProps<{
  steps: StageItem[]
  /** 只显示阶段名与状态点，用于弹窗预览。 */
  compact?: boolean
  /** 当前时间基准，用于「执行中」阶段的实时耗时；由父组件定时刷新。 */
  now?: number
}>(), { compact: false, now: 0 })

const { t } = useI18n()

const STATUS_KEYS = ['pending', 'running', 'success', 'failed', 'skipped'] as const
const statusText = (status: string) =>
  (STATUS_KEYS as readonly string[]).includes(status) ? t(`pipelineStages.${status}`) : status

function duration(start?: string | null, end?: string | null) {
  if (!start) return ''
  const from = new Date(start).getTime()
  if (Number.isNaN(from)) return ''
  const to = end ? new Date(end).getTime() : (props.now || Date.now())
  const ms = Math.max(0, to - from)
  if (ms < 1000) return `${ms}ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`
  const minutes = Math.floor(ms / 60_000)
  return `${minutes}m${Math.round((ms % 60_000) / 1000)}s`
}
</script>

<template>
  <div class="stages" :class="{ compact }">
    <template v-for="(step, index) in steps" :key="index">
      <div class="stage" :class="step.status">
        <div class="stage-head">
          <span class="seq">{{ index + 1 }}</span>
          <span class="dot" />
        </div>
        <div class="stage-name" :title="step.name">{{ step.name }}</div>
        <div v-if="!compact" class="stage-meta">
          <span class="state">{{ statusText(step.status) }}</span>
          <span v-if="duration(step.startedAt, step.finishedAt)" class="time mono">
            {{ duration(step.startedAt, step.finishedAt) }}
          </span>
        </div>
      </div>
      <div v-if="index < steps.length - 1" class="link" aria-hidden="true">
        <span class="line" />
        <span class="tip" />
      </div>
    </template>
  </div>
</template>

<style scoped>
.stages {
  display: flex;
  align-items: stretch;
  overflow-x: auto;
  padding: 2px 2px 6px;
}

.stage {
  flex: 1 1 0;
  min-width: 118px;
  padding: 10px 12px;
  border: 1px solid var(--line);
  border-radius: 8px;
  background: var(--surface);
  transition: border-color 0.2s ease, background 0.2s ease;
}

.stage-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
}

.seq {
  font-size: 11px;
  font-weight: 600;
  color: var(--ink-3);
  font-variant-numeric: tabular-nums;
}

.dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: #cbd5e1;
}

.stage-name {
  margin-top: 4px;
  font-size: 13px;
  font-weight: 550;
  line-height: 1.35;
  color: var(--ink);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.stage-meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-top: 6px;
  font-size: 11px;
  color: var(--ink-3);
}

/* ── 状态色 ─────────────────────────────────────────────── */

.stage.success {
  border-color: #b6e3c7;
  background: #f4fbf6;
}

.stage.success .dot {
  background: var(--ok);
}

.stage.failed {
  border-color: #f2bcbc;
  background: #fdf4f4;
}

.stage.failed .dot {
  background: var(--danger);
}

.stage.running {
  border-color: #9fbcff;
  background: #f4f8ff;
  box-shadow: 0 0 0 3px rgba(47, 111, 237, 0.09);
}

.stage.running .dot {
  background: var(--brand);
  animation: pulse 1.4s ease-in-out infinite;
}

.stage.running .state {
  color: var(--brand);
  font-weight: 600;
}

.stage.pending {
  background: #fbfcfd;
}

.stage.pending .stage-name {
  color: var(--ink-2);
}

.stage.skipped {
  border-style: dashed;
  background: #fbfcfd;
}

.stage.skipped .stage-name {
  color: var(--ink-3);
}

@keyframes pulse {
  0%, 100% { transform: scale(1); opacity: 1; }
  50% { transform: scale(1.35); opacity: 0.55; }
}

/* ── 连接箭头 ───────────────────────────────────────────── */

.link {
  display: flex;
  align-items: center;
  flex: 0 0 22px;
  padding: 0 2px;
}

.line {
  flex: 1;
  height: 1px;
  background: var(--line);
}

.tip {
  width: 0;
  height: 0;
  border-top: 4px solid transparent;
  border-bottom: 4px solid transparent;
  border-left: 5px solid var(--line);
}

/* ── 紧凑模式（弹窗预览） ───────────────────────────────── */

.stages.compact .stage {
  min-width: 0;
  padding: 7px 9px;
}

.stages.compact .stage-name {
  margin-top: 2px;
  font-size: 12px;
}

.stages.compact .seq {
  font-size: 10px;
}

.stages.compact .dot {
  width: 6px;
  height: 6px;
}
</style>

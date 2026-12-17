<script setup lang="ts">
import { computed, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import type { PipelineDefinition, PipelineStepExecution } from '@/lib/types'
import PipelineStatusTag from './PipelineStatusTag.vue'

const props = defineProps<{
  snapshot: PipelineDefinition
  steps: PipelineStepExecution[]
  selected: string
}>()
const emit = defineEmits<{ select: [stepKey: string] }>()
const { t } = useI18n()
const arrow = useId()
const nodeWidth = 172
const nodeHeight = 66

const definitions = computed(() => (props.snapshot.stages ?? []).flatMap((stage) =>
  stage.steps.map((step) => ({ ...step, stageName: stage.name })),
))
const states = computed(() => new Map(props.steps.map((step) => [step.stepKey, step])))
const nodes = computed(() => {
  const definitionsByKey = new Map(definitions.value.map((step) => [step.key, step]))
  const depths = new Map<string, number>()
  const visiting = new Set<string>()
  const rows = new Map<number, number>()
  function depth(key: string): number {
    if (depths.has(key)) return depths.get(key)!
    if (visiting.has(key)) return 0
    visiting.add(key)
    const parents = definitionsByKey.get(key)?.needs ?? []
    const level = Math.max(0, ...parents.filter((parent) => definitionsByKey.has(parent)).map((parent) => depth(parent) + 1))
    visiting.delete(key)
    depths.set(key, level)
    return level
  }
  const useSavedLayout = definitions.value.every((step) => step.position)
  return definitions.value.map((step) => {
    const column = depth(step.key)
    const row = rows.get(column) ?? 0
    rows.set(column, row + 1)
    const position = useSavedLayout ? step.position : undefined
    const state = states.value.get(step.key)
    return {
      ...step,
      x: position?.x ?? 20 + column * 230,
      y: position?.y ?? 18 + row * 84,
      status: state?.status ?? 'pending',
      error: state?.error ?? '',
    }
  })
})
const edges = computed(() => {
  const byKey = new Map(nodes.value.map((node) => [node.key, node]))
  return nodes.value.flatMap((target) => (target.needs ?? []).flatMap((key) => {
    const source = byKey.get(key)
    if (!source) return []
    const forward = target.x >= source.x
    const from = source.x + (forward ? nodeWidth : 0)
    const to = target.x + (forward ? 0 : nodeWidth)
    const sourceY = source.y + nodeHeight / 2
    const targetY = target.y + nodeHeight / 2
    const bend = Math.max(32, Math.abs(to - from) / 2) * (forward ? 1 : -1)
    return [{ key: `${source.key}:${target.key}`, path: `M ${from} ${sourceY} C ${from + bend} ${sourceY}, ${to - bend} ${targetY}, ${to} ${targetY}` }]
  }))
})
const bounds = computed(() => ({
  width: Math.max(240, ...nodes.value.map((node) => node.x + nodeWidth + 24)),
  height: Math.max(110, ...nodes.value.map((node) => node.y + nodeHeight + 18)),
}))
</script>

<template>
  <div v-if="nodes.length" class="graph-scroll" role="region" :aria-label="t('pipelineExecution.graphTitle')" tabindex="0">
    <div class="graph-canvas" :style="{ width: bounds.width + 'px', height: bounds.height + 'px' }">
      <svg :width="bounds.width" :height="bounds.height" aria-hidden="true">
        <defs>
          <marker :id="arrow" markerWidth="6" markerHeight="6" refX="5" refY="3" orient="auto">
            <path d="M 0 0 L 6 3 L 0 6 Z" class="edge-arrow" />
          </marker>
        </defs>
        <path v-for="edge in edges" :key="edge.key" :d="edge.path" class="edge" :marker-end="`url(#${arrow})`" />
      </svg>
      <button
        v-for="node in nodes" :key="node.key" type="button" class="graph-node" :data-step="node.key"
        :class="{ 'graph-node-error': ['failed', 'timeout'].includes(node.status) }"
        :aria-pressed="selected === node.key" :title="node.error || node.name || node.key"
        :style="{ left: node.x + 'px', top: node.y + 'px', width: nodeWidth + 'px', height: nodeHeight + 'px' }"
        @click="emit('select', node.key)"
      >
        <strong>{{ node.name || node.key }}</strong>
        <span class="graph-node-meta"><small>{{ node.stageName }}</small><PipelineStatusTag :status="node.status" /></span>
      </button>
    </div>
  </div>
</template>

<style scoped>
.graph-scroll { overflow: auto; max-height: 440px; border: 1px solid var(--el-border-color); border-radius: 8px; }
.graph-canvas { position: relative; background: var(--el-fill-color-light); }
svg { position: absolute; inset: 0; pointer-events: none; }
.edge { fill: none; stroke: var(--el-text-color-secondary); stroke-width: 1.5; }
.edge-arrow { fill: var(--el-text-color-secondary); }
.graph-node { position: absolute; display: grid; align-content: center; gap: 6px; padding: 8px 10px; border-radius: 8px; border: 1px solid var(--el-border-color); background: var(--el-bg-color); color: var(--el-text-color-primary); text-align: left; cursor: pointer; }
.graph-node-error { border-color: var(--el-color-danger); }
.graph-node[aria-pressed="true"] { outline: 2px solid var(--el-color-primary); outline-offset: 1px; }
.graph-node-meta { display: flex; align-items: center; justify-content: space-between; gap: 6px; }
.graph-node strong, .graph-node small { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
.graph-node small { color: var(--el-text-color-secondary); }
</style>

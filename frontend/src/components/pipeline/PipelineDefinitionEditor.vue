<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ElMessage } from 'element-plus'
import type { PipelineDefinition, PipelinePlugin, PipelineStepDef } from '@/lib/types'
import { hasFormSchema, nextBatch } from '@/lib/pipelineInputs'
import StepInputFields from '@/components/pipeline/StepInputFields.vue'

const props = withDefaults(defineProps<{
  modelValue: PipelineDefinition
  plugins?: PipelinePlugin[]
}>(), { plugins: () => [] })

const emit = defineEmits<{ 'update:modelValue': [PipelineDefinition] }>()

const { t } = useI18n()

interface StepForm {
  key: string
  name: string
  plugin: string
  needs: string[]
  condition: string
  retries: number
  timeoutSec: number
  continueOnError: boolean
  approval: boolean
  position?: { x: number; y: number }
  inputJson: string
  /** 表单模式下的结构化入参；与 inputJson 保持同步，JSON 模式下切回表单时再解析。 */
  inputObj: Record<string, unknown>
  /** true = 显示 JSON 文本框；false = 显示下拉表单（仅对已知插件有效）。 */
  useJson: boolean
}

interface StageForm {
  key: string
  name: string
  steps: StepForm[]
}

const form = reactive<{ timeoutSec: number; maxParallel: number; stages: StageForm[] }>({
  timeoutSec: 0,
  maxParallel: 0,
  stages: [],
})

/** 每个步骤的 JSON 错误按「阶段序号-步骤序号」记，避免整表单一起变红。 */
const inputErrors = reactive<Record<string, string>>({})

/** 最近一次「已接受」的定义签名，用来忽略自己发出去的回路更新。 */
let lastSignature = ''
/** 静默标记：自己 emit 出去的值回流时不重建表单，否则光标会被冲掉。 */
let suppress = false

function stepPath(stageIndex: number, stepIndex: number) {
  return `${stageIndex}-${stepIndex}`
}

function signatureOf(def: PipelineDefinition) {
  return JSON.stringify(def)
}

/** 解析当前 JSON 文本框；失败或不是对象时返回 null。 */
function parseInputJson(raw: string): Record<string, unknown> | null {
  const text = raw.trim()
  if (!text) return {}
  try {
    const parsed: unknown = JSON.parse(text)
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>
    }
  } catch {
    /* 交给调用方提示 */
  }
  return null
}

function toForm(def: PipelineDefinition) {
  form.timeoutSec = def.timeoutSec ?? 0
  form.maxParallel = def.maxParallel ?? 0
  form.stages = (def.stages ?? []).map((stage) => ({
    key: stage.key,
    name: stage.name,
    steps: (stage.steps ?? []).map((step) => {
      const plugin = step.plugin ?? ''
      const input = step.input && Object.keys(step.input).length ? step.input : undefined
      return {
        key: step.key,
        position: step.position,
        name: step.name,
        plugin,
        needs: [...(step.needs ?? [])],
        condition: step.condition ?? '',
        retries: step.retries ?? 0,
        timeoutSec: step.timeoutSec ?? 0,
        continueOnError: Boolean(step.continueOnError),
        approval: Boolean(step.approval),
        inputJson: input ? JSON.stringify(input, null, 2) : '',
        inputObj: input ? { ...input } : {},
        useJson: !hasFormSchema(plugin),
      }
    }),
  }))
  for (const key of Object.keys(inputErrors)) delete inputErrors[key]
}

watch(
  () => props.modelValue,
  (def) => {
    if (!def) return
    const signature = signatureOf(def)
    if (signature === lastSignature) return
    lastSignature = signature
    // 自己刚 emit 出去的那份定义回流时不必重建：用户正在输入。
    if (suppress) return
    toForm(def)
  },
  { immediate: true, deep: true },
)

/** 表单 → 定义。JSON 解析失败返回 null，由调用方拦截提交。 */
function collect(): PipelineDefinition | null {
  const stages: PipelineDefinition['stages'] = []
  let ok = true

  for (let si = 0; si < form.stages.length; si++) {
    const stage = form.stages[si]
    const steps: PipelineStepDef[] = []

    for (let pi = 0; pi < stage.steps.length; pi++) {
      const step = stage.steps[pi]
      const path = stepPath(si, pi)

      let input: Record<string, unknown> | undefined
      const raw = step.inputJson.trim()
      if (raw) {
        try {
          const parsed: unknown = JSON.parse(raw)
          if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
            input = parsed as Record<string, unknown>
            delete inputErrors[path]
          } else {
            inputErrors[path] = t('pipelines.inputMustBeObject')
            ok = false
          }
        } catch {
          inputErrors[path] = t('pipelines.inputInvalidJson')
          ok = false
        }
      } else {
        delete inputErrors[path]
      }

      const def: PipelineStepDef = { key: step.key.trim(), name: step.name.trim() }
      if (step.position) def.position = { ...step.position }
      if (step.plugin.trim()) def.plugin = step.plugin.trim()
      if (input) def.input = input
      if (step.needs.length) def.needs = step.needs
      if (step.condition.trim()) def.condition = step.condition.trim()
      if (step.retries > 0) def.retries = step.retries
      if (step.timeoutSec > 0) def.timeoutSec = step.timeoutSec
      if (step.continueOnError) def.continueOnError = true
      if (step.approval) def.approval = true
      steps.push(def)
    }

    stages.push({ key: stage.key.trim(), name: stage.name.trim(), steps })
  }

  if (!ok) return null

  const def: PipelineDefinition = { version: props.modelValue?.version ?? 0, stages }
  if (form.timeoutSec > 0) def.timeoutSec = form.timeoutSec
  if (form.maxParallel > 0) def.maxParallel = form.maxParallel
  // YAML 里声明的默认变量没有可视化表单，原样保留避免可视化编辑把它丢掉。
  const vars = props.modelValue?.variables
  if (vars && Object.keys(vars).length) def.variables = { ...vars }
  return def
}

function emitDefinition() {
  const def = collect()
  if (!def) return
  // 记下签名再 emit：父组件把同一份定义传回来时不会触发 toForm。
  lastSignature = signatureOf(def)
  suppress = true
  emit('update:modelValue', def)
  // 同步恢复（emit 是同步的），下一轮 watch 已经能看到新签名。
  suppress = false
}

watch(form, emitDefinition, { deep: true })

function addStage() {
  form.stages.push({
    key: `stage${form.stages.length + 1}`,
    name: t('pipelines.stageDefault', { n: form.stages.length + 1 }),
    steps: [],
  })
}

function removeStage(index: number) {
  form.stages.splice(index, 1)
}

function addStep(stageIndex: number) {
  const stage = form.stages[stageIndex]
  const plugin = props.plugins[0]?.name ?? ''
  stage.steps.push({
    key: `step${stage.steps.length + 1}`,
    name: t('pipelines.stepDefault', { n: stage.steps.length + 1 }),
    plugin,
    needs: [],
    condition: '',
    retries: 0,
    timeoutSec: 0,
    continueOnError: false,
    approval: false,
    inputJson: '',
    inputObj: {},
    useJson: !hasFormSchema(plugin),
  })
}

function addBatch(stage: StageForm, step: StepForm) {
  const input = parseInputJson(step.inputJson)
  if (!input || !step.key.trim() || !Number.isInteger(input.replicas) || Number(input.replicas) < 1 || Number(input.replicas) >= 100) {
    ElMessage.warning(t('pipelines.batchInvalid'))
    return
  }
  const keys = new Set(form.stages.flatMap(s => s.steps.map(x => x.key.trim())))
  let n = 1
  while (keys.has('batch' + n)) n++
  const key = 'batch' + n
  const batch = { ...step, key, name: step.name + ' · ' + key, approval: true, condition: '',
    continueOnError: false, retries: 0, position: undefined, needs: [...step.needs, step.key.trim()] }
  applyInput(batch, nextBatch(step.key.trim(), input, Number(input.replicas) + 1))
  for (const s of form.stages) for (const child of s.steps) {
    if (child.needs.includes(step.key.trim())) child.needs = [...child.needs, key]
  }
  stage.steps.splice(stage.steps.indexOf(step) + 1, 0, batch)
}

function removeStep(stageIndex: number, stepIndex: number) {
  form.stages[stageIndex].steps.splice(stepIndex, 1)
}

/** 切换插件后决定用表单还是 JSON：没有预置表单的插件直接回 JSON 模式。 */
function onPluginChange(step: StepForm) {
  const parsed = parseInputJson(step.inputJson)
  step.inputObj = parsed ?? {}
  step.useJson = !hasFormSchema(step.plugin)
}

/** 可视化表单改完入参后同步回 JSON 文本，collect() 仍只读 inputJson。 */
function applyInput(step: StepForm, input: Record<string, unknown>) {
  step.inputObj = input
  step.inputJson = Object.keys(input).length ? JSON.stringify(input, null, 2) : ''
}

/** 在「表单 / JSON」之间切换；JSON 写坏时拒绝切回表单并标红。 */
function toggleInputMode(step: StepForm, mode: string) {
  if (mode === 'form') {
    const parsed = parseInputJson(step.inputJson)
    if (parsed === null) {
      ElMessage.warning(t('pipelines.inputInvalidJson'))
      return
    }
    step.inputObj = parsed
    step.useJson = false
    return
  }
  step.inputJson = Object.keys(step.inputObj ?? {}).length
    ? JSON.stringify(step.inputObj, null, 2)
    : ''
  step.useJson = true
}

/** 「前置依赖」是跨阶段引用，下拉里要给出全量步骤 key。 */
const allStepKeys = computed(() => {
  const out: string[] = []
  for (const stage of form.stages) {
    for (const step of stage.steps) {
      const key = step.key.trim()
      if (key) out.push(key)
    }
  }
  return out
})

const pluginOptions = computed(() => props.plugins.map((item) => ({
  value: item.name,
  label: item.name,
  version: item.version,
  description: item.description,
})))

const totalSteps = computed(() =>
  form.stages.reduce((sum, stage) => sum + stage.steps.length, 0),
)

/** 父组件提交前先校验：定义不合法时这里返回 false，不会带着坏 JSON 提交。 */
function validate(): boolean {
  return collect() !== null
}

function current(): PipelineDefinition | null {
  return collect()
}

defineExpose({ validate, current })

// 示例定义：给新用户一个能直接点「运行」的模板，而不是面对空表单发呆。
function loadSample() {
  toForm({
    version: props.modelValue?.version ?? 0,
    stages: [
      {
        key: 'build',
        name: t('pipelines.sampleBuild'),
        steps: [{ key: 'compile', name: t('pipelines.sampleCompile'), plugin: 'echo', input: { message: 'hello' } }],
      },
      {
        key: 'release',
        name: t('pipelines.sampleRelease'),
        steps: [
          { key: 'gate', name: t('pipelines.sampleGate'), approval: true },
          { key: 'ship', name: t('pipelines.sampleShip'), plugin: 'echo', needs: ['gate'] },
        ],
      },
    ],
  })
  emitDefinition()
  ElMessage.success(t('pipelines.sampleLoaded'))
}

const source = ref('')
const nodes = computed(() => form.stages.flatMap((stage, column) =>
  stage.steps.map((step, row) => ({
    step, id: step.key.trim(), label: step.name || step.key, stage: stage.name,
    x: step.position?.x ?? 20 + column * 200,
    y: step.position?.y ?? 28 + row * 74,
  })),
))
const edges = computed(() => nodes.value.flatMap((node) => node.step.needs.flatMap((key) => {
  const parent = nodes.value.find((item) => item.id === key)
  return parent ? [{ parent, node }] : []
})))
const graphWidth = computed(() => Math.max(420, ...nodes.value.map((node) => node.x + 180)))
const graphHeight = computed(() => Math.max(118, ...nodes.value.map((node) => node.y + 66)))
let drag: { step: StepForm; x: number; y: number; left: number; top: number; moved: boolean } | undefined

function startDrag(event: PointerEvent, node: typeof nodes.value[number]) {
  drag = { step: node.step, x: event.clientX, y: event.clientY, left: node.x, top: node.y, moved: false }
  ;(event.currentTarget as HTMLElement).setPointerCapture(event.pointerId)
}
function moveNode(event: PointerEvent) {
  if (!drag) return
  const dx = event.clientX - drag.x
  const dy = event.clientY - drag.y
  if (Math.abs(dx) + Math.abs(dy) < 4 && !drag.moved) return
  drag.moved = true
  drag.step.position = { x: Math.round(Math.min(50000, Math.max(0, drag.left + dx))), y: Math.round(Math.min(50000, Math.max(0, drag.top + dy))) }
}
function connect(node: typeof nodes.value[number]) {
  if (drag?.moved) { drag = undefined; return }
  drag = undefined
  if (!source.value || source.value === node.id) {
    source.value = source.value === node.id ? '' : node.id
    return
  }
  const parent = source.value
  source.value = ''
  if (node.step.needs.includes(parent)) {
    node.step.needs = node.step.needs.filter((key) => key !== parent)
    return
  }
  const pending = [parent]
  const visited = new Set<string>()
  while (pending.length) {
    const key = pending.pop()!
    if (key === node.id) {
      ElMessage.warning('连接会形成循环依赖')
      return
    }
    if (visited.has(key)) continue
    visited.add(key)
    pending.push(...(nodes.value.find((item) => item.id === key)?.step.needs ?? []))
  }
  node.step.needs = [...node.step.needs, parent]
}
</script>

<template>
  <div class="def-editor">
    <section v-if="nodes.length" class="dag-panel" aria-label="流水线依赖图">
      <p>{{ source ? '选择下游步骤，重复选择同一条依赖可移除' : '拖动节点调整视图，选择上游和下游节点以编辑依赖' }}</p>
      <div class="dag-scroll">
        <div class="dag-canvas" :style="{ width: graphWidth + 'px', height: graphHeight + 'px' }">
          <svg :width="graphWidth" :height="graphHeight" aria-hidden="true">
            <line v-for="{ parent, node } in edges" :key="parent.id + ':' + node.id"
              :x1="parent.x + 140" :y1="parent.y + 24" :x2="node.x" :y2="node.y + 24" />
            <circle v-for="{ parent, node } in edges" :key="'end:' + parent.id + ':' + node.id"
              :cx="node.x" :cy="node.y + 24" r="4" />
          </svg>
          <button v-for="(node, index) in nodes" :key="index" type="button" class="dag-node"
            :aria-pressed="source === node.id" :style="{ left: node.x + 'px', top: node.y + 'px' }"
            @pointerdown="startDrag($event, node)" @pointermove="moveNode" @pointercancel="drag = undefined"
            @click="connect(node)">
            <small>{{ node.stage }}</small>{{ node.label }}
          </button>
        </div>
      </div>
    </section>
    <div class="def-toolbar">
      <div class="def-meta">
        <span class="tiny muted">{{ t('pipelines.timeoutLabel') }}</span>
        <el-input-number
          v-model="form.timeoutSec"
          :min="0"
          :max="86400"
          :step="60"
          size="small"
          controls-position="right"
        />
        <span class="tiny muted">{{ t('pipelines.parallelLabel') }}</span>
        <el-input-number v-model="form.maxParallel" :min="0" :max="32" size="small" controls-position="right" />
        <span class="tiny muted">{{ t('pipelines.stageCount', { stages: form.stages.length, steps: totalSteps }) }}</span>
        <span
          v-if="props.modelValue?.variables && Object.keys(props.modelValue.variables).length"
          class="tiny muted"
        >{{ t('pipelines.yamlVariablesHint', { n: Object.keys(props.modelValue.variables).length }) }}</span>
      </div>
      <el-button size="small" text type="primary" @click="loadSample">{{ t('pipelines.loadSample') }}</el-button>
    </div>

    <div v-for="(stage, si) in form.stages" :key="si" class="stage-card">
      <div class="stage-head">
        <el-input v-model="stage.key" size="small" class="mono stage-key" :placeholder="t('pipelines.stageKey')" />
        <el-input v-model="stage.name" size="small" class="stage-name" :placeholder="t('pipelines.stageName')" />
        <el-button size="small" text type="danger" @click="removeStage(si)">{{ t('pipelines.removeStage') }}</el-button>
      </div>

      <div class="step-list">
        <div v-for="(step, pi) in stage.steps" :key="pi" class="step-card">
          <div class="step-row">
            <el-input v-model="step.key" size="small" class="mono step-key" :placeholder="t('pipelines.stepKey')" />
            <el-input v-model="step.name" size="small" class="step-name" :placeholder="t('pipelines.stepName')" />
            <el-select
              v-model="step.plugin"
              size="small"
              class="step-plugin"
              clearable
              :placeholder="t('pipelines.plugin')"
              @change="onPluginChange(step)"
            >
              <el-option v-for="item in pluginOptions" :key="item.value" :label="item.label" :value="item.value">
                <span class="opt-name mono">{{ item.label }}</span>
                <span class="opt-ver">{{ item.version }}</span>
                <span class="opt-desc">{{ item.description }}</span>
              </el-option>
            </el-select>
            <el-button size="small" text type="danger" @click="removeStep(si, pi)">{{ t('common.delete') }}</el-button>
          </div>

          <div class="step-row">
            <el-select
              v-model="step.needs"
              size="small"
              class="step-needs"
              multiple
              filterable
              collapse-tags
              collapse-tags-tooltip
              clearable
              :placeholder="t('pipelines.needs')"
            >
              <el-option v-for="key in allStepKeys" :key="key" :label="key" :value="key" />
            </el-select>
            <el-input
              v-model="step.condition"
              size="small"
              class="mono step-cond"
              :placeholder="t('pipelines.conditionPlaceholder')"
            />
            <el-tooltip :content="t('pipelines.retriesHint')" placement="top">
              <el-input-number v-model="step.retries" :min="0" :max="10" size="small" controls-position="right" class="num" />
            </el-tooltip>
            <el-tooltip :content="t('pipelines.timeoutHint')" placement="top">
              <el-input-number
                v-model="step.timeoutSec"
                :min="0"
                :max="86400"
                :step="30"
                size="small"
                controls-position="right"
                class="num"
              />
            </el-tooltip>
            <el-checkbox v-model="step.continueOnError">{{ t('pipelines.continueOnError') }}</el-checkbox>
            <el-button v-if="step.plugin === 'deploy-canary'" size="small" @click="addBatch(stage, step)">{{ t('pipelines.batchAdd') }}</el-button>
            <el-checkbox v-model="step.approval">{{ t('pipelines.approvalNode') }}</el-checkbox>
          </div>

          <div v-if="hasFormSchema(step.plugin)" class="input-mode-row">
            <el-radio-group
              :model-value="step.useJson ? 'json' : 'form'"
              size="small"
              @update:model-value="(val: unknown) => toggleInputMode(step, String(val))"
            >
              <el-radio-button value="form">{{ t('pipelines.inputFormMode') }}</el-radio-button>
              <el-radio-button value="json">{{ t('pipelines.inputJsonMode') }}</el-radio-button>
            </el-radio-group>
            <span class="tiny muted">
              {{ step.useJson ? t('pipelines.inputJsonHint') : t('pipelines.inputFormTip') }}
            </span>
          </div>

          <StepInputFields
            v-if="hasFormSchema(step.plugin) && !step.useJson"
            :plugin="step.plugin"
            :model-value="step.inputObj"
            @update:model-value="(val) => applyInput(step, val)"
          />
          <el-input
            v-else
            v-model="step.inputJson"
            type="textarea"
            :rows="3"
            size="small"
            class="mono step-input"
            spellcheck="false"
            :placeholder="t('pipelines.inputPlaceholder')"
          />
          <div v-if="inputErrors[stepPath(si, pi)]" class="step-err">{{ inputErrors[stepPath(si, pi)] }}</div>
        </div>

        <el-button size="small" text type="primary" @click="addStep(si)">+ {{ t('pipelines.addStep') }}</el-button>
      </div>
    </div>

    <el-button text type="primary" @click="addStage">+ {{ t('pipelines.addStage') }}</el-button>
    <div v-if="form.stages.length === 0" class="empty">{{ t('pipelines.emptyDefinition') }}</div>
  </div>
</template>

<style scoped>
.def-editor {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.def-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
}

.def-meta {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.def-meta :deep(.el-input-number) {
  width: 118px;
}

.stage-card {
  border: 1px solid var(--line);
  border-radius: var(--radius-sm);
  padding: 10px 12px 12px;
  background: var(--surface-2);
}

.stage-head {
  display: flex;
  align-items: center;
  gap: 8px;
}

.stage-key {
  width: 170px;
  flex: none;
}

.stage-name {
  flex: 1;
  min-width: 0;
}

.step-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-top: 10px;
}

.step-card {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 8px 10px;
  border: 1px solid var(--line);
  border-radius: 8px;
  background: var(--surface);
}

.step-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.step-key {
  width: 148px;
  flex: none;
}

.step-name {
  width: 186px;
  flex: none;
}

.step-plugin {
  width: 196px;
  flex: none;
}

.step-needs {
  width: 236px;
  flex: none;
}

.step-cond {
  width: 210px;
  flex: none;
}

.num {
  width: 106px;
}

.step-input :deep(textarea) {
  font-size: 12.5px;
}

.input-mode-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.step-err {
  font-size: 12px;
  color: var(--danger);
}

.opt-name {
  margin-right: 6px;
}

.opt-ver {
  margin-right: 8px;
  font-size: 11px;
  color: var(--ink-3);
}

.opt-desc {
  font-size: 12px;
  color: var(--ink-3);
}
</style>

<style scoped>
.dag-panel { margin-bottom: 16px; color: var(--el-text-color-regular); }
.dag-scroll { overflow: auto; max-height: 480px; border: 1px solid var(--el-border-color); border-radius: 8px; }
.dag-canvas { position: relative; background: var(--el-fill-color-light); }
.dag-canvas svg { position: absolute; inset: 0; pointer-events: none; }
.dag-canvas line { stroke: var(--el-color-primary); stroke-width: 2; }
.dag-canvas circle { fill: var(--el-color-primary); }
.dag-node { position: absolute; width: 140px; height: 48px; overflow: hidden; cursor: grab; touch-action: none; border: 1px solid var(--el-border-color); border-radius: 6px; color: var(--el-text-color-primary); background: var(--el-bg-color); }
.dag-node[aria-pressed="true"] { outline: 2px solid var(--el-color-primary); }
.dag-node small { display: block; color: var(--el-text-color-secondary); }
</style>

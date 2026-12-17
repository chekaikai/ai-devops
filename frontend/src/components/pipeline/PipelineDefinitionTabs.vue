<script setup lang="ts">
/**
 * 流水线编辑器的双 Tab 外壳：可视化表单 ↔ YAML 文本。
 *
 * 两个视图共用同一份语义定义：切到 YAML 时按当前可视化定义重新渲染，
 * 切回可视化时用后端解析 YAML 并校验（插件是否存在、依赖是否成环等一次给全）。
 * 只有在 YAML Tab 里点保存时，后端才会按 YAML 原文落库并保留原始排版。
 */
import { onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ElMessage } from 'element-plus'
import { RequestError, request } from '@/lib/api'
import type { PipelineDefinition, PipelinePlugin } from '@/lib/types'
import PipelineDefinitionEditor from '@/components/pipeline/PipelineDefinitionEditor.vue'
import { toastError } from '@/lib/toast'

const props = withDefaults(defineProps<{
  definition: PipelineDefinition
  yaml: string
  plugins?: PipelinePlugin[]
}>(), { plugins: () => [] })

const emit = defineEmits<{
  'update:definition': [PipelineDefinition]
  'update:yaml': [string]
  parsed: [meta: { name: string; description: string }]
}>()

/** 新建流水线第一次切到 YAML Tab 时给一份可直接跑的骨架，避免只看到 `stages: []`。 */
const SAMPLE_YAML = `name: demo-pipeline
variables:
  ENV: test
stages:
  - name: build
    steps:
      - key: hello
        uses: echo
        with:
          message: "hello"
`

const { t } = useI18n()

const tab = ref<'visual' | 'yaml'>('visual')
const visualRef = ref<InstanceType<typeof PipelineDefinitionEditor> | null>(null)
const busy = ref(false)
const problems = ref<string[]>([])

/** YAML 草稿，与父组件的 yaml 字段双向同步。 */
const yamlText = ref(props.yaml ?? '')
/** baseline 是「当前可视化定义对应的 YAML 文本」，用于判断切换 Tab 时要不要重新转换。 */
const baseline = ref(props.yaml ?? '')
/** 上一次与 YAML 对齐的定义签名（忽略 version），用于判断可视化是否被改过。 */
const baselineDefSig = ref(signature(props.definition))

/** 比较定义语义时不看版本号：渲染/解析往返会丢失 version。 */
function signature(def: PipelineDefinition | null): string {
  if (!def) return ''
  const { version: _version, ...rest } = def
  return JSON.stringify(rest)
}

function currentDefinition(): PipelineDefinition | null {
  return visualRef.value?.current() ?? props.definition
}

function extractProblems(err: unknown): string[] {
  if (err instanceof RequestError && Array.isArray(err.details)) {
    const items = err.details.map((item) => String(item)).filter(Boolean)
    if (items.length) return items
  }
  if (err instanceof Error && err.message) return [err.message]
  return [t('pipelines.yamlInvalid')]
}

watch(yamlText, (value) => emit('update:yaml', value))

watch(() => props.yaml, (value) => {
  const next = value ?? ''
  // 父组件回流的正是自己刚 emit 的值时不用重置，避免打断输入。
  if (next === yamlText.value) return
  yamlText.value = next
  baseline.value = next
})

/** 用当前可视化定义生成 YAML。silent=true 时用于切换 Tab 的自动同步，不弹成功提示。 */
async function fromVisual(silent = false): Promise<boolean> {
  const def = visualRef.value?.current()
  if (!def) {
    if (!silent) ElMessage.warning(t('pipelines.fixDefinitionFirst'))
    return false
  }
  busy.value = true
  try {
    const res = await request<{ yaml: string }>('/api/pipelines/yaml/render', {
      method: 'POST',
      body: { definition: def },
    })
    yamlText.value = res.yaml
    baseline.value = res.yaml
    baselineDefSig.value = signature(def)
    problems.value = []
    emit('update:yaml', res.yaml)
    if (!silent) ElMessage.success(t('pipelines.yamlRendered'))
    return true
  } catch (e) {
    toastError(e, t('pipelines.yamlRenderFailed'))
    return false
  } finally {
    busy.value = false
  }
}

/** 解析并校验 YAML；成功时把结果回写给可视化编辑器。 */
async function parseYaml(showSuccess: boolean): Promise<boolean> {
  if (!yamlText.value.trim()) {
    problems.value = [t('pipelines.yamlEmpty')]
    return false
  }
  busy.value = true
  try {
    const res = await request<{ name: string; description: string; definition: PipelineDefinition }>(
      '/api/pipelines/yaml/parse',
      { method: 'POST', body: { yaml: yamlText.value } },
    )
    problems.value = []
    baseline.value = yamlText.value
    baselineDefSig.value = signature(res.definition)
    emit('update:definition', res.definition)
    emit('parsed', { name: res.name ?? '', description: res.description ?? '' })
    if (showSuccess) ElMessage.success(t('pipelines.yamlValid'))
    return true
  } catch (e) {
    problems.value = extractProblems(e)
    if (showSuccess) ElMessage.error(t('pipelines.yamlInvalid'))
    return false
  } finally {
    busy.value = false
  }
}

async function validateYaml() {
  await parseYaml(true)
}

async function toVisual() {
  if (await parseYaml(true)) tab.value = 'visual'
}

/** 自动回退时置位，避免回退本身再次触发转换逻辑。 */
let reverting = false

watch(tab, async (next) => {
  if (reverting) {
    reverting = false
    return
  }
  if (next === 'yaml') {
    const def = currentDefinition()
    // 新建空白流水线：直接给一份骨架，比渲染出空 stages 列表更友好。
    if (!yamlText.value.trim() && !(def?.stages?.length)) {
      yamlText.value = SAMPLE_YAML
      baseline.value = SAMPLE_YAML
      baselineDefSig.value = signature(def)
      problems.value = []
      emit('update:yaml', SAMPLE_YAML)
      return
    }
    // 可视化有改动或还没生成过 YAML 时，进入 YAML Tab 先对齐一次。
    if (!yamlText.value.trim() || signature(def) !== baselineDefSig.value) {
      const ok = await fromVisual(true)
      if (!ok) {
        reverting = true
        tab.value = 'visual'
      }
      return
    }
    problems.value = []
    return
  }
  // 回到可视化前，如果 YAML 被改过就先解析校验；失败则留在 YAML Tab 看错误。
  if (yamlText.value !== baseline.value) {
    const ok = await parseYaml(false)
    if (!ok) {
      reverting = true
      tab.value = 'yaml'
    }
  }
})

onMounted(() => {
  // 已有 YAML（编辑已有流水线）时基线就是父组件给的原文；
  // 新建时为空，首次切到 YAML Tab 会自动渲染。
  if (!baseline.value) {
    baselineDefSig.value = signature(props.definition)
  }
})

/** 提交前校验：YAML Tab 校验 YAML，可视化 Tab 校验表单 JSON。 */
async function validate(): Promise<boolean> {
  if (tab.value === 'yaml') return parseYaml(false)
  return visualRef.value?.validate() ?? false
}

/** 返回本次提交应携带的载荷：YAML Tab 提交原文，可视化 Tab 提交定义。 */
function payload(): { definition?: PipelineDefinition; yaml?: string } {
  if (tab.value === 'yaml') return { yaml: yamlText.value }
  const def = visualRef.value?.current()
  return def ? { definition: def } : {}
}

defineExpose({ validate, payload, tab })
</script>

<template>
  <div class="def-tabs">
    <el-tabs v-model="tab" class="def-tabs-bar">
      <el-tab-pane :label="t('pipelines.editorVisualTab')" name="visual" />
      <el-tab-pane :label="t('pipelines.editorYamlTab')" name="yaml" />
    </el-tabs>

    <div v-show="tab === 'visual'">
      <PipelineDefinitionEditor
        ref="visualRef"
        :model-value="definition"
        :plugins="plugins"
        @update:model-value="(def) => emit('update:definition', def)"
      />
    </div>

    <div v-show="tab === 'yaml'" class="yaml-pane">
      <div class="yaml-toolbar">
        <span class="tiny muted">{{ t('pipelines.yamlHint') }}</span>
        <span class="spacer" />
        <el-button size="small" :loading="busy" @click="validateYaml">{{ t('pipelines.yamlValidate') }}</el-button>
        <el-button size="small" :loading="busy" @click="fromVisual(false)">{{ t('pipelines.visualToYaml') }}</el-button>
        <el-button size="small" type="primary" :loading="busy" @click="toVisual">{{ t('pipelines.yamlToVisual') }}</el-button>
      </div>
      <el-input
        v-model="yamlText"
        type="textarea"
        :rows="18"
        class="mono yaml-area"
        spellcheck="false"
        :placeholder="t('pipelines.yamlPlaceholder')"
      />
      <div v-if="problems.length" class="yaml-problems">
        <div v-for="(item, index) in problems" :key="index" class="problem">{{ item }}</div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.def-tabs-bar {
  margin-bottom: 4px;
}

.def-tabs-bar :deep(.el-tabs__header) {
  margin-bottom: 8px;
}

.yaml-toolbar {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  margin-bottom: 8px;
}

.yaml-toolbar .spacer {
  flex: 1;
}

.yaml-area :deep(textarea) {
  font-size: 12.5px;
  line-height: 1.55;
}

.yaml-problems {
  margin-top: 8px;
  border: 1px solid var(--danger);
  border-radius: var(--radius-sm);
  padding: 8px 10px;
  background: color-mix(in srgb, var(--danger) 6%, transparent);
}

.yaml-problems .problem {
  font-size: 12px;
  color: var(--danger);
  line-height: 1.7;
}
</style>

<script setup lang="ts">
/**
 * 服务构建配置弹窗 —— 平台内 CI/CD 的构建参数（不依赖外部 Jenkins）。
 *
 * 编辑五样东西，对应后端 PATCH /api/services/{id}/build-config：
 *   repoUrl         代码仓库地址（配置后发布时自动构建镜像）
 *   defaultBranch   默认拉取分支
 *   dockerfilePath  仓库内 Dockerfile 相对路径（空 = 根目录）
 *   buildArgs       构建参数（JSON 数组，形如 ["K=V","A=B"]，或逗号分隔 K=V）
 *   gitCredential   私有仓库访问凭据（只写不回读，展示为「已配置/未配置」）
 *
 * 下半部分是「构建流水线」预览：按当前配置实时渲染这次发布会怎么跑。
 *   - 服务绑了 Jenkins      → 渲染 Jenkinsfile（真给 Jenkins 跑的那份）
 *   - 没绑 + 平台内构建开着 → 渲染平台自己的 Kaniko 构建脚本
 * 两者由后端统一判定（engine 字段），前端只负责如实展示，不自己猜。
 *
 * 语言不在这里选：这套配置对服务是长期定型的，而「用哪套语言的通用流水线」
 * 是每次发布时才决定的事，放在「新增发布」弹窗里选。
 *
 * 这些配置只在「未绑定 Jenkins 且开启平台内构建」的发布里生效；
 * 绑定了 Jenkins 的服务不受影响（渐进替换）。
 */
import { computed, reactive, ref, watch } from 'vue'
import { useQuery } from '@tanstack/vue-query'
import { ElMessage } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Service } from '@/lib/types'
import { toastError } from '@/lib/toast'

const { t } = useI18n()

const props = defineProps<{
  modelValue: boolean
  service: Service | null
}>()

const emit = defineEmits<{
  'update:modelValue': [value: boolean]
  saved: [service: Service]
}>()

const visible = computed({
  get: () => props.modelValue,
  set: (value: boolean) => emit('update:modelValue', value),
})

const saving = ref(false)

const form = reactive({
  repoUrl: '',
  defaultBranch: 'master',
  dockerfilePath: '',
  buildArgs: '',
  gitCredential: '',
  // 构建工具链的服务级覆盖：留空表示沿用「构建工具链」页面里的默认值。
  // 版本跟项目走（同一个 Java，老系统用 8、新系统用 17），所以覆盖粒度到服务。
  buildImage: '',
  buildCommands: '',
  buildBaseImage: '',
})

const { data: toolchainListData } = useQuery({
  queryKey: ['build-toolchains'],
  queryFn: () => request<{ items: { id: string; language: string; label: string; image: string; enabled: boolean }[] }>('/api/build-toolchains'),
  staleTime: 60_000,
  retry: false,
})
const buildImageOptions = computed(() => {
  const seen = new Set<string>()
  const out: { label: string; image: string }[] = []
  for (const tc of toolchainListData.value?.items ?? []) {
    if (!tc.enabled || !tc.image || seen.has(tc.image)) continue
    seen.add(tc.image)
    out.push({ label: tc.label || tc.language, image: tc.image })
  }
  return out
})

// ── 流水线预览 ─────────────────────────────────────────────
const script = ref('')
// engine 是「当前展示的脚本形态」，realEngine 是「这个服务真实由谁执行」。
// 两者会不同：没绑 Jenkins 的服务也能临时切到 Jenkinsfile，对照同一套配置的另一种形态。
const engine = ref<'jenkins' | 'platform'>('platform')
const realEngine = ref<'jenkins' | 'platform'>('platform')
const viewAsJenkins = ref(false)
const scriptLoading = ref(false)
const scriptError = ref('')
const scriptOpen = ref(false)

/**
 * 预览说明要分三态：真实绑了 Jenkins / 临时切来看 Jenkinsfile / 平台内构建。
 * 「临时切」不能沿用「该服务已绑定 Jenkins」，否则用户会以为它真的由 Jenkins 跑。
 */
const pipelineDescKey = computed(() => {
  if (engine.value !== 'jenkins') return 'serviceBuild.pipelinePlatformDesc'
  return realEngine.value === 'platform'
    ? 'serviceBuild.pipelineJenkinsPreviewDesc'
    : 'serviceBuild.pipelineJenkinsDesc'
})

/** 脚本里用到的环境：优先取服务已配置的目标环境，否则按生产渲染。 */
const previewEnv = computed(() => props.service?.targets?.[0]?.env || 'prod')

/** 预览用的版本号：只是占位，脚本里展示 tag 形态。 */
const PREVIEW_VERSION = 'v1.0.0'

/** 拉取当前配置对应的流水线脚本。纯展示接口，无副作用。 */
async function loadScript() {
  const svc = props.service
  if (!svc) return
  scriptLoading.value = true
  scriptError.value = ''
  try {
    const qs = new URLSearchParams()
    qs.set('serviceId', svc.id)
    qs.set('env', previewEnv.value)
    qs.set('version', PREVIEW_VERSION)
    // 语言不传：这里展示的是服务当前默认语言的那套通用流水线；
    // 每次发布实际用哪种语言，由发布弹窗里的选择决定。
    // 分支/Dockerfile 用表单里的即时值：用户改了配置就能立刻看到脚本变化。
    if (form.defaultBranch.trim()) qs.set('branch', form.defaultBranch.trim())
    // 工具链覆盖也带上：改完还没保存就能看到脚本里的镜像与命令变化。
    if (form.buildImage.trim()) qs.set('buildImage', form.buildImage.trim())
    if (form.buildCommands.trim()) qs.set('buildCommands', form.buildCommands.trim())
    if (form.buildBaseImage.trim()) qs.set('buildBaseImage', form.buildBaseImage.trim())
    const target = svc.k8sTarget
    if (target) {
      qs.set('targetType', 'k8s')
      if (target.namespace) qs.set('namespace', target.namespace)
      if (target.deployment) qs.set('deployment', target.deployment)
    } else if (svc.lastTargetType) {
      qs.set('targetType', svc.lastTargetType)
    }
    if (svc.artifactType) qs.set('artifactType', svc.artifactType)
    // 镜像仓库：用最近一次发布真实用过的地址，脚本里的 HARBOR_HOST / IMAGE_REPO
    // 才不会落到占位值（曾经默认成 harbor.pcxx.internal，与实际 Harbor 不符）。
    if (target?.imageRepo) qs.set('imageRepo', target.imageRepo)
    // 预览按真实执行渲染（dryRun=false），否则脚本里全是 [预演] 前缀，
    // 用户想复制去手工执行时会拿到不能用的命令。
    qs.set('dryRun', 'false')
    // 切到 Jenkinsfile 时只换渲染出口：编译容器、命令、stage 与平台内构建一致，
    // 但不会改变这个服务真实的执行方式。
    if (viewAsJenkins.value) qs.set('engine', 'jenkins')

    const res = await request<{ script: string; engine: string }>(
      `/api/releases/pipeline-script?${qs.toString()}`,
    )
    script.value = res.script
    engine.value = res.engine === 'jenkins' ? 'jenkins' : 'platform'
    // 只有没被强制覆盖的那次请求，才反映服务的真实执行形态。
    if (!viewAsJenkins.value) realEngine.value = engine.value
  } catch (err) {
    scriptError.value = err instanceof Error ? err.message : String(err)
    script.value = ''
  } finally {
    scriptLoading.value = false
  }
}

/** 切换预览形态：false = 真实执行路径，true = 同一套配置的 Jenkinsfile。 */
function switchView(asJenkins: boolean) {
  if (viewAsJenkins.value === asJenkins) return
  viewAsJenkins.value = asJenkins
  void loadScript()
}

/** el-radio-group 的 change 参数是联合类型，这里收敛成布尔再交给 switchView。 */
function onViewChange(v: string | number | boolean | undefined) {
  switchView(v === 'jenkins')
}

async function copyScript() {
  if (!script.value) return
  try {
    await navigator.clipboard.writeText(script.value)
    ElMessage.success(t('serviceBuild.scriptCopied'))
  } catch {
    ElMessage.warning(t('serviceBuild.copyFailed'))
  }
}

// 打开弹窗时从当前服务回填（凭据不回读，只显示是否已配置）。
watch(
  () => [props.modelValue, props.service] as const,
  ([open, svc]) => {
    if (!open || !svc) return
    form.repoUrl = svc.repoUrl ?? ''
    form.defaultBranch = svc.defaultBranch ?? 'master'
    form.dockerfilePath = svc.dockerfilePath ?? ''
    form.buildArgs = svc.buildArgs ?? ''
    form.gitCredential = ''
    form.buildImage = svc.buildImage ?? ''
    form.buildCommands = svc.buildCommands ?? ''
    form.buildBaseImage = svc.buildBaseImage ?? ''
    scriptOpen.value = false
    script.value = ''
    loadScript()
  },
)

async function save() {
  if (!props.service) return
  saving.value = true
  try {
    const body: Record<string, string> = {
      repoUrl: form.repoUrl.trim(),
      defaultBranch: form.defaultBranch.trim() || 'master',
      dockerfilePath: form.dockerfilePath.trim(),
      buildArgs: form.buildArgs.trim(),
      // 这三项总是提交：空串表示「清空覆盖、回到工具链默认」，
      // 否则用户删掉输入框里的内容后无法恢复默认值。
      buildImage: form.buildImage.trim(),
      buildCommands: form.buildCommands.trim(),
      buildBaseImage: form.buildBaseImage.trim(),
    }
    // 凭据留空 = 不修改；输入了才提交。
    if (form.gitCredential.trim()) body.gitCredential = form.gitCredential.trim()

    const { service } = await request<{ service: Service }>(
      `/api/services/${props.service.id}/build-config`,
      { method: 'PATCH', body },
    )
    ElMessage.success(t('serviceBuild.saved'))
    emit('saved', service)
    visible.value = false
  } catch (err) {
    toastError(err, t('serviceBuild.saveFailed'))
  } finally {
    saving.value = false
  }
}

async function clearCredential() {
  if (!props.service) return
  saving.value = true
  try {
    const { service } = await request<{ service: Service }>(
      `/api/services/${props.service.id}/build-config`,
      { method: 'PATCH', body: { gitCredential: '*' } },
    )
    ElMessage.success(t('serviceBuild.credCleared'))
    form.gitCredential = ''
    emit('saved', service)
  } catch (err) {
    toastError(err, t('serviceBuild.clearFailed'))
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" :title="t('serviceBuild.title')" :width="720" destroy-on-close>
    <div v-if="service" class="build-dialog">
      <div class="svc-head">
        <span class="svc-name">{{ service.name }}</span>
        <span class="mono tiny muted">{{ service.key }}</span>
        <span class="spacer" />
        <el-tag :type="engine === 'jenkins' ? 'warning' : 'success'" size="small" effect="plain">
          {{ engine === 'jenkins' ? t('serviceBuild.engineJenkins') : t('serviceBuild.enginePlatform') }}
        </el-tag>
      </div>

      <el-alert
        type="info"
        :closable="false"
        show-icon
        class="hint"
        :title="t('serviceBuild.hintTitle')"
        :description="t('serviceBuild.hintDesc')"
      />

      <el-form label-position="top">
        <el-form-item :label="t('serviceBuild.repoUrl')">
          <el-input
            v-model="form.repoUrl"
            :placeholder="t('serviceBuild.repoUrlPlaceholder')"
            clearable
          />
          <div class="tiny muted">{{ t('serviceBuild.repoUrlHint') }}</div>
        </el-form-item>

        <div class="row2">
          <el-form-item :label="t('serviceBuild.defaultBranch')">
            <el-input
              v-model="form.defaultBranch"
              :placeholder="t('serviceBuild.defaultBranchPlaceholder')"
              clearable
            />
          </el-form-item>

          <el-form-item :label="t('serviceBuild.dockerfilePath')">
            <el-input
              v-model="form.dockerfilePath"
              :placeholder="t('serviceBuild.dockerfilePlaceholder')"
              clearable
            />
          </el-form-item>
        </div>
        <div class="tiny muted row-hint">{{ t('serviceBuild.branchDockerfileHint') }}</div>

        <el-form-item :label="t('serviceBuild.buildArgs')">
          <el-input
            v-model="form.buildArgs"
            type="textarea"
            :rows="3"
            :placeholder="t('serviceBuild.buildArgsPlaceholder')"
          />
          <div class="tiny muted">{{ t('serviceBuild.buildArgsHint') }}</div>
        </el-form-item>

        <el-form-item :label="t('serviceBuild.buildImage')">
          <el-select
            v-model="form.buildImage"
            filterable
            allow-create
            default-first-option
            clearable
            style="width: 100%"
            :placeholder="t('serviceBuild.buildImagePlaceholder')"
          >
            <el-option
              v-for="opt in buildImageOptions"
              :key="opt.image"
              :label="`${opt.label} — ${opt.image}`"
              :value="opt.image"
            />
          </el-select>
          <div class="tiny muted">{{ t('serviceBuild.buildImageHint') }}</div>
        </el-form-item>

        <el-form-item :label="t('serviceBuild.buildCommands')">
          <el-input
            v-model="form.buildCommands"
            type="textarea"
            :rows="4"
            :placeholder="t('serviceBuild.buildCommandsPlaceholder')"
          />
          <div class="tiny muted">{{ t('serviceBuild.buildCommandsHint') }}</div>
        </el-form-item>

        <el-form-item :label="t('serviceBuild.buildBaseImage')">
          <el-input
            v-model="form.buildBaseImage"
            :placeholder="t('serviceBuild.buildBaseImagePlaceholder')"
            clearable
          />
          <div class="tiny muted">{{ t('serviceBuild.buildBaseImageHint') }}</div>
        </el-form-item>

        <el-form-item :label="service.hasGitCred ? t('serviceBuild.gitCredConfigured') : t('serviceBuild.gitCredNotConfigured')">
          <el-input
            v-model="form.gitCredential"
            type="password"
            show-password
            :placeholder="t('serviceBuild.gitCredPlaceholder')"
          />
          <div class="tiny muted">
            {{ t('serviceBuild.gitCredHint') }}
          </div>
        </el-form-item>
      </el-form>

      <!-- 构建流水线：未绑 Jenkins 时是平台自己的 Kaniko 脚本，
           绑了就是真正会被执行的 Jenkinsfile。 -->
      <div class="pipeline">
        <div class="pipeline-head" @click="scriptOpen = !scriptOpen">
          <el-icon class="caret" :class="{ open: scriptOpen }"><ArrowRight /></el-icon>
          <span class="pipeline-title">
            {{ engine === 'jenkins' ? t('serviceBuild.pipelineJenkins') : t('serviceBuild.pipelinePlatform') }}
          </span>
          <span class="spacer" />
          <el-button link type="primary" size="small" @click.stop="loadScript">
            {{ t('serviceBuild.refresh') }}
          </el-button>
          <el-button link type="primary" size="small" @click.stop="copyScript">
            {{ t('serviceBuild.copy') }}
          </el-button>
        </div>
        <div v-if="scriptOpen" class="pipeline-body" v-loading="scriptLoading">
          <!-- 真实执行是平台内构建时，允许临时切到 Jenkinsfile 对照同一套配置的另一种形态。
               这个开关只影响预览，不改服务的执行方式，所以放在说明上方而不是标题栏。 -->
          <div v-if="realEngine === 'platform'" class="engine-switch">
            <el-radio-group
              :model-value="viewAsJenkins ? 'jenkins' : 'platform'"
              size="small"
              @change="onViewChange"
            >
              <el-radio-button label="platform">{{ t('serviceBuild.viewPlatform') }}</el-radio-button>
              <el-radio-button label="jenkins">{{ t('serviceBuild.viewJenkins') }}</el-radio-button>
            </el-radio-group>
          </div>
          <div class="tiny muted pipeline-desc">
            {{ t(pipelineDescKey) }}
          </div>
          <el-alert
            v-if="scriptError"
            type="error"
            :closable="false"
            :title="scriptError"
            class="pipeline-err"
          />
          <pre v-else class="script-box mono">{{ script || t('serviceBuild.scriptEmpty') }}</pre>
          <div class="tiny muted">
            {{ t('serviceBuild.scriptHint', { version: PREVIEW_VERSION, env: previewEnv }) }}
          </div>
        </div>
      </div>
    </div>

    <template #footer>
      <div class="foot">
        <el-button v-if="service?.hasGitCred" text type="danger" :loading="saving" @click="clearCredential">
          {{ t('serviceBuild.clearCredential') }}
        </el-button>
        <span class="spacer" />
        <el-button @click="visible = false">{{ t('serviceBuild.cancel') }}</el-button>
        <el-button type="primary" :loading="saving" @click="save">{{ t('serviceBuild.save') }}</el-button>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
.build-dialog {
  display: grid;
  gap: 16px;
}

.svc-head {
  display: flex;
  align-items: center;
  gap: 10px;
}

.svc-name {
  font-size: 15px;
  font-weight: 650;
}

.hint {
  --el-alert-bg-color: var(--el-color-primary-light-9);
}

.row2 {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px;
}

.row-hint {
  margin: -12px 0 12px;
}

.tiny {
  font-size: 12px;
}

.muted {
  color: var(--ink-3);
}

.mono {
  font-family: var(--mono, ui-monospace, monospace);
}

/* ── 流水线预览 ── */
.pipeline {
  border: 1px solid var(--line-1, var(--el-border-color));
  border-radius: 8px;
  overflow: hidden;
}

.pipeline-head {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  cursor: pointer;
  background: var(--el-fill-color-lighter);
}

.pipeline-title {
  font-size: 13px;
  font-weight: 600;
}

.caret {
  transition: transform 0.15s ease;
}

.caret.open {
  transform: rotate(90deg);
}

.pipeline-body {
  display: grid;
  gap: 8px;
  padding: 12px;
}

.pipeline-desc {
  line-height: 1.6;
}

/* 预览形态切换：不抢标题栏，紧贴脚本上方 */
.engine-switch {
  display: flex;
  align-items: center;
  gap: 8px;
}

.pipeline-err {
  margin: 0;
}

.script-box {
  margin: 0;
  /* Pod agent 版的 Jenkinsfile 有 260+ 行，窗口给高一点，少滚几次。 */
  max-height: 420px;
  overflow: auto;
  padding: 12px;
  border-radius: 6px;
  font-size: 12px;
  line-height: 1.55;
  white-space: pre;
  background: var(--el-fill-color-dark);
  color: var(--ink-2, inherit);
}

.foot {
  display: flex;
  align-items: center;
  width: 100%;
}

.spacer {
  flex: 1;
}
</style>

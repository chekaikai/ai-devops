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
 * 这些配置只在「未绑定 Jenkins 且开启平台内构建」的发布里生效；
 * 绑定了 Jenkins 的服务不受影响（渐进替换）。
 */
import { computed, reactive, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { Service } from '@/lib/types'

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
})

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
    ElMessage.error(err instanceof Error ? err.message : t('serviceBuild.saveFailed'))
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
    ElMessage.error(err instanceof Error ? err.message : t('serviceBuild.clearFailed'))
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <el-dialog v-model="visible" :title="t('serviceBuild.title')" :width="600" destroy-on-close>
    <div v-if="service" class="build-dialog">
      <div class="svc-head">
        <span class="svc-name">{{ service.name }}</span>
        <span class="mono tiny muted">{{ service.key }}</span>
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

        <el-form-item :label="t('serviceBuild.defaultBranch')">
          <el-input
            v-model="form.defaultBranch"
            :placeholder="t('serviceBuild.defaultBranchPlaceholder')"
            clearable
          />
          <div class="tiny muted">{{ t('serviceBuild.defaultBranchHint') }}</div>
        </el-form-item>

        <el-form-item :label="t('serviceBuild.dockerfilePath')">
          <el-input
            v-model="form.dockerfilePath"
            :placeholder="t('serviceBuild.dockerfilePlaceholder')"
            clearable
          />
          <div class="tiny muted">{{ t('serviceBuild.dockerfileHint') }}</div>
        </el-form-item>

        <el-form-item :label="t('serviceBuild.buildArgs')">
          <el-input
            v-model="form.buildArgs"
            type="textarea"
            :rows="3"
            :placeholder="t('serviceBuild.buildArgsPlaceholder')"
          />
          <div class="tiny muted">{{ t('serviceBuild.buildArgsHint') }}</div>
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
  align-items: baseline;
  gap: 10px;
}

.svc-name {
  font-size: 15px;
  font-weight: 650;
}

.hint {
  --el-alert-bg-color: var(--el-color-primary-light-9);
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

.foot {
  display: flex;
  align-items: center;
  width: 100%;
}

.spacer {
  flex: 1;
}
</style>

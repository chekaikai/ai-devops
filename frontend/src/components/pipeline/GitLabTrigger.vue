<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import { toastError } from '@/lib/toast'
import { ElMessage } from 'element-plus'

const props = defineProps<{ id: string }>()
const { t } = useI18n()
type Settings = { enabled: boolean; project: string; ref: string; token?: string }
const config = ref<Settings>()
const rotate = ref(false)
const busy = ref(false)
const url = computed(() => window.location.origin + '/api/v1/webhooks/gitlab/' + props.id)
watch(() => props.id, () => { config.value = undefined; rotate.value = false })
async function load(save = false) {
  const id = props.id
  const current = config.value
  if (busy.value) return
  busy.value = true
  try {
    const result = await request<Settings>(`/api/pipelines/${id}/gitlab`, save && current ? {
      method: 'PUT', body: { enabled: current.enabled, project: current.project, ref: current.ref, rotate: rotate.value },
    } : {})
    if (id !== props.id) return
    config.value = result
    rotate.value = false
    if (save) ElMessage.success(t('common.success'))
  } catch (e) { toastError(e, t('common.requestFailed')) }
  finally { busy.value = false }
}
</script>
<template>
  <el-button :loading="busy" @click="load()">GitLab Webhook</el-button>
  <el-dialog v-if="config" :model-value="true" title="GitLab Webhook" width="min(540px, 94vw)" append-to-body
    @close="config = undefined; rotate = false">
    <el-form label-position="top" @submit.prevent="load(true)">
      <el-form-item label="URL"><el-input :model-value="url" readonly /></el-form-item>
      <el-form-item label="GitLab Project ID"><el-input v-model="config.project" inputmode="numeric" /></el-form-item>
      <el-form-item :label="t('pipelines.hookFilter')"><el-input v-model="config.ref" placeholder="main" /></el-form-item>
      <el-switch v-model="config.enabled" :active-text="t('pipelines.enable')" />
      <el-checkbox v-model="rotate" style="margin-left:24px">{{ t('pipelines.hookRotate') }}</el-checkbox>
      <template v-if="config.token">
        <el-alert :closable="false" type="warning" :title="t('pipelines.hookOnce')" />
        <el-input :model-value="config.token" type="password" show-password readonly autocomplete="off" />
      </template>
      <div style="margin-top:18px;text-align:right">
        <el-button native-type="submit" type="primary" :loading="busy" :disabled="!/^\d+$/.test(config.project)">{{ t('common.save') }}</el-button>
      </div>
    </el-form>
  </el-dialog>
</template>

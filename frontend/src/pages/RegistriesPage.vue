<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useI18n } from 'vue-i18n'
import { request } from '@/lib/api'
import type { ImageRegistry, RegistryImage, RegistryTag } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'
import { formatDateTime } from '@/lib/format'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const auth = useAuthStore()
const router = useRouter()
const queryClient = useQueryClient()

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['registries'],
  queryFn: () => request<{ items: ImageRegistry[] }>('/api/registries'),
})
const items = computed(() => data.value?.items ?? [])

// ── 新增 / 编辑 ─────────────────────────────────────────────

const dialogVisible = ref(false)
const editing = ref<ImageRegistry | null>(null)
const saving = ref(false)
const form = reactive({
  name: '', kind: 'docker' as 'docker' | 'harbor', url: '', imageHost: '',
  username: '', password: '', project: '', insecureTls: false, enabled: true,
})

function openCreate() {
  editing.value = null
  Object.assign(form, {
    name: '', kind: 'docker', url: '', imageHost: '', username: '', password: '',
    project: '', insecureTls: false, enabled: true,
  })
  dialogVisible.value = true
}

async function openEdit(row: ImageRegistry) {
  editing.value = row
  Object.assign(form, {
    name: row.name, kind: row.kind, url: row.url, imageHost: row.imageHost ?? '',
    username: row.username, password: '', project: row.project,
    insecureTls: row.insecureTls, enabled: row.enabled,
  })
  dialogVisible.value = true
  // 编辑时把已保存的口令取回来填上，便于核对当前配的是哪个账号/Token。
  // 接口仅管理员可用，且每次查看都落审计。
  try {
    const res = await request<{ secret: string }>(`/api/registries/${row.id}/secret`)
    if (editing.value?.id === row.id) form.password = res.secret ?? ''
  } catch {
    // 无权限或本来就没配凭据：保持空，不影响其它字段编辑
  }
}

async function submit() {
  if (!form.name.trim() || !form.url.trim()) {
    ElMessage.warning(t('registries.nameUrlRequired'))
    return
  }
  if (!/^https?:\/\//i.test(form.url.trim()) && !/^[\w.-]+(:\d+)?(\/|$)/.test(form.url.trim())) {
    ElMessage.warning(t('registries.urlFormatInvalid'))
    return
  }
  saving.value = true
  try {
    const payload = {
      name: form.name.trim(), kind: form.kind, url: form.url.trim(),
      imageHost: form.imageHost.trim(),
      username: form.username.trim(), password: form.password,
      project: form.project.trim(), insecureTls: form.insecureTls, enabled: form.enabled,
    }
    if (editing.value) {
      await request(`/api/registries/${editing.value.id}`, { method: 'PATCH', body: payload })
      ElMessage.success(t('registries.updated'))
    } else {
      await request('/api/registries', { method: 'POST', body: payload })
      ElMessage.success(t('registries.added'))
    }
    dialogVisible.value = false
    await queryClient.invalidateQueries({ queryKey: ['registries'] })
    await queryClient.invalidateQueries({ queryKey: ['registry-options'] })
  } catch (e) {
    toastError(e, t('registries.saveFailed'))
  } finally {
    saving.value = false
  }
}

async function testConnection(row: ImageRegistry) {
  try {
    const { result } = await request<{ result: { ok: boolean; message: string; version: string; latencyMs: number } }>(
      `/api/registries/${row.id}/test`, { method: 'POST' },
    )
    if (result.ok) ElMessage.success(`${result.message}（${result.latencyMs}ms）`)
    else ElMessage.warning(t('registries.connectFailed', { msg: result.message }))
    void refetch()
  } catch (e) {
    toastError(e, t('registries.testFailed'))
  }
}

async function makeDefault(row: ImageRegistry) {
  try {
    await request(`/api/registries/${row.id}/default`, { method: 'POST' })
    ElMessage.success(t('registries.setDefaultDone', { name: row.name }))
    await queryClient.invalidateQueries({ queryKey: ['registries'] })
    await queryClient.invalidateQueries({ queryKey: ['registry-options'] })
  } catch (e) {
    toastError(e, t('registries.setDefaultFailed'))
  }
}

async function remove(row: ImageRegistry) {
  try {
    await ElMessageBox.confirm(
      t('registries.deleteConfirm', { name: row.name }),
      t('registries.deleteTitle'),
      { type: 'warning', confirmButtonText: t('common.delete'), cancelButtonText: t('common.cancel') },
    )
  } catch {
    return
  }
  try {
    await request(`/api/registries/${row.id}`, { method: 'DELETE' })
    ElMessage.success(t('registries.deleted'))
    await queryClient.invalidateQueries({ queryKey: ['registries'] })
    await queryClient.invalidateQueries({ queryKey: ['registry-options'] })
  } catch (e) {
    toastError(e, t('registries.deleteFailed'))
  }
}

// ── 镜像 / tag 浏览 ────────────────────────────────────────

const browseVisible = ref(false)
const browseRegistry = ref<ImageRegistry | null>(null)
const imageKeyword = ref('')
const selectedImage = ref('')

const registryId = computed(() => browseRegistry.value?.id ?? '')

const { data: imageData, isFetching: imagesLoading, refetch: refetchImages } = useQuery({
  queryKey: ['registry-images', registryId],
  queryFn: () => request<{ items: RegistryImage[] }>(`/api/registries/${registryId.value}/images`),
  enabled: computed(() => browseVisible.value && Boolean(registryId.value)),
  retry: false,
})

const { data: tagData, isFetching: tagsLoading } = useQuery({
  queryKey: ['registry-tags', registryId, selectedImage],
  queryFn: () => request<{ items: RegistryTag[] }>(
    `/api/registries/${registryId.value}/tags?repo=${encodeURIComponent(selectedImage.value)}`,
  ),
  enabled: computed(() => browseVisible.value && Boolean(registryId.value && selectedImage.value)),
  retry: false,
})

const filteredImages = computed(() => {
  const keyword = imageKeyword.value.trim().toLowerCase()
  const list = imageData.value?.items ?? []
  return keyword ? list.filter((i) => i.name.toLowerCase().includes(keyword)) : list
})

watch(browseVisible, (open) => {
  if (!open) selectedImage.value = ''
})

function openBrowse(row: ImageRegistry) {
  browseRegistry.value = row
  imageKeyword.value = ''
  selectedImage.value = ''
  browseVisible.value = true
}

function hostOf(url: string) {
  try {
    return new URL(url).host
  } catch {
    return url.replace(/^https?:\/\//i, '').split('/')[0]
  }
}

/** 从镜像仓库直接带参数打开发布表单，省掉手抄镜像地址与版本号。 */
function publishWithTag(tag: RegistryTag) {
  const registry = browseRegistry.value
  if (!registry || !selectedImage.value) return
  const imageRepo = `${hostOf(registry.url)}/${selectedImage.value}`
  const query: Record<string, string> = {
    create: '1', imageRepo, registryId: registry.id,
  }
  if (/^v?\d+\.\d+\.\d+([-+][\w.]+)?$/.test(tag.name)) {
    query.version = tag.name
  } else {
    ElMessage.info(t('registries.notSemver', { name: tag.name }))
  }
  browseVisible.value = false
  void router.push({ path: '/releases', query })
}

function statusType(status: string) {
  if (status === 'ok') return 'success'
  if (status === 'failed') return 'danger'
  return 'info'
}

function fmt(value: string | null) {
  if (!value) return '—'
  return formatDateTime(value)
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">{{ t('registries.title') }}</h1>
        <p class="page-desc">{{ t('registries.desc') }}</p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate">
          <el-icon><Plus /></el-icon>
          <span>{{ t('registries.addRegistry') }}</span>
        </el-button>
      </div>
    </div>

    <el-alert
      type="info"
      :closable="false"
      show-icon
      class="tip"
      :title="t('registries.credTipTitle')"
      :description="t('registries.credTipDesc')"
    />

    <div class="panel" v-loading="isLoading">
      <el-table :data="items" row-key="id">
        <el-table-column :label="t('registries.colRegistry')" min-width="190">
          <template #default="{ row }">
            <div class="cell-main">
              {{ row.name }}
              <el-tag v-if="row.isDefault" size="small" type="success" effect="light" class="ml">{{ t('registries.default') }}</el-tag>
            </div>
            <div class="cell-sub mono">{{ row.url }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('registries.colType')" width="130">
          <template #default="{ row }">
            <el-tag size="small" effect="plain">{{ row.kind === 'harbor' ? 'Harbor' : 'Registry V2' }}</el-tag>
          </template>
        </el-table-column>

        <el-table-column :label="t('registries.colPrefix')" min-width="180">
          <template #default="{ row }"><span class="mono tiny">{{ row.imagePrefix }}</span></template>
        </el-table-column>

        <el-table-column :label="t('registries.colCredential')" width="100">
          <template #default="{ row }">
            <el-tag size="small" :type="row.hasCredential ? 'success' : 'info'" effect="plain">
              {{ row.hasCredential ? t('registries.configured') : t('registries.anonymous') }}
            </el-tag>
          </template>
        </el-table-column>

        <el-table-column :label="t('registries.colStatus')" width="150">
          <template #default="{ row }">
            <el-tag size="small" :type="statusType(row.lastStatus)" effect="light">
              {{ row.lastStatus === 'ok' ? t('registries.ok') : row.lastStatus === 'failed' ? t('registries.failed') : t('registries.untested') }}
            </el-tag>
            <div class="cell-sub">{{ fmt(row.lastCheckedAt) }}</div>
          </template>
        </el-table-column>

        <el-table-column :label="t('registries.colActions')" width="300" fixed="right">
          <template #default="{ row }">
            <el-button size="small" text type="primary" @click="openBrowse(row)">{{ t('registries.browse') }}</el-button>
            <el-button size="small" text type="primary" @click="testConnection(row)">{{ t('registries.test') }}</el-button>
            <template v-if="auth.canWrite">
              <el-button v-if="!row.isDefault" size="small" text @click="makeDefault(row)">{{ t('registries.setDefault') }}</el-button>
              <el-button size="small" text @click="openEdit(row)">{{ t('registries.edit') }}</el-button>
              <el-button size="small" text type="danger" @click="remove(row)">{{ t('registries.delete') }}</el-button>
            </template>
          </template>
        </el-table-column>

        <template #empty><div class="empty">{{ t('registries.empty') }}</div></template>
      </el-table>
      <div v-if="items.some((i) => i.lastError)" class="error-line">
        <span v-for="i in items.filter((x) => x.lastError)" :key="i.id" class="tiny">
          {{ i.name }}：{{ i.lastError }}
        </span>
      </div>
    </div>

    <!-- 新增 / 编辑 -->
    <el-dialog
      v-model="dialogVisible"
      :title="editing ? t('registries.editRegistry') : t('registries.addRegistryTitle')"
      width="560px"
      destroy-on-close
    >
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item :label="t('registries.name')">
            <el-input v-model="form.name" :placeholder="t('registries.namePlaceholder')" />
          </el-form-item>
          <el-form-item :label="t('registries.type')">
            <el-select v-model="form.kind" style="width: 100%">
              <el-option label="Docker Registry V2" value="docker" />
              <el-option label="Harbor" value="harbor" />
            </el-select>
          </el-form-item>
        </div>
        <el-form-item :label="t('registries.address')">
          <el-input v-model="form.url" placeholder="https://harbor.example.com 或 10.0.0.8:5000" class="mono" />
          <div class="hint">{{ t('registries.addressHint') }}</div>
        </el-form-item>
        <el-form-item :label="t('registries.imageHost')">
          <el-input v-model="form.imageHost" :placeholder="t('registries.imageHostPlaceholder')" class="mono" />
          <div class="hint">{{ t('registries.imageHostHint') }}</div>
        </el-form-item>
        <div class="form-grid">
          <el-form-item :label="t('registries.username')">
            <el-input v-model="form.username" autocomplete="off" :placeholder="t('registries.usernamePlaceholder')" />
          </el-form-item>
          <el-form-item :label="t('registries.password')">
            <el-input
              v-model="form.password"
              type="password"
              show-password
              autocomplete="new-password"
              :placeholder="editing ? t('registries.leaveEmpty') : t('registries.usernamePlaceholder')"
            />
          </el-form-item>
        </div>
        <el-form-item :label="t('registries.project')">
          <el-input v-model="form.project" :placeholder="t('registries.projectPlaceholder')" />
          <div class="hint">{{ t('registries.projectHint') }}</div>
        </el-form-item>
        <div class="switch-row">
          <el-switch v-model="form.insecureTls" :active-text="t('registries.skipTls')" />
          <el-switch v-model="form.enabled" :active-text="t('registries.enable')" />
        </div>
        <el-alert
          v-if="form.insecureTls"
          type="warning"
          :closable="false"
          show-icon
          class="mt"
          :title="t('registries.tlsOffTitle')"
          :description="t('registries.tlsOffDesc')"
        />
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">{{ t('registries.cancel') }}</el-button>
        <el-button type="primary" :loading="saving" @click="submit">{{ t('registries.save') }}</el-button>
      </template>
    </el-dialog>

    <!-- 镜像与 tag 浏览 -->
    <el-drawer v-model="browseVisible" :title="t('registries.browseTitle', { name: browseRegistry?.name ?? '' })" size="760px">
      <div class="browse-layout">
        <div class="browse-col">
          <div class="browse-head">
            <span>{{ t('registries.images') }}</span>
            <el-button size="small" text :loading="imagesLoading" @click="refetchImages()">
              <el-icon><Refresh /></el-icon>
            </el-button>
          </div>
          <el-input v-model="imageKeyword" :placeholder="t('registries.searchImage')" clearable size="small" class="mb" />
          <div v-loading="imagesLoading" class="browse-list">
            <div
              v-for="img in filteredImages"
              :key="img.name"
              class="browse-item"
              :class="{ active: selectedImage === img.name }"
              @click="selectedImage = img.name"
            >
              <div class="mono browse-name">{{ img.name }}</div>
              <div class="tiny muted">{{ img.artifactCount ? t('registries.artifacts', { n: img.artifactCount }) : '—' }} · {{ fmt(img.updatedAt) }}</div>
            </div>
            <div v-if="!imagesLoading && !filteredImages.length" class="empty">{{ t('registries.noImages') }}</div>
          </div>
        </div>

        <div class="browse-col">
          <div class="browse-head">
            <span>{{ t('registries.tags') }}{{ selectedImage ? ` · ${selectedImage}` : '' }}</span>
          </div>
          <div v-loading="tagsLoading" class="browse-list">
            <div v-for="tag in tagData?.items ?? []" :key="tag.name" class="browse-item tag-item">
              <div>
                <div class="mono browse-name">{{ tag.name }}</div>
                <div class="tiny muted">{{ tag.digest || '—' }} · {{ fmt(tag.pushedAt) }}</div>
              </div>
              <el-button v-if="auth.canWrite" size="small" type="primary" plain @click="publishWithTag(tag)">
                {{ t('registries.publishWithTag') }}
              </el-button>
            </div>
            <div v-if="!selectedImage" class="empty">{{ t('registries.selectImageFirst') }}</div>
            <div v-else-if="!tagsLoading && !(tagData?.items ?? []).length" class="empty">{{ t('registries.noTags') }}</div>
          </div>
        </div>
      </div>
    </el-drawer>
  </div>
</template>

<style scoped>
.tip { margin-bottom: 14px; }
.ml { margin-left: 6px; }
.mt { margin-top: 12px; }
.mb { margin-bottom: 12px; }
.cell-main { font-weight: 550; }
.cell-sub { color: var(--ink-3); font-size: 12px; }
.form-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 14px; }
.hint { font-size: 12px; color: var(--el-text-color-secondary); line-height: 1.5; margin-top: 4px; }
.switch-row { display: flex; gap: 26px; align-items: center; margin: 4px 0 8px; }
.error-line { display: grid; gap: 4px; padding: 10px 16px; color: var(--el-color-danger); border-top: 1px solid var(--line); }
.browse-layout { display: grid; grid-template-columns: 1fr 1fr; gap: 16px; height: calc(100vh - 190px); }
.browse-col { display: flex; flex-direction: column; min-width: 0; }
.browse-head { display: flex; align-items: center; justify-content: space-between; font-size: 13px; font-weight: 600; margin-bottom: 8px; }
.browse-list { flex: 1; overflow-y: auto; border: 1px solid var(--line); border-radius: 8px; }
.browse-item { padding: 10px 12px; border-bottom: 1px solid var(--line); cursor: pointer; }
.browse-item:hover { background: #f5f7fb; }
.browse-item.active { background: var(--brand-soft, #eaf1ff); }
.browse-name { font-size: 12.5px; word-break: break-all; }
.tag-item { display: flex; align-items: center; justify-content: space-between; gap: 10px; cursor: default; }
.empty { padding: 26px 12px; text-align: center; color: var(--ink-3); font-size: 13px; }
</style>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage, ElMessageBox } from 'element-plus'
import { request } from '@/lib/api'
import type { ImageRegistry, RegistryImage, RegistryTag } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'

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
  name: '', kind: 'docker' as 'docker' | 'harbor', url: '',
  username: '', password: '', project: '', insecureTls: false, enabled: true,
})

function openCreate() {
  editing.value = null
  Object.assign(form, {
    name: '', kind: 'docker', url: '', username: '', password: '',
    project: '', insecureTls: false, enabled: true,
  })
  dialogVisible.value = true
}

function openEdit(row: ImageRegistry) {
  editing.value = row
  Object.assign(form, {
    name: row.name, kind: row.kind, url: row.url,
    username: row.username, password: '', project: row.project,
    insecureTls: row.insecureTls, enabled: row.enabled,
  })
  dialogVisible.value = true
}

async function submit() {
  if (!form.name.trim() || !form.url.trim()) {
    ElMessage.warning('请填写仓库名称与地址')
    return
  }
  if (!/^https?:\/\//i.test(form.url.trim()) && !/^[\w.-]+(:\d+)?(\/|$)/.test(form.url.trim())) {
    ElMessage.warning('仓库地址请填 https://host 或 host:5000')
    return
  }
  saving.value = true
  try {
    const payload = {
      name: form.name.trim(), kind: form.kind, url: form.url.trim(),
      username: form.username.trim(), password: form.password,
      project: form.project.trim(), insecureTls: form.insecureTls, enabled: form.enabled,
    }
    if (editing.value) {
      await request(`/api/registries/${editing.value.id}`, { method: 'PATCH', body: payload })
      ElMessage.success('镜像仓库已更新')
    } else {
      await request('/api/registries', { method: 'POST', body: payload })
      ElMessage.success('镜像仓库已添加，建议先测试连接')
    }
    dialogVisible.value = false
    await queryClient.invalidateQueries({ queryKey: ['registries'] })
    await queryClient.invalidateQueries({ queryKey: ['registry-options'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '保存失败')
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
    else ElMessage.warning(`连接失败：${result.message}`)
    void refetch()
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '测试失败')
  }
}

async function makeDefault(row: ImageRegistry) {
  try {
    await request(`/api/registries/${row.id}/default`, { method: 'POST' })
    ElMessage.success(`已将「${row.name}」设为默认镜像来源`)
    await queryClient.invalidateQueries({ queryKey: ['registries'] })
    await queryClient.invalidateQueries({ queryKey: ['registry-options'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '设置失败')
  }
}

async function remove(row: ImageRegistry) {
  try {
    await ElMessageBox.confirm(
      `删除后发布表单将不再能选用「${row.name}」，已发布的历史记录不受影响。`,
      '确认删除镜像仓库',
      { type: 'warning', confirmButtonText: '删除', cancelButtonText: '取消' },
    )
  } catch {
    return
  }
  try {
    await request(`/api/registries/${row.id}`, { method: 'DELETE' })
    ElMessage.success('已删除')
    await queryClient.invalidateQueries({ queryKey: ['registries'] })
    await queryClient.invalidateQueries({ queryKey: ['registry-options'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '删除失败')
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
    ElMessage.info(`「${tag.name}」不是语义化版本，已打开发布表单，请手动填写版本号`)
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
  return new Date(value).toLocaleString('zh-CN', { hour12: false })
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">镜像仓库</h1>
        <p class="page-desc">纳管 Docker Registry V2 / Harbor，浏览镜像与 tag；发布时可直接选用已有制品，跳过重复构建</p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate">
          <el-icon><Plus /></el-icon>
          <span>添加仓库</span>
        </el-button>
      </div>
    </div>

    <el-alert
      type="info"
      :closable="false"
      show-icon
      class="tip"
      title="凭据加密保存，接口只返回「是否已配置」"
      description="标记为「演示」的仓库不连接外部系统，镜像与 tag 均为示例数据；录入真实仓库后会自动成为默认来源。"
    />

    <div class="panel" v-loading="isLoading">
      <el-table :data="items" row-key="id">
        <el-table-column label="仓库" min-width="190">
          <template #default="{ row }">
            <div class="cell-main">
              {{ row.name }}
              <el-tag v-if="row.demo" size="small" type="info" effect="plain" class="ml">演示</el-tag>
              <el-tag v-if="row.isDefault" size="small" type="success" effect="light" class="ml">默认</el-tag>
            </div>
            <div class="cell-sub mono">{{ row.url }}</div>
          </template>
        </el-table-column>

        <el-table-column label="类型" width="130">
          <template #default="{ row }">
            <el-tag size="small" effect="plain">{{ row.kind === 'harbor' ? 'Harbor' : 'Registry V2' }}</el-tag>
          </template>
        </el-table-column>

        <el-table-column label="项目 / 镜像前缀" min-width="180">
          <template #default="{ row }"><span class="mono tiny">{{ row.imagePrefix }}</span></template>
        </el-table-column>

        <el-table-column label="凭据" width="100">
          <template #default="{ row }">
            <el-tag size="small" :type="row.hasCredential ? 'success' : 'info'" effect="plain">
              {{ row.hasCredential ? '已配置' : '匿名' }}
            </el-tag>
          </template>
        </el-table-column>

        <el-table-column label="连接状态" width="150">
          <template #default="{ row }">
            <el-tag size="small" :type="statusType(row.lastStatus)" effect="light">
              {{ row.lastStatus === 'ok' ? '连接正常' : row.lastStatus === 'failed' ? '连接失败' : '未测试' }}
            </el-tag>
            <div class="cell-sub">{{ fmt(row.lastCheckedAt) }}</div>
          </template>
        </el-table-column>

        <el-table-column label="操作" width="300" fixed="right">
          <template #default="{ row }">
            <el-button size="small" text type="primary" @click="openBrowse(row)">浏览镜像</el-button>
            <el-button size="small" text type="primary" @click="testConnection(row)">测试连接</el-button>
            <template v-if="auth.canWrite">
              <el-button v-if="!row.isDefault" size="small" text @click="makeDefault(row)">设为默认</el-button>
              <el-button size="small" text @click="openEdit(row)">编辑</el-button>
              <el-button size="small" text type="danger" @click="remove(row)">删除</el-button>
            </template>
          </template>
        </el-table-column>

        <template #empty><div class="empty">还没有镜像仓库，点击右上角添加</div></template>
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
      :title="editing ? '编辑镜像仓库' : '添加镜像仓库'"
      width="560px"
      destroy-on-close
    >
      <el-form label-position="top">
        <div class="form-grid">
          <el-form-item label="名称">
            <el-input v-model="form.name" placeholder="例如：生产 Harbor" />
          </el-form-item>
          <el-form-item label="类型">
            <el-select v-model="form.kind" style="width: 100%">
              <el-option label="Docker Registry V2" value="docker" />
              <el-option label="Harbor" value="harbor" />
            </el-select>
          </el-form-item>
        </div>
        <el-form-item label="仓库地址">
          <el-input v-model="form.url" placeholder="https://harbor.example.com 或 10.0.0.8:5000" class="mono" />
          <div class="hint">不带协议时默认按 http:// 访问；HTTPS 自签证书请勾选跳过 TLS 校验。</div>
        </el-form-item>
        <div class="form-grid">
          <el-form-item label="用户名">
            <el-input v-model="form.username" autocomplete="off" placeholder="匿名仓库可留空" />
          </el-form-item>
          <el-form-item label="密码 / Token">
            <el-input
              v-model="form.password"
              type="password"
              show-password
              autocomplete="new-password"
              :placeholder="editing ? '留空表示不修改' : '匿名仓库可留空'"
            />
          </el-form-item>
        </div>
        <el-form-item label="默认项目 / 命名空间（可选）">
          <el-input v-model="form.project" placeholder="例如 library；Harbor 留空则读取全部项目" />
          <div class="hint">发布表单会用它拼出「仓库域名/项目/服务名」镜像地址。</div>
        </el-form-item>
        <div class="switch-row">
          <el-switch v-model="form.insecureTls" active-text="跳过 TLS 校验" />
          <el-switch v-model="form.enabled" active-text="启用" />
        </div>
        <el-alert
          v-if="form.insecureTls"
          type="warning"
          :closable="false"
          show-icon
          class="mt"
          title="已关闭证书校验"
          description="仅建议用于内网自签证书环境，凭据可能在不安全的链路上传输。"
        />
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="saving" @click="submit">保存</el-button>
      </template>
    </el-dialog>

    <!-- 镜像与 tag 浏览 -->
    <el-drawer v-model="browseVisible" :title="`镜像浏览 · ${browseRegistry?.name ?? ''}`" size="760px">
      <el-alert
        v-if="browseRegistry?.demo"
        type="info"
        :closable="false"
        show-icon
        class="mb"
        title="演示数据"
        description="下面是示例镜像与 tag，未连接任何外部仓库；添加真实仓库后这里会展示实际制品。"
      />
      <div class="browse-layout">
        <div class="browse-col">
          <div class="browse-head">
            <span>镜像</span>
            <el-button size="small" text :loading="imagesLoading" @click="refetchImages()">
              <el-icon><Refresh /></el-icon>
            </el-button>
          </div>
          <el-input v-model="imageKeyword" placeholder="搜索镜像名" clearable size="small" class="mb" />
          <div v-loading="imagesLoading" class="browse-list">
            <div
              v-for="img in filteredImages"
              :key="img.name"
              class="browse-item"
              :class="{ active: selectedImage === img.name }"
              @click="selectedImage = img.name"
            >
              <div class="mono browse-name">{{ img.name }}</div>
              <div class="tiny muted">{{ img.artifactCount ? img.artifactCount + ' 个制品' : '—' }} · {{ fmt(img.updatedAt) }}</div>
            </div>
            <div v-if="!imagesLoading && !filteredImages.length" class="empty">没有镜像</div>
          </div>
        </div>

        <div class="browse-col">
          <div class="browse-head">
            <span>Tag{{ selectedImage ? ` · ${selectedImage}` : '' }}</span>
            <el-tag v-if="tagData?.items?.[0]?.demo" size="small" type="info" effect="plain">演示</el-tag>
          </div>
          <div v-loading="tagsLoading" class="browse-list">
            <div v-for="tag in tagData?.items ?? []" :key="tag.name" class="browse-item tag-item">
              <div>
                <div class="mono browse-name">{{ tag.name }}</div>
                <div class="tiny muted">{{ tag.digest || '—' }} · {{ fmt(tag.pushedAt) }}</div>
              </div>
              <el-button v-if="auth.canWrite" size="small" type="primary" plain @click="publishWithTag(tag)">
                用此 tag 发布
              </el-button>
            </div>
            <div v-if="!selectedImage" class="empty">先在左侧选择一个镜像</div>
            <div v-else-if="!tagsLoading && !(tagData?.items ?? []).length" class="empty">该镜像暂无 tag</div>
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

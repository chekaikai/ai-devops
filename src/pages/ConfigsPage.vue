<script setup lang="ts">
import { computed, nextTick, reactive, ref } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage } from 'element-plus'
import { openStream, request } from '@/lib/api'
import type { ConfigDetail, ConfigItem, Service } from '@/lib/types'
import { useAuthStore } from '@/stores/auth'

const auth = useAuthStore()
const queryClient = useQueryClient()

const envFilter = ref('')
const keyword = ref('')

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['configs', { env: envFilter, keyword }],
  queryFn: () => {
    const params = new URLSearchParams()
    if (envFilter.value) params.set('env', envFilter.value)
    if (keyword.value) params.set('keyword', keyword.value)
    return request<{ items: ConfigItem[]; adapterMode?: string }>(`/api/configs?${params.toString()}`)
  },
})

// 当前下发执行模式：mock 时前端要明确标注「模拟下发」，避免把假结果当成真实落地。
const isMock = computed(() => data.value?.adapterMode === 'mock')

const { data: services } = useQuery({
  queryKey: ['services'],
  queryFn: () => request<{ items: Service[] }>('/api/services'),
})

// ── 编辑器 ──────────────────────────────────────────────────

const drawer = ref(false)
const detail = ref<ConfigDetail | null>(null)
const content = ref('')
const saving = ref(false)
const loadingDetail = ref(false)

async function openEditor(item: ConfigItem) {
  drawer.value = true
  loadingDetail.value = true
  detail.value = null
  try {
    const result = await request<{ config: ConfigDetail }>(`/api/configs/${item.id}`)
    detail.value = result.config
    content.value = result.config.content
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '读取配置失败')
  } finally {
    loadingDetail.value = false
  }
}

async function save() {
  if (!detail.value) return
  saving.value = true
  try {
    const result = await request<{ config: ConfigDetail }>(`/api/configs/${detail.value.id}`, {
      method: 'PUT',
      body: { content: content.value },
    })
    detail.value = result.config
    ElMessage.success(`已保存，版本 v${result.config.version}`)
    void queryClient.invalidateQueries({ queryKey: ['configs'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '保存失败')
  } finally {
    saving.value = false
  }
}

// ── 新建 ────────────────────────────────────────────────────

const createVisible = ref(false)
const creating = ref(false)
const form = reactive({ serviceId: '', env: 'prod', name: '', format: 'yaml', content: '' })

function openCreate() {
  form.serviceId = services.value?.items[0]?.id ?? ''
  form.env = 'prod'
  form.name = ''
  form.format = 'yaml'
  form.content = ''
  createVisible.value = true
}

const selectedService = computed(() => services.value?.items.find((s) => s.id === form.serviceId) ?? null)
const availableEnvs = computed(() => selectedService.value?.targets.map((t) => t.env) ?? ['prod', 'staging', 'test'])

async function create() {
  if (!form.name.trim()) {
    ElMessage.warning('配置名不能为空')
    return
  }
  creating.value = true
  try {
    await request<{ config: ConfigDetail }>('/api/configs', { method: 'POST', body: { ...form } })
    ElMessage.success('配置已创建')
    createVisible.value = false
    void queryClient.invalidateQueries({ queryKey: ['configs'] })
  } catch (e) {
    ElMessage.error(e instanceof Error ? e.message : '创建失败')
  } finally {
    creating.value = false
  }
}

// ── 下发 ────────────────────────────────────────────────────

const deployVisible = ref(false)
const deployLines = ref<string[]>([])
const deployStatus = ref<'running' | 'success' | 'failed'>('running')
const deployBox = ref<HTMLElement | null>(null)
const deployConfigName = ref('')

async function deploy(item: ConfigItem) {
  deployConfigName.value = `${item.name} v${item.version}`
  deployLines.value = []
  deployStatus.value = 'running'
  deployVisible.value = true

  try {
    const result = await request<{ deploymentId: string }>(`/api/configs/${item.id}/deploy`, { method: 'POST' })
    void queryClient.invalidateQueries({ queryKey: ['configs'] })

    await openStream(`/api/configs/deployments/${result.deploymentId}/stream`, (event) => {
      const type = event.data.type as string
      if (type === 'config.line') {
        deployLines.value.push(String(event.data.line ?? ''))
        void nextTick(() => {
          if (deployBox.value) deployBox.value.scrollTop = deployBox.value.scrollHeight
        })
      }
      if (type === 'config.finished') {
        deployStatus.value = (event.data.status as string) === 'success' ? 'success' : 'failed'
        void queryClient.invalidateQueries({ queryKey: ['configs'] })
        return false
      }
    })
  } catch (e) {
    deployStatus.value = 'failed'
    deployLines.value.push(e instanceof Error ? e.message : '下发失败')
  }
}

function fmt(value: string | null) {
  if (!value) return '—'
  return new Date(value).toLocaleString('zh-CN', { hour12: false })
}

function statusType(status?: string) {
  if (status === 'success') return 'success'
  if (status === 'failed') return 'danger'
  if (status === 'running') return 'primary'
  return 'info'
}

function statusText(status?: string) {
  if (!status) return '未下发'
  if (status === 'success') return '成功'
  if (status === 'failed') return '失败'
  if (status === 'running') return '下发中'
  if (status === 'queued') return '排队中'
  return status
}
</script>

<template>
  <div class="page">
    <div class="page-head">
      <div>
        <h1 class="page-title">配置</h1>
        <p class="page-desc">
          按服务 + 环境管理配置项，保存即生成新版本，下发通过 Ansible 推送到目标组
          <el-tag v-if="isMock" type="warning" size="small" effect="light" class="src-tag">模拟下发（非真实）</el-tag>
        </p>
      </div>
      <div class="page-actions">
        <el-input v-model="keyword" placeholder="搜索配置名 / 服务" clearable style="width: 200px">
          <template #prefix><el-icon><Search /></el-icon></template>
        </el-input>
        <el-select v-model="envFilter" placeholder="全部环境" clearable style="width: 120px">
          <el-option label="prod" value="prod" />
          <el-option label="staging" value="staging" />
          <el-option label="test" value="test" />
        </el-select>
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>
        </el-button>
        <el-button v-if="auth.canWrite" type="primary" @click="openCreate">
          <el-icon><Plus /></el-icon>
          <span>新建配置</span>
        </el-button>
      </div>
    </div>

    <el-alert
      v-if="isMock"
      type="warning"
      :closable="false"
      show-icon
      title="当前为模拟下发模式"
      class="mock-alert"
      description="下发展示的日志与「成功」结果均为模拟数据，不会真正推送到目标主机。上线生产前请在服务端将 ADAPTER_MODE 切为 real 并配置 Ansible。"
    />

    <div class="panel" v-loading="isLoading">
      <el-table :data="data?.items ?? []" row-key="id">
        <el-table-column label="配置" min-width="190">
          <template #default="{ row }">
            <div class="cell-main mono">{{ row.name }}</div>
            <div class="cell-sub">{{ row.serviceName }} · {{ row.serviceKey }}</div>
          </template>
        </el-table-column>

        <el-table-column prop="env" label="环境" width="90">
          <template #default="{ row }"><el-tag size="small" effect="plain">{{ row.env }}</el-tag></template>
        </el-table-column>

        <el-table-column prop="format" label="格式" width="80">
          <template #default="{ row }"><span class="tiny mono">{{ row.format }}</span></template>
        </el-table-column>

        <el-table-column label="版本" width="110">
          <template #default="{ row }">
            <span class="mono">v{{ row.version }}</span>
            <div class="cell-sub">{{ row.lineCount }} 行</div>
          </template>
        </el-table-column>

        <el-table-column label="敏感字段" width="110">
          <template #default="{ row }">
            <el-tag v-if="row.hasSecrets" size="small" type="warning" effect="plain">含敏感项</el-tag>
            <span v-else class="tiny muted">—</span>
          </template>
        </el-table-column>

        <el-table-column label="最近下发" width="150">
          <template #default="{ row }">
            <template v-if="row.lastDeployment">
              <el-tag :type="statusType(row.lastDeployment.status)" size="small" effect="light">
                {{ statusText(row.lastDeployment.status) }}
              </el-tag>
              <div class="cell-sub">{{ row.lastDeployment.operatorName }}</div>
            </template>
            <span v-else class="tiny muted">未下发</span>
          </template>
        </el-table-column>

        <el-table-column label="更新时间" width="150">
          <template #default="{ row }">
            <div class="tiny muted">{{ fmt(row.updatedAt) }}</div>
            <div class="cell-sub">{{ row.updatedBy }}</div>
          </template>
        </el-table-column>

        <el-table-column label="操作" width="170" fixed="right">
          <template #default="{ row }">
            <el-button size="small" text type="primary" @click="openEditor(row)">查看 / 编辑</el-button>
            <el-button v-if="auth.canWrite" size="small" text type="primary" @click="deploy(row)">下发</el-button>
          </template>
        </el-table-column>

        <template #empty><div class="empty">暂无配置项</div></template>
      </el-table>
    </div>

    <!-- 编辑器 -->
    <el-drawer v-model="drawer" size="600px" :title="detail ? `${detail.name} · v${detail.version}` : '配置详情'">
      <div v-loading="loadingDetail" class="editor">
        <div v-if="detail" class="editor-meta">
          <el-tag size="small" effect="plain">{{ detail.serviceName }}</el-tag>
          <el-tag size="small" effect="plain">{{ detail.env }}</el-tag>
          <el-tag size="small" effect="plain">{{ detail.format }}</el-tag>
          <el-tag v-if="detail.hasSecrets" size="small" type="warning" effect="plain">含敏感字段</el-tag>
          <span class="tiny muted">最近修改 {{ fmt(detail.updatedAt) }} · {{ detail.updatedBy }}</span>
        </div>

        <el-input
          v-model="content"
          type="textarea"
          :rows="22"
          class="code"
          spellcheck="false"
          :disabled="!auth.canWrite"
          placeholder="# 在这里编辑配置内容"
        />

        <div class="editor-foot">
          <span class="tiny muted">保存后版本自动 +1，下发时可选择目标环境</span>
          <el-button v-if="auth.canWrite" type="primary" :loading="saving" @click="save">保存为新版本</el-button>
        </div>

        <el-divider content-position="left"><span class="tiny">下发历史</span></el-divider>
        <div v-if="detail?.deployments.length === 0" class="empty">还没有下发记录</div>
        <div v-for="item in detail?.deployments ?? []" :key="item.id" class="history-item">
          <el-tag :type="statusType(item.status)" size="small" effect="light">{{ statusText(item.status) }}</el-tag>
          <span class="tiny muted">{{ item.operatorName }} · {{ fmt(item.createdAt) }}</span>
        </div>
      </div>
    </el-drawer>

    <!-- 新建 -->
    <el-dialog v-model="createVisible" title="新建配置项" width="560px" destroy-on-close>
      <el-form label-position="top">
        <el-form-item label="服务">
          <el-select v-model="form.serviceId" filterable style="width: 100%">
            <el-option v-for="svc in services?.items ?? []" :key="svc.id" :label="`${svc.name}（${svc.key}）`" :value="svc.id" />
          </el-select>
        </el-form-item>

        <div class="form-grid">
          <el-form-item label="环境">
            <el-select v-model="form.env" style="width: 100%">
              <el-option v-for="env in availableEnvs" :key="env" :label="env" :value="env" />
            </el-select>
          </el-form-item>
          <el-form-item label="格式">
            <el-select v-model="form.format" style="width: 100%">
              <el-option label="yaml" value="yaml" />
              <el-option label="env" value="env" />
              <el-option label="ini" value="ini" />
              <el-option label="json" value="json" />
            </el-select>
          </el-form-item>
        </div>

        <el-form-item label="配置名">
          <el-input v-model="form.name" placeholder="application.yaml" class="mono" />
        </el-form-item>

        <el-form-item label="内容">
          <el-input v-model="form.content" type="textarea" :rows="8" class="code" spellcheck="false" />
        </el-form-item>
      </el-form>

      <template #footer>
        <el-button @click="createVisible = false">取消</el-button>
        <el-button type="primary" :loading="creating" @click="create">创建</el-button>
      </template>
    </el-dialog>

    <!-- 下发日志 -->
    <el-dialog v-model="deployVisible" width="760px" :title="`配置下发 · ${deployConfigName}`" destroy-on-close>
      <el-alert
        v-if="isMock"
        type="warning"
        :closable="false"
        show-icon
        title="模拟下发"
        class="deploy-alert"
        description="以下日志为模拟输出，未真正连接任何主机，也不会修改目标服务配置。"
      />
      <div class="deploy-head">
        <el-tag :type="statusType(deployStatus)" effect="light">
          {{ deployStatus === 'running' ? '下发中…' : deployStatus === 'success' ? '下发成功' : '下发失败' }}
        </el-tag>
        <span class="tiny muted">{{ deployLines.length }} 行输出</span>
      </div>
      <div ref="deployBox" class="log-view">
        <span v-for="(line, index) in deployLines" :key="index" class="log-line">{{ line }}</span>
      </div>
      <template #footer>
        <el-button @click="deployVisible = false">关闭</el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.cell-main {
  font-weight: 550;
}

.cell-sub {
  color: var(--ink-3);
  font-size: 12px;
}

.editor-meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  margin-bottom: 12px;
}

.code :deep(textarea) {
  font-family: ui-monospace, 'SFMono-Regular', Menlo, Consolas, monospace;
  font-size: 12.5px;
  line-height: 1.65;
}

.editor-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-top: 14px;
}

.history-item {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 5px 0;
}

.form-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 0 14px;
}

.deploy-head {
  display: flex;
  align-items: center;
  gap: 10px;
  margin-bottom: 10px;
}

.src-tag {
  margin-left: 8px;
  vertical-align: middle;
}

.mock-alert {
  margin-bottom: 14px;
}

.deploy-alert {
  margin-bottom: 12px;
}
</style>

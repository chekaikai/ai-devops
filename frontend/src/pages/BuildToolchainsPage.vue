/**
 * 构建工具链：语言的编译镜像、编译命令、运行基础镜像。
 *
 * 这些不再写死在代码里：同一个 Java 版本在不同项目里往往是 8 和 17 并存，
 * 写死意味着改一次版本就要重新发版。改这里的配置会即时生效，不需要重启。
 */
<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { useI18n } from 'vue-i18n'
import { ElMessage, ElMessageBox } from 'element-plus'
import { request } from '@/lib/api'
import { toastError } from '@/lib/toast'

const { t } = useI18n()
const queryClient = useQueryClient()

interface Toolchain {
  id: string
  language: string
  label: string
  container: string
  image: string
  compileCmds: string
  baseImage: string
  cacheImage: string
  artifactCheck: string
  buildNote: string
  sort: number
  enabled: boolean
  createdAt: string
  updatedAt: string
}

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['build-toolchains'],
  queryFn: () => request<{ items: Toolchain[] }>('/api/build-toolchains'),
})

const items = computed(() => data.value?.items ?? [])

// ── 编辑弹窗 ────────────────────────────────────────────────

const dialogOpen = ref(false)
const editingID = ref('')
const selectedPreset = ref('')

interface ToolchainPreset {
  key: string
  language: string
  label: string
  container: string
  image: string
  compileCmds: string
  baseImage: string
  artifactCheck: string
  buildNote: string
}

const TOOLCHAIN_PRESETS: ToolchainPreset[] = [
  {
    key: 'java8',
    language: 'java8',
    label: 'Java 8 (Maven 3.8)',
    container: 'maven',
    image: 'maven:3.8-eclipse-temurin-8',
    compileCmds: 'mvn -B clean package -DskipTests',
    baseImage: 'eclipse-temurin:8-jre',
    artifactCheck: 'ls -lh */target/*.jar 2>/dev/null || ls -lh target/*.jar 2>/dev/null || true',
    buildNote: 'JDK 8 + Maven 3.8 编译打包，运行镜像基于 JRE 8。',
  },
  {
    key: 'java11',
    language: 'java11',
    label: 'Java 11 (Maven 3.9)',
    container: 'maven',
    image: 'maven:3.9-eclipse-temurin-11',
    compileCmds: 'mvn -B clean package -DskipTests',
    baseImage: 'eclipse-temurin:11-jre',
    artifactCheck: 'ls -lh */target/*.jar 2>/dev/null || ls -lh target/*.jar 2>/dev/null || true',
    buildNote: 'JDK 11 + Maven 3.9 编译打包，运行镜像基于 JRE 11。',
  },
  {
    key: 'java17',
    language: 'java17',
    label: 'Java 17 (Maven 3.9)',
    container: 'maven',
    image: 'maven:3.9-eclipse-temurin-17',
    compileCmds: 'mvn -B clean package -DskipTests',
    baseImage: 'eclipse-temurin:17-jre',
    artifactCheck: 'ls -lh */target/*.jar 2>/dev/null || ls -lh target/*.jar 2>/dev/null || true',
    buildNote: 'JDK 17 + Maven 3.9 编译打包，运行镜像基于 JRE 17。',
  },
  {
    key: 'java21',
    language: 'java21',
    label: 'Java 21 (Maven 3.9)',
    container: 'maven',
    image: 'maven:3.9-eclipse-temurin-21',
    compileCmds: 'mvn -B clean package -DskipTests',
    baseImage: 'eclipse-temurin:21-jre',
    artifactCheck: 'ls -lh */target/*.jar 2>/dev/null || ls -lh target/*.jar 2>/dev/null || true',
    buildNote: 'JDK 21 + Maven 3.9 编译打包，运行镜像基于 JRE 21。',
  },
  {
    key: 'node18',
    language: 'node18',
    label: 'Node 18 (npm)',
    container: 'node',
    image: 'node:18-alpine',
    compileCmds: 'if [ -f package-lock.json ]; then npm ci --no-audit --no-fund; else npm install --no-audit --no-fund; fi\nnpm run build',
    baseImage: 'nginx:1.27-alpine',
    artifactCheck: 'ls -lh dist 2>/dev/null || true',
    buildNote: 'Node 18 安装依赖并构建，产物 dist 由 Nginx 托管。',
  },
  {
    key: 'node20',
    language: 'node20',
    label: 'Node 20 (npm)',
    container: 'node',
    image: 'node:20-alpine',
    compileCmds: 'if [ -f package-lock.json ]; then npm ci --no-audit --no-fund; else npm install --no-audit --no-fund; fi\nnpm run build',
    baseImage: 'nginx:1.27-alpine',
    artifactCheck: 'ls -lh dist 2>/dev/null || true',
    buildNote: 'Node 20 安装依赖并构建，产物 dist 由 Nginx 托管。',
  },
  {
    key: 'go1.22',
    language: 'go1.22',
    label: 'Go 1.22',
    container: 'go',
    image: 'golang:1.22-alpine',
    compileCmds: 'CGO_ENABLED=0 go build -trimpath -o bin/app ./...',
    baseImage: 'alpine:3.20',
    artifactCheck: 'ls -lh bin 2>/dev/null || true',
    buildNote: 'Go 1.22 静态编译输出二进制到 bin/app。',
  },
  {
    key: 'go1.23',
    language: 'go1.23',
    label: 'Go 1.23',
    container: 'go',
    image: 'golang:1.23-alpine',
    compileCmds: 'CGO_ENABLED=0 go build -trimpath -o bin/app ./...',
    baseImage: 'alpine:3.20',
    artifactCheck: 'ls -lh bin 2>/dev/null || true',
    buildNote: 'Go 1.23 静态编译输出二进制到 bin/app。',
  },
  {
    key: 'python3.11',
    language: 'python3.11',
    label: 'Python 3.11 (pip)',
    container: 'python',
    image: 'python:3.11-slim',
    compileCmds: 'pip install --no-cache-dir -r requirements.txt',
    baseImage: 'python:3.11-slim',
    artifactCheck: 'python -m compileall -q . >/dev/null && echo "bytecode ok"',
    buildNote: 'Python 3.11 安装依赖并预编译字节码。',
  },
  {
    key: 'python3.12',
    language: 'python3.12',
    label: 'Python 3.12 (pip)',
    container: 'python',
    image: 'python:3.12-slim',
    compileCmds: 'pip install --no-cache-dir -r requirements.txt',
    baseImage: 'python:3.12-slim',
    artifactCheck: 'python -m compileall -q . >/dev/null && echo "bytecode ok"',
    buildNote: 'Python 3.12 安装依赖并预编译字节码。',
  },
]

function applyPreset(key: string) {
  const p = TOOLCHAIN_PRESETS.find((item) => item.key === key)
  if (!p) return
  if (!editingID.value) form.language = p.language
  form.label = p.label
  form.container = p.container
  form.image = p.image
  form.compileCmds = p.compileCmds
  form.baseImage = p.baseImage
  form.artifactCheck = p.artifactCheck
  form.buildNote = p.buildNote
}
const form = reactive({
  language: '',
  label: '',
  container: '',
  image: '',
  compileCmds: '',
  baseImage: '',
  cacheImage: '',
  artifactCheck: '',
  buildNote: '',
  sort: 0,
  enabled: true,
})

function resetForm() {
  form.language = ''
  form.label = ''
  form.container = ''
  form.image = ''
  form.compileCmds = ''
  form.baseImage = ''
  form.cacheImage = ''
  form.artifactCheck = ''
  form.buildNote = ''
  form.sort = 0
  form.enabled = true
}

function openCreate() {
  editingID.value = ''
  selectedPreset.value = ''
  resetForm()
  dialogOpen.value = true
}

function openEdit(row: Toolchain) {
  editingID.value = row.id
  selectedPreset.value = ''
  form.language = row.language
  form.label = row.label
  form.container = row.container
  form.image = row.image
  form.compileCmds = row.compileCmds
  form.baseImage = row.baseImage
  form.cacheImage = row.cacheImage
  form.artifactCheck = row.artifactCheck
  form.buildNote = row.buildNote
  form.sort = row.sort
  form.enabled = row.enabled
  dialogOpen.value = true
}

const save = useMutation({
  mutationFn: async () => {
    const body = {
      language: form.language.trim(),
      label: form.label.trim(),
      container: form.container.trim(),
      image: form.image.trim(),
      compileCmds: form.compileCmds,
      baseImage: form.baseImage.trim(),
      cacheImage: form.cacheImage.trim(),
      artifactCheck: form.artifactCheck.trim(),
      buildNote: form.buildNote.trim(),
      sort: Number(form.sort) || 0,
      enabled: form.enabled,
    }
    if (editingID.value) {
      await request(`/api/build-toolchains/${editingID.value}`, { method: 'PUT', body })
      return
    }
    await request('/api/build-toolchains', { method: 'POST', body })
  },
  onSuccess: () => {
    dialogOpen.value = false
    void queryClient.invalidateQueries({ queryKey: ['build-toolchains'] })
    ElMessage.success(t('toolchains.saved'))
  },
  onError: (err) => toastError(err, t('common.failed')),
})

const remove = useMutation({
  mutationFn: (id: string) => request<void>(`/api/build-toolchains/${id}`, { method: 'DELETE' }),
  onSuccess: () => {
    void queryClient.invalidateQueries({ queryKey: ['build-toolchains'] })
    ElMessage.success(t('toolchains.deleted'))
  },
  onError: (err) => toastError(err, t('common.failed')),
})

async function confirmRemove(row: Toolchain) {
  try {
    await ElMessageBox.confirm(
      t('toolchains.deleteConfirm', { language: row.language }),
      t('common.confirm'),
      { type: 'warning', confirmButtonText: t('common.delete'), cancelButtonText: t('common.cancel') },
    )
  } catch {
    return
  }
  remove.mutate(row.id)
}

/** 编辑态下语言仍可改：改完服务的发布就会用新工具链，冲突由后端拦截。 */
const dialogTitle = computed(() => (editingID.value ? t('toolchains.edit') : t('toolchains.create')))
</script>

<template>
  <div class="page" v-loading="isLoading">
    <section class="hero">
      <div class="hero-main">
        <span class="hero-icon"><el-icon><Cpu /></el-icon></span>
        <div>
          <h1 class="hero-title">{{ t('toolchains.title') }}</h1>
          <p class="hero-desc">{{ t('toolchains.desc') }}</p>
        </div>
      </div>
      <div class="hero-actions">
        <el-button :loading="isFetching" @click="refetch()">
          <el-icon><Refresh /></el-icon>{{ t('common.refresh') }}
        </el-button>
        <el-button type="primary" @click="openCreate">
          <el-icon><Plus /></el-icon>{{ t('toolchains.create') }}
        </el-button>
      </div>
    </section>

    <section class="panel">
      <el-table :data="items" size="small" row-key="id">
        <el-table-column prop="language" :label="t('toolchains.language')" width="120" />
        <el-table-column prop="label" :label="t('toolchains.label')" width="150" />
        <el-table-column prop="image" :label="t('toolchains.image')" min-width="240" show-overflow-tooltip />
        <el-table-column prop="baseImage" :label="t('toolchains.baseImage')" min-width="200" show-overflow-tooltip />
        <el-table-column prop="sort" :label="t('toolchains.sort')" width="70" />
        <el-table-column :label="t('toolchains.enabled')" width="90">
          <template #default="{ row }">
            <el-tag :type="row.enabled ? 'success' : 'info'" size="small">
              {{ row.enabled ? t('toolchains.enabledOn') : t('toolchains.enabledOff') }}
            </el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('common.actions')" width="150" fixed="right">
          <template #default="{ row }">
            <el-button link type="primary" @click="openEdit(row)">{{ t('common.edit') }}</el-button>
            <el-button link type="danger" @click="confirmRemove(row)">{{ t('common.delete') }}</el-button>
          </template>
        </el-table-column>
      </el-table>
      <el-empty v-if="!isLoading && items.length === 0" :description="t('toolchains.empty')" />
    </section>

    <el-dialog v-model="dialogOpen" :title="dialogTitle" width="720px" destroy-on-close>
      <el-form label-position="top">
        <el-form-item :label="t('toolchains.preset')">
          <el-select
            v-model="selectedPreset"
            filterable
            clearable
            style="width: 100%"
            :placeholder="t('toolchains.presetPlaceholder')"
            @change="applyPreset"
          >
            <el-option
              v-for="p in TOOLCHAIN_PRESETS"
              :key="p.key"
              :label="`${p.label} — ${p.image}`"
              :value="p.key"
            />
          </el-select>
          <div class="tiny muted">{{ t('toolchains.presetHint') }}</div>
        </el-form-item>

        <div class="form-grid">
          <el-form-item :label="t('toolchains.language')" required>
            <el-input v-model="form.language" :placeholder="t('toolchains.languagePlaceholder')" />
            <div class="tiny muted">{{ t('toolchains.languageHint') }}</div>
          </el-form-item>
          <el-form-item :label="t('toolchains.label')">
            <el-input v-model="form.label" :placeholder="t('toolchains.labelPlaceholder')" />
          </el-form-item>
          <el-form-item :label="t('toolchains.container')">
            <el-input v-model="form.container" :placeholder="t('toolchains.containerPlaceholder')" />
          </el-form-item>
          <el-form-item :label="t('toolchains.sort')">
            <el-input-number v-model="form.sort" :min="0" :max="999" controls-position="right" />
          </el-form-item>
        </div>

        <el-form-item :label="t('toolchains.image')" required>
          <el-input v-model="form.image" :placeholder="t('toolchains.imagePlaceholder')" />
          <div class="tiny muted">{{ t('toolchains.imageHint') }}</div>
        </el-form-item>

        <el-form-item :label="t('toolchains.compileCmds')">
          <el-input
            v-model="form.compileCmds"
            type="textarea"
            :rows="5"
            :placeholder="t('toolchains.compileCmdsPlaceholder')"
          />
          <div class="tiny muted">{{ t('toolchains.compileCmdsHint') }}</div>
        </el-form-item>

        <div class="form-grid">
          <el-form-item :label="t('toolchains.baseImage')">
            <el-input v-model="form.baseImage" :placeholder="t('toolchains.baseImagePlaceholder')" />
          </el-form-item>
          <el-form-item :label="t('toolchains.cacheImage')">
            <el-input v-model="form.cacheImage" :placeholder="t('toolchains.cacheImagePlaceholder')" />
          </el-form-item>
        </div>

        <div class="form-grid">
          <el-form-item :label="t('toolchains.artifactCheck')">
            <el-input v-model="form.artifactCheck" :placeholder="t('toolchains.artifactCheckPlaceholder')" />
          </el-form-item>
          <el-form-item :label="t('toolchains.enabled')">
            <el-switch v-model="form.enabled" />
          </el-form-item>
        </div>

        <el-form-item :label="t('toolchains.buildNote')">
          <el-input v-model="form.buildNote" :placeholder="t('toolchains.buildNotePlaceholder')" />
        </el-form-item>
      </el-form>

      <template #footer>
        <el-button @click="dialogOpen = false">{{ t('common.cancel') }}</el-button>
        <el-button type="primary" :loading="save.isPending.value" @click="save.mutate()">
          {{ t('common.save') }}
        </el-button>
      </template>
    </el-dialog>
  </div>
</template>

<style scoped>
.form-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 16px;
}
</style>

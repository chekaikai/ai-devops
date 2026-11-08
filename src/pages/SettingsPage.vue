<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useMutation, useQuery, useQueryClient } from '@tanstack/vue-query'
import { ElMessage } from 'element-plus'
import { request } from '@/lib/api'
import type { SettingsView } from '@/lib/types'

const qc = useQueryClient()

const { data, isLoading, isFetching, refetch } = useQuery({
  queryKey: ['settings'],
  queryFn: () => request<SettingsView>('/api/settings'),
})

const groups = computed(() => data.value?.groups ?? [])

// 编辑态：把后端返回的值拷贝到本地，保存时一次性提交。
const values = reactive<Record<string, string>>({})
const configuredSecrets = reactive<Record<string, boolean>>({})

// 数据到达后回填编辑态。
function syncFromServer() {
  for (const g of groups.value) {
    for (const f of g.fields) {
      if (f.secret) {
        // 敏感项不回传明文，编辑框留空，仅标记是否已配置。
        values[f.key] = ''
        configuredSecrets[f.key] = f.configured
      } else {
        values[f.key] = f.value
      }
    }
  }
}

watch(groups, () => syncFromServer(), { immediate: true })

const saving = ref(false)

const save = useMutation({
  mutationFn: () => {
    const payload: Record<string, string> = {}
    for (const g of groups.value) {
      for (const f of g.fields) {
        if (f.secret) {
          // 敏感项：填了才提交（用于新增/修改），留空表示不修改。
          if (values[f.key] && values[f.key].trim()) payload[f.key] = values[f.key]
        } else {
          payload[f.key] = values[f.key] ?? ''
        }
      }
    }
    return request('/api/settings', { method: 'PATCH', body: { values: payload } })
  },
  onSuccess: () => {
    ElMessage.success('全局设置已保存并生效')
    qc.invalidateQueries({ queryKey: ['settings'] })
  },
  onError: (e) => ElMessage.error(e instanceof Error ? e.message : '保存失败'),
})
</script>

<template>
  <div class="page" v-loading="isLoading">
    <div class="page-head">
      <div>
        <h1 class="page-title">设置</h1>
        <p class="page-desc">平台全局配置：保存后立即生效，无需重启服务</p>
      </div>
      <div class="page-actions">
        <el-button :loading="isFetching" @click="refetch()"><el-icon><Refresh /></el-icon></el-button>
        <el-button type="primary" :loading="save.isPending.value" @click="save.mutate()">
          <el-icon><Check /></el-icon>保存全部
        </el-button>
      </div>
    </div>

    <div class="groups">
      <div v-for="g in groups" :key="g.key" class="panel group">
        <div class="group-head">
          <span class="group-title">{{ g.label }}</span>
        </div>
        <div class="fields">
          <div v-for="f in g.fields" :key="f.key" class="field-row">
            <div class="field-meta">
              <div class="field-label">{{ f.label }}</div>
              <div class="field-desc">{{ f.description }}</div>
            </div>
            <div class="field-control">
              <!-- 下拉选择 -->
              <el-select v-if="f.kind === 'select'" v-model="values[f.key]" style="width: 220px">
                <el-option v-for="o in f.options ?? []" :key="o" :label="o" :value="o" />
              </el-select>

              <!-- 开关 -->
              <el-switch
                v-else-if="f.kind === 'switch'"
                :model-value="values[f.key] === 'true'"
                @update:model-value="(v: boolean) => (values[f.key] = String(v))"
              />

              <!-- 数字 -->
              <el-input v-else-if="f.kind === 'number'" v-model="values[f.key]" style="width: 220px" />

              <!-- 密码（敏感项） -->
              <el-input
                v-else-if="f.kind === 'password'"
                v-model="values[f.key]"
                type="password"
                show-password
                style="width: 320px"
                :placeholder="configuredSecrets[f.key] ? '已配置（留空表示不修改）' : '未配置'"
              />

              <!-- 文本 -->
              <el-input v-else v-model="values[f.key]" style="width: 320px" />
            </div>
            <span v-if="f.secret && configuredSecrets[f.key]" class="secret-badge">
              <el-tag size="small" type="success" effect="plain">已配置</el-tag>
            </span>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.groups {
  display: flex;
  flex-direction: column;
  gap: 14px;
  max-width: 960px;
}

.group-head {
  display: flex;
  align-items: center;
  margin-bottom: 8px;
}

.group-title {
  font-size: 14px;
  font-weight: 600;
}

.fields {
  display: flex;
  flex-direction: column;
}

.field-row {
  display: flex;
  align-items: center;
  gap: 16px;
  padding: 12px 0;
  border-bottom: 1px solid var(--line, #e5e9f0);
}

.field-row:last-child {
  border-bottom: none;
}

.field-meta {
  flex: 1 1 260px;
  min-width: 0;
}

.field-label {
  font-size: 13px;
  font-weight: 550;
}

.field-desc {
  font-size: 12px;
  color: var(--ink-3, #8492a6);
  margin-top: 2px;
  line-height: 1.5;
}

.field-control {
  flex: 0 0 auto;
}

.secret-badge {
  flex: 0 0 auto;
}
</style>

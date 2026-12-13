<script lang="ts">
/** 键值行：图形化编辑里到处复用的最小数据单位。 */
export interface KvRow {
  key: string
  value: string
}
</script>

<script setup lang="ts">
/**
 * 键值行编辑器 —— 图形化编辑里到处都在用它（labels、annotations、selector、
 * ConfigMap 的 data、Secret 的 stringData、StorageClass 的 parameters……）。
 *
 * 只负责「一组 key/value 的增删改」，不认识任何 K8s 语义；空 key 的行不会
 * 被上层提交（上层过滤），这样用户临时点一下"添加"不会写进空键。
 */
const props = withDefaults(defineProps<{
  modelValue: KvRow[]
  keyPlaceholder?: string
  valuePlaceholder?: string
  addLabel?: string
  valueType?: 'text' | 'password' | 'textarea'
  /** 这些 key 只读（例如 Secret 里已有的 data 键，值不在界面上回显） */
  readonlyKeys?: string[]
}>(), {
  keyPlaceholder: 'key',
  valuePlaceholder: 'value',
  addLabel: '添加',
  valueType: 'text',
  readonlyKeys: () => [],
})

const emit = defineEmits<{ 'update:modelValue': [KvRow[]] }>()

function add() {
  emit('update:modelValue', [...props.modelValue, { key: '', value: '' }])
}

function remove(index: number) {
  const next = [...props.modelValue]
  next.splice(index, 1)
  emit('update:modelValue', next)
}

function isReadonly(key: string) {
  return props.readonlyKeys.includes(key)
}
</script>

<template>
  <div class="kv-editor">
    <div v-for="(row, index) in modelValue" :key="index" class="kv-row">
      <el-input
        v-model="row.key"
        size="small"
        class="mono kv-key"
        :placeholder="keyPlaceholder"
        :disabled="isReadonly(row.key)"
      />
      <el-input
        v-if="valueType === 'textarea'"
        v-model="row.value"
        type="textarea"
        :rows="2"
        size="small"
        class="mono kv-value"
        :placeholder="valuePlaceholder"
      />
      <el-input
        v-else
        v-model="row.value"
        size="small"
        class="mono kv-value"
        :type="valueType"
        :placeholder="valuePlaceholder"
      />
      <el-button text type="danger" size="small" @click="remove(index)">删除</el-button>
    </div>
    <el-button text type="primary" size="small" @click="add">+ {{ addLabel }}</el-button>
  </div>
</template>

<style scoped>
.kv-editor { display: flex; flex-direction: column; gap: 6px; }
.kv-row { display: flex; gap: 8px; align-items: flex-start; }
.kv-key { width: 34%; flex: none; }
.kv-value { flex: 1; }
</style>

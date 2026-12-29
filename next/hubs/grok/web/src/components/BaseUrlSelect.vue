<script setup lang="ts">
import { OFFICIAL_BASE_URLS } from '@/utils/identity'

defineProps<{ modelValue: string; placeholder?: string; clearable?: boolean }>()
const emit = defineEmits<{ (e: 'update:modelValue', val: string): void }>()
</script>

<template>
  <el-select
    :model-value="modelValue"
    :placeholder="placeholder"
    :clearable="clearable"
    filterable
    allow-create
    default-first-option
    data-testid="base-url"
    style="width: 100%"
    @update:model-value="(v?: string) => emit('update:modelValue', v ?? '')"
  >
    <el-option v-for="url in OFFICIAL_BASE_URLS" :key="url" :label="url" :value="url" />
  </el-select>
</template>

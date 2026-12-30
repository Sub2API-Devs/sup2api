<script setup lang="ts">
import { generateAgentUuidV5 } from '@subhub/web-kit'
import { t } from '@/kit'

defineProps<{ modelValue: string; placeholder?: string }>()
const emit = defineEmits<{ (e: 'update:modelValue', val: string): void }>()
</script>

<template>
  <el-input
    :model-value="modelValue"
    :placeholder="placeholder"
    class="cxh-agent-id"
    data-testid="agent-id"
    @update:model-value="(v: string) => emit('update:modelValue', v)"
  >
    <template #append>
      <el-button data-testid="btn-random-agent-id" @click="emit('update:modelValue', generateAgentUuidV5())">
        {{ t('identity.randomBtn') }}
      </el-button>
    </template>
  </el-input>
</template>

<style scoped>
/* All 36 characters stay visible in the two-column form. */
.cxh-agent-id { font-size: 12.5px; }
</style>

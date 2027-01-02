<script setup lang="ts">
import { t } from '@/kit'
import { IANA_TIMEZONES } from '@/utils/timezones'

defineProps<{
  /** A saved name this browser does not list still shows as is. */
  modelValue: string
}>()

const emit = defineEmits<{ (e: 'update:modelValue', val: string): void }>()
</script>

<template>
  <el-select
    :model-value="modelValue"
    :placeholder="t('timezone.placeholder')"
    :aria-label="t('timezone.label')"
    filterable
    class="cxh-timezone-select"
    @update:model-value="(v: string) => emit('update:modelValue', v)"
  >
    <!-- Choices offered above the timezones, such as the server's own. -->
    <slot />
    <el-option v-for="name in IANA_TIMEZONES" :key="name" :label="name" :value="name" />
  </el-select>
</template>

<style scoped>
.cxh-timezone-select {
  width: 100%;
  max-width: 360px;
}
</style>

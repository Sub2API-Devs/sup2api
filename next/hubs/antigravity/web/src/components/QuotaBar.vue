<script setup lang="ts">
import { computed } from 'vue'
import { t } from '@/kit'
import { formatCountdown, remainingColor, remainingPercent } from '@/utils/format'

/** How much of one quota is left. */
const props = defineProps<{ label: string; used: number | null; resetsAt: string | null }>()

const remaining = computed(() => remainingPercent(props.used))
const summary = computed(() => {
  const left = remaining.value === null ? t('quota.unknown') : t('quota.remaining', { percent: remaining.value })
  return props.resetsAt ? `${left} · ${t('quota.resetIn', { time: formatCountdown(props.resetsAt) })}` : left
})
</script>

<template>
  <div class="agh-quota-row" :title="`${label}: ${summary}`">
    <span class="agh-quota-label cxh-ellipsis">{{ label }}</span>
    <el-progress
      class="agh-quota-bar"
      :percentage="remaining ?? 0"
      :stroke-width="6"
      :show-text="false"
      :color="remainingColor(remaining)"
      :aria-label="`${label}: ${summary}`"
    />
    <span class="agh-quota-value cxh-mono">{{ remaining === null ? '—' : `${remaining}%` }}</span>
    <span class="agh-quota-reset">{{ formatCountdown(resetsAt) }}</span>
  </div>
</template>

<style scoped>
.agh-quota-row { display: flex; align-items: center; gap: 6px; font-size: 11.5px; line-height: 1.5; }
.agh-quota-label { flex: 0 0 84px; font-weight: 600; color: var(--cxh-muted); }
.agh-quota-bar { flex: 1; min-width: 30px; }
.agh-quota-value { min-width: 36px; text-align: right; color: var(--cxh-text); }
.agh-quota-reset { min-width: 46px; text-align: right; white-space: nowrap; color: var(--cxh-muted); }
</style>

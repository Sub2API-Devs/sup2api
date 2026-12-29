<script setup lang="ts">
import { computed } from 'vue'
import { useHubKit } from '../kit'
import { formatCountdown, parseTimestampMs } from '../utils/format'
import type { Timestamp } from '../utils/parse'

/** One quota window: how much of it is used or left, in words too, since a bare percentage could mean either. */
const props = withDefaults(
  defineProps<{
    label: string
    /** Used share in percent; null when the Hub does not know it. */
    used: number | null
    resetsAt?: Timestamp
    mode?: 'used' | 'remaining'
  }>(),
  { resetsAt: null, mode: 'used' }
)

const { t } = useHubKit().preferences

const percent = computed(() => {
  if (props.used === null) return null
  const share = props.mode === 'used' ? props.used : 100 - props.used
  return Math.min(100, Math.max(0, Math.round(share * 10) / 10))
})
const share = computed(() => {
  if (percent.value === null) return ''
  return props.mode === 'used' ? t('quotaBar.used', { percent: percent.value }) : t('quotaBar.remaining', { percent: percent.value })
})
const countdown = computed(() => formatCountdown(props.resetsAt, ''))
const reset = computed(() => countdown.value || (parseTimestampMs(props.resetsAt) ? t('quotaBar.resetSoon') : ''))
const summary = computed(() => {
  const resetText = countdown.value ? t('quotaBar.resetIn', { time: countdown.value }) : reset.value
  return `${props.label}: ${[share.value || t('quotaBar.unknown'), resetText].filter(Boolean).join(' · ')}`
})
/** The colour warns of a quota running out, whichever way it is counted. */
const color = computed(() => {
  const used = props.used ?? 0
  if (used >= 95) return 'var(--cxh-quota-danger)'
  return used >= 80 ? 'var(--cxh-quota-warn)' : 'var(--cxh-quota-ok)'
})
</script>

<template>
  <div class="cxh-quota-bar" :title="summary">
    <div class="cxh-quota-text">
      <span class="cxh-quota-label cxh-ellipsis">{{ label }}</span>
      <span class="cxh-quota-share">{{ share || '—' }}</span>
      <span v-if="reset" class="cxh-quota-reset">{{ reset }}</span>
    </div>
    <el-progress :percentage="percent ?? 0" :stroke-width="6" :show-text="false" :color="color" :aria-label="summary" />
  </div>
</template>

<style scoped>
.cxh-quota-text { display: flex; align-items: baseline; gap: 4px; font-size: 11.5px; line-height: 1.5; white-space: nowrap; }
.cxh-quota-label { min-width: 2.5ch; font-weight: 600; color: var(--cxh-muted); }
.cxh-quota-share { color: var(--cxh-text); }
.cxh-quota-reset { margin-left: auto; color: var(--cxh-muted); }
</style>

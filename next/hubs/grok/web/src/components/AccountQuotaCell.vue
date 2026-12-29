<script setup lang="ts">
import { computed } from 'vue'
import { formatDateTime } from '@subhub/web-kit'
import type { GrokAccount } from '@/api/types'
import { t } from '@/kit'
import { formatCents, formatQuotaWindow, formatResetCountdown, quotaColor } from '@/utils/format'

const props = defineProps<{ account: GrokAccount }>()

const percent = computed(() => props.account.quota_used_percent)
const barWidth = computed(() => Math.min(100, Math.max(0, percent.value ?? 0)))
const countdown = computed(() => formatResetCountdown(props.account.quota_reset_at))

const periodTooltip = computed(() => {
  const { quota_reset_at, period_start, period_end } = props.account
  const lines: string[] = []
  if (quota_reset_at) lines.push(t('quota.resetAt', { time: formatDateTime(quota_reset_at) }))
  if (period_start || period_end) {
    lines.push(t('quota.periodRange', { start: formatDateTime(period_start), end: formatDateTime(period_end) }))
  }
  return lines.join('\n')
})

const spending = computed(() => {
  const { monthly_used_cents: used, monthly_limit_cents: limit } = props.account
  if (used === null && limit === null) return ''
  const usedText = used === null ? '—' : formatCents(used)
  return t('quota.monthlySpend', { value: limit === null ? usedText : `${usedText} / ${formatCents(limit)}` })
})
const prepaid = computed(() => {
  const cents = props.account.prepaid_balance_cents
  return cents === null ? '' : t('quota.prepaid', { value: formatCents(cents) })
})
</script>

<template>
  <div class="cxh-quota">
    <el-tooltip :disabled="!periodTooltip" :content="periodTooltip" placement="top" popper-class="cxh-tooltip">
      <div class="cxh-quota-row">
        <span class="cxh-quota-label">{{ formatQuotaWindow(account.quota_window_key) }}</span>
        <el-progress class="cxh-quota-bar" :percentage="barWidth" :stroke-width="7" :show-text="false" :color="quotaColor(percent)" />
        <span class="cxh-quota-pct cxh-mono">{{ percent === null ? '—' : `${Math.round(percent)}%` }}</span>
      </div>
    </el-tooltip>
    <div v-if="countdown" class="cxh-quota-line">{{ t('quota.resetIn', { time: countdown }) }}</div>
    <div v-if="spending" class="cxh-quota-line">{{ spending }}</div>
    <div v-if="prepaid" class="cxh-quota-line">{{ prepaid }}</div>
  </div>
</template>

<style scoped>
.cxh-quota { margin-top: 6px; }
.cxh-quota-row { display: flex; align-items: center; gap: 6px; font-size: 11.5px; }
.cxh-quota-label { white-space: nowrap; font-weight: 600; color: var(--cxh-muted); }
.cxh-quota-bar { flex: 1; min-width: 40px; }
.cxh-quota-pct { min-width: 32px; text-align: right; color: var(--cxh-text); }
.cxh-quota-line { margin-top: 2px; font-size: 11.5px; line-height: 1.45; color: var(--cxh-muted); }
</style>

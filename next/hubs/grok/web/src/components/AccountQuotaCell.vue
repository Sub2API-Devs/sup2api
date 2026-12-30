<script setup lang="ts">
import { computed } from 'vue'
import { QuotaBar, formatDateTime } from '@subhub/web-kit'
import type { GrokAccount } from '@/api/types'
import { t } from '@/kit'
import { formatCents, formatQuotaWindow } from '@/utils/format'

const props = defineProps<{ account: GrokAccount }>()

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
      <QuotaBar
        title=""
        :label="formatQuotaWindow(account.quota_window_key)"
        :used="account.quota_used_percent"
        :resets-at="account.quota_reset_at"
      />
    </el-tooltip>
    <div v-if="spending" class="cxh-quota-line">{{ spending }}</div>
    <div v-if="prepaid" class="cxh-quota-line">{{ prepaid }}</div>
  </div>
</template>

<style scoped>
.cxh-quota { margin-top: 6px; }
.cxh-quota-line { margin-top: 2px; font-size: 11.5px; line-height: 1.45; color: var(--cxh-muted); }
</style>

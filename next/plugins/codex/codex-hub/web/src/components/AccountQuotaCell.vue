<script setup lang="ts">
import type { GptAccount } from '@/api/types'
import { formatResetCountdown, quotaColor } from '@/utils/format'

defineProps<{
  account: GptAccount
}>()

function clampPct(v: number | null): number {
  if (v === null || !Number.isFinite(v)) return 0
  return Math.min(100, Math.max(0, Math.round(v)))
}
</script>

<template>
  <div class="cxh-quota-stack">
    <div class="cxh-quota-row">
      <span class="cxh-quota-lbl">5h</span>
      <el-progress
        class="cxh-quota-bar"
        :percentage="clampPct(account.quota_5h_percent)"
        :stroke-width="7"
        :show-text="false"
        :color="quotaColor(account.quota_5h_percent)"
      />
      <span class="cxh-quota-pct cxh-mono">
        {{ account.quota_5h_percent === null ? '—' : `${clampPct(account.quota_5h_percent)}%` }}
      </span>
      <span class="cxh-quota-rst">{{ formatResetCountdown(account.quota_5h_reset_at) }}</span>
    </div>

    <div class="cxh-quota-row">
      <span class="cxh-quota-lbl">7d</span>
      <el-progress
        class="cxh-quota-bar"
        :percentage="clampPct(account.quota_7d_percent)"
        :stroke-width="7"
        :show-text="false"
        :color="quotaColor(account.quota_7d_percent)"
      />
      <span class="cxh-quota-pct cxh-mono">
        {{ account.quota_7d_percent === null ? '—' : `${clampPct(account.quota_7d_percent)}%` }}
      </span>
      <span class="cxh-quota-rst">{{ formatResetCountdown(account.quota_7d_reset_at) }}</span>
    </div>

    <div v-if="account.credits_unlimited || account.credits_has_credits" class="cxh-credits-chip">
      积分: {{ account.credits_unlimited ? '无限' : account.credits_balance || '可用' }}
    </div>
  </div>
</template>

<style scoped>
.cxh-quota-stack {
  display: flex;
  flex-direction: column;
  gap: 5px;
}

.cxh-quota-row {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 11.5px;
}

.cxh-quota-lbl {
  width: 18px;
  color: #64748b;
  font-weight: 600;
}

.cxh-quota-bar {
  flex: 1;
  min-width: 56px;
}

.cxh-quota-pct {
  width: 34px;
  text-align: right;
  color: #1e293b;
}

.cxh-quota-rst {
  width: 52px;
  color: #94a3b8;
  text-align: right;
  font-size: 11px;
}

.cxh-credits-chip {
  font-size: 11px;
  color: #0284c7;
  font-weight: 500;
}
</style>

<script setup lang="ts">
import { computed } from 'vue'
import type { GptAccount } from '@/api/types'
import { usePreferences } from '@/composables/usePreferences'
import { formatResetCountdown, quotaColor } from '@/utils/format'

const props = defineProps<{
  account: GptAccount
}>()

const { t } = usePreferences()

const quotaWindows = computed(() => [
  { label: '5h', percent: props.account.quota_5h_percent, resetAt: props.account.quota_5h_reset_at },
  { label: '7d', percent: props.account.quota_7d_percent, resetAt: props.account.quota_7d_reset_at }
])

const creditsValue = computed(() =>
  props.account.credits_unlimited
    ? t('accounts.creditsUnlimited')
    : props.account.credits_balance || t('accounts.creditsAvailable')
)

function clampPct(v: number | null): number {
  if (v === null || !Number.isFinite(v)) return 0
  return Math.min(100, Math.max(0, Math.round(v)))
}
</script>

<template>
  <div class="cxh-quota-stack">
    <div v-for="win in quotaWindows" :key="win.label" class="cxh-quota-row">
      <span class="cxh-quota-lbl">{{ win.label }}</span>
      <el-progress
        class="cxh-quota-bar"
        :percentage="clampPct(win.percent)"
        :stroke-width="7"
        :show-text="false"
        :color="quotaColor(win.percent)"
      />
      <span class="cxh-quota-pct cxh-mono">
        {{ win.percent === null ? '—' : `${clampPct(win.percent)}%` }}
      </span>
      <span class="cxh-quota-rst">{{ formatResetCountdown(win.resetAt) }}</span>
    </div>

    <div v-if="account.credits_unlimited || account.credits_has_credits" class="cxh-credits-chip">
      {{ t('accounts.creditsLabel', { value: creditsValue }) }}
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
  color: var(--cxh-muted);
  font-weight: 600;
}

.cxh-quota-bar {
  flex: 1;
  min-width: 56px;
}

.cxh-quota-pct {
  width: 34px;
  text-align: right;
  color: var(--cxh-text);
}

.cxh-quota-rst {
  min-width: 52px;
  white-space: nowrap;
  color: var(--cxh-muted);
  text-align: right;
  font-size: 11px;
}

.cxh-credits-chip {
  font-size: 11px;
  color: var(--cxh-accent-text);
  font-weight: 500;
}
</style>

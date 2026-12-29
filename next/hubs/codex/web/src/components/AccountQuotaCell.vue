<script setup lang="ts">
import { computed } from 'vue'
import { QuotaBar } from '@subhub/web-kit'
import type { GptAccount } from '@/api/types'
import { t } from '@/kit'

const props = defineProps<{
  account: GptAccount
}>()

const quotaWindows = computed(() => [
  { label: '5h', percent: props.account.quota_5h_percent, resetAt: props.account.quota_5h_reset_at },
  { label: '7d', percent: props.account.quota_7d_percent, resetAt: props.account.quota_7d_reset_at }
])

const creditsValue = computed(() =>
  props.account.credits_unlimited
    ? t('accounts.creditsUnlimited')
    : props.account.credits_balance || t('accounts.creditsAvailable')
)
</script>

<template>
  <div class="cxh-quota-stack">
    <QuotaBar v-for="win in quotaWindows" :key="win.label" :label="win.label" :used="win.percent" :resets-at="win.resetAt" />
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

.cxh-credits-chip {
  font-size: 11px;
  color: var(--cxh-accent-text);
  font-weight: 500;
}
</style>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { formatCompact, formatMoney, formatNumber } from '@/utils/format'
import { USAGE_PERIODS, type KeyUsage, type UsagePeriod } from './keyUsage'

// Cost and requests of an API key today and in the last 30 days, one line
// each (no usage: $0.00); `periods` picks the lines.
withDefaults(defineProps<{ usage: KeyUsage; periods?: readonly UsagePeriod[] }>(), { periods: () => USAGE_PERIODS })
const { t } = useI18n()
/** Counts of five digits and more are shortened to keep the column narrow. */
const count = (n: number) => (n < 10_000 ? formatNumber(n) : formatCompact(n))
</script>

<template>
  <span class="block whitespace-nowrap text-xs tabular-nums" data-testid="key-usage">
    <span v-for="p in periods" :key="p" class="flex items-baseline gap-1">
      <span class="text-fg-muted">{{ t(`apikeys.usage.${p}`) }}</span>
      <span class="font-medium text-fg">{{ formatMoney(usage[p]?.total_cost ?? 0, 2) }}</span>
      <span class="text-fg-muted">· {{ t('apikeys.usage.requests', { n: count(usage[p]?.requests ?? 0) }) }}</span>
    </span>
  </span>
</template>

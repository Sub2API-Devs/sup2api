<script setup lang="ts">
// A key's quota and usage in one cell. With a quota: used / limit over a bar
// that fills as the limits pills do, then today's usage. Without one: the
// usage of today and the last 30 days, or an "unlimited" chip when the caller
// may not read usage (`usage` left out). The hover card has every figure;
// with `usage` a click asks for the usage drawer (`open`).
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SChip, SProgress, STooltip } from '@sub2api/ui'
import type { ApiKey } from '@/api/types'
import { LEVEL_TEXT, usageLevel } from '@/components/limits/limitFigures'
import { formatMoney, formatNumber } from '@/utils/format'
import KeyUsageCell from './KeyUsageCell.vue'
import { usedPercent } from '@/components/limits/limitFigures'
import { quotaOf, usageTone } from './keyLimits'
import { USAGE_PERIODS, type KeyUsage } from './keyUsage'

const props = defineProps<{ apiKey: ApiKey; usage?: KeyUsage }>()
const emit = defineEmits<{ (e: 'open'): void }>()
const { t } = useI18n()
const quota = computed(() => quotaOf(props.apiKey))
const limited = computed(() => quota.value.limit > 0)
const percentClass = computed(() => {
  const level = usageLevel(quota.value.used / quota.value.limit)
  return level === 'ok' ? 'text-fg-muted' : LEVEL_TEXT[level]
})

/** The rows of the hover card. */
const details = computed(() => {
  const { used, limit, remaining } = quota.value
  const rows = limited.value
    ? [
        { key: 'used', label: t('apikeys.quota.usedQuota'), value: `${formatMoney(used, 2)} / ${formatMoney(limit, 2)}` },
        { key: 'remaining', label: t('apikeys.quota.remaining'), value: formatMoney(remaining, 2) }
      ]
    : [
        { key: 'limit', label: t('apikeys.quota.title'), value: t('apikeys.unlimited') },
        { key: 'used', label: t('apikeys.quota.charged'), value: formatMoney(used, 2) }
      ]
  const usage = props.usage
  if (!usage) return rows
  return [
    ...rows,
    ...USAGE_PERIODS.map((p) => ({
      key: p,
      label: t(`apikeys.usage.${p}`),
      value: `${formatMoney(usage[p]?.total_cost ?? 0)} · ${t('apikeys.usage.requests', { n: formatNumber(usage[p]?.requests ?? 0) })}`
    }))
  ]
})
</script>

<template>
  <STooltip variant="card" placement="bottom" class="align-middle text-xs tabular-nums" data-testid="key-quota">
    <component
      :is="usage ? 'button' : 'span'"
      class="inline-flex rounded text-left focus:outline-none focus-visible:ring-2 focus-visible:ring-primary-500/40"
      :class="{ '-mx-1 px-1 hover:bg-surface-2': usage }"
      v-bind="usage ? { type: 'button', 'data-testid': 'open-key-usage' } : { tabindex: 0 }"
      @click="usage && emit('open')"
    >
      <span v-if="limited" class="inline-flex min-w-36 flex-col gap-px leading-[14px]">
        <span class="flex items-baseline justify-between gap-2 whitespace-nowrap">
          <span data-testid="key-quota-figures">
            <span :class="quota.exhausted ? 'font-bold text-red-600 dark:text-red-400' : 'font-medium text-fg'">{{ formatMoney(quota.used, 2) }}</span>
            <span class="text-fg-muted"> / {{ formatMoney(quota.limit, 2) }}</span>
          </span>
          <span :class="percentClass" data-testid="key-quota-percent">{{ usedPercent(quota.used, quota.limit) }}</span>
        </span>
        <SProgress :value="Math.min(quota.used, quota.limit)" :max="quota.limit" :tone="usageTone(quota.used, quota.limit)" />
        <KeyUsageCell v-if="usage" :usage="usage" :periods="['today']" class="!leading-[14px]" />
      </span>
      <KeyUsageCell v-else-if="usage" :usage="usage" />
      <SChip v-else size="xs">{{ t('apikeys.quota.unlimited') }}</SChip>
    </component>
    <template #content>
      <div data-testid="key-quota-detail">
        <dl class="grid grid-cols-[auto_auto] gap-x-6 gap-y-0.5 whitespace-nowrap">
          <template v-for="d in details" :key="d.key">
            <dt class="text-fg-muted">{{ d.label }}</dt>
            <dd class="text-right tabular-nums">{{ d.value }}</dd>
          </template>
        </dl>
        <p v-if="usage" class="mt-1.5 text-xxs leading-4 text-fg-muted">{{ t('apikeys.usage.open') }}</p>
      </div>
    </template>
  </STooltip>
</template>

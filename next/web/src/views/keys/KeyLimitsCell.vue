<script setup lang="ts">
// A key's live concurrency, RPM and TPM against its caps, drawn by the pills
// the account list uses; a key that takes no requests (switched off, expired)
// is muted. The hover card spells the figures out.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { STooltip } from '@sub2api/ui'
import type { ApiKey } from '@/api/types'
import LimitPills from '@/components/limits/LimitPills.vue'
import { FIGURE_COLOR, LEVEL_TEXT, figureTone, type LimitFigure } from '@/components/limits/limitFigures'
import { formatNumber } from '@/utils/format'
import { keyFigures, usedPercent } from './keyLimits'
import { keyState } from './keyState'

const props = defineProps<{ apiKey: ApiKey }>()
const { t } = useI18n()
const inactive = computed(() => ['disabled', 'expired'].includes(keyState(props.apiKey)))
const figures = computed(() => keyFigures(props.apiKey))
const COLUMNS = ['figure', 'used', 'limit', 'share'] as const

/** The share column: percent of the cap, and what being near or at it means for a key in use. */
function share(f: LimitFigure) {
  const tone = figureTone(f)
  if (tone === 'none') return { text: '—', class: 'text-fg-muted' }
  const n = usedPercent(f.used ?? 0, f.limit)
  if (tone === 'ok' || inactive.value) return { text: n, class: '' }
  return { text: t(`apikeys.limits.detail.${tone}`, { n }), class: ['font-semibold', LEVEL_TEXT[tone]] }
}
</script>

<template>
  <STooltip variant="card" placement="bottom" :delay="150" max-width="28rem">
    <span class="inline-flex rounded focus:outline-none focus-visible:ring-2 focus-visible:ring-primary-500/40" tabindex="0" data-testid="key-limits">
      <LimitPills :figures="figures" :muted="inactive" />
    </span>
    <template #content>
      <div class="whitespace-normal" data-testid="key-limits-detail">
        <div class="mb-2 font-semibold">{{ t('apikeys.limits.detail.title', { name: apiKey.name }) }}</div>
        <table class="w-full text-xs tabular-nums">
          <thead class="text-fg-muted">
            <tr>
              <th v-for="c in COLUMNS" :key="c" class="whitespace-nowrap pb-1 pr-4 text-left font-normal last:pr-0">{{ t(`apikeys.limits.detail.${c}`) }}</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="f in figures" :key="f.key" class="border-t border-line" :data-limit-row="f.key">
              <th class="whitespace-nowrap py-1 pr-4 text-left font-medium" :class="FIGURE_COLOR[f.key].fg">{{ t(`apikeys.limits.short.${f.key}`) }}</th>
              <td class="py-1 pr-4">{{ formatNumber(f.used) }}</td>
              <td class="whitespace-nowrap py-1 pr-4">{{ f.limit > 0 ? formatNumber(f.limit) : t('common.unlimited') }}</td>
              <td class="py-1" :class="share(f).class">{{ share(f).text }}</td>
            </tr>
          </tbody>
        </table>
        <p class="mt-2 text-xxs leading-4 text-fg-muted">{{ t('apikeys.limits.detail.hint') }}</p>
      </div>
    </template>
  </STooltip>
</template>

<script setup lang="ts">
// The live concurrency, RPM and TPM of a key or user against its caps, as
// pills; the hover card spells the figures out. `muted` is for one that takes
// no requests: faded, no alarm.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { STooltip } from '@sub2api/ui'
import type { RateLimited } from '@/api/types'
import { formatNumber } from '@/utils/format'
import LimitPills from './LimitPills.vue'
import { FIGURE_COLOR, LEVEL_TEXT, figureTone, rateFigures, usedPercent, type LimitFigure } from './limitFigures'

/** `testid` names the pills; the hover card is `<testid>-detail`. */
const props = defineProps<{ subject: RateLimited; name: string; hint: string; testid: string; muted?: boolean }>()
const { t } = useI18n()
const figures = computed(() => rateFigures(props.subject))
const COLUMNS = ['figure', 'used', 'limit', 'share'] as const

/** The share column: percent of the cap, and what being near or at it means for one in use. */
function share(f: LimitFigure) {
  const tone = figureTone(f)
  if (tone === 'none') return { text: '—', class: 'text-fg-muted' }
  const n = usedPercent(f.used ?? 0, f.limit)
  if (tone === 'ok' || props.muted) return { text: n, class: '' }
  return { text: t(`apikeys.limits.detail.${tone}`, { n }), class: ['font-semibold', LEVEL_TEXT[tone]] }
}
</script>

<template>
  <STooltip variant="card" placement="bottom" :delay="150" max-width="28rem">
    <span class="inline-flex rounded focus:outline-none focus-visible:ring-2 focus-visible:ring-primary-500/40" tabindex="0" :data-testid="testid">
      <LimitPills :figures="figures" :muted="muted" />
    </span>
    <template #content>
      <div class="whitespace-normal" :data-testid="`${testid}-detail`">
        <div class="mb-2 font-semibold">{{ t('apikeys.limits.detail.title', { name }) }}</div>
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
        <p class="mt-2 text-xxs leading-4 text-fg-muted">{{ hint }}</p>
      </div>
    </template>
  </STooltip>
</template>

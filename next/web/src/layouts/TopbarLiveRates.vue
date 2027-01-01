<script setup lang="ts">
// The whole site's concurrency, RPM and TPM in the top bar, on every page; the
// hover card gives the exact figures. Mounted only for holders of
// usage:all:read on a screen of 768px or wider (AppTopbar), so nobody else
// polls. The last figures stay until the next answer; '—' (never 0) stands for
// counters not read.
import { onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { SIcon, STooltip, useAutoRefresh } from '@sub2api/ui'
import { FIGURE_COLOR } from '@/components/limits/limitFigures'
import { formatTokens } from '@/components/stats/stats'
import { LIVE_RATES_POLL_MS, useLiveRatesStore } from '@/stores/liveRates'
import { formatNumber } from '@/utils/format'

const { t } = useI18n()

const FIGURES = [
  { key: 'concurrency', detail: 'inFlight' },
  { key: 'rpm', detail: 'lastMinuteRpm' },
  { key: 'tpm', detail: 'lastMinuteTpm' }
] as const

const liveRates = useLiveRatesStore()
const { refresh } = useAutoRefresh(() => liveRates.refresh(), LIVE_RATES_POLL_MS)
onMounted(() => void refresh())

const formatRate = (v: number | undefined) => (v === undefined ? '—' : formatTokens(v))
</script>

<template>
  <STooltip variant="card" placement="bottom" :delay="150" max-width="22rem" class="shrink-0">
    <span
      class="inline-flex h-7 items-center gap-1.5 whitespace-nowrap rounded-md border border-line bg-surface-2/80 px-2 text-xs font-medium tabular-nums text-fg focus:outline-none focus-visible:ring-2 focus-visible:ring-primary-500/40 dark:bg-dark-800/70 xl:gap-2 xl:px-2.5"
      role="group"
      tabindex="0"
      :aria-label="t('nav.liveRates.label')"
      data-testid="topbar-live-rates"
    >
      <SIcon name="cpu" class="hidden h-3.5 w-3.5 shrink-0 text-violet-600 dark:text-violet-400 xl:block" />
      <template v-for="(f, i) in FIGURES" :key="f.key">
        <span v-if="i" class="h-3 w-px bg-line" aria-hidden="true" />
        <span class="inline-flex items-center gap-1">
          <span class="text-fg-muted">{{ t(`nav.liveRates.${f.key}`) }}</span>
          <span class="font-semibold text-fg" :data-testid="`topbar-live-${f.key}`">{{ formatRate(liveRates.live?.[f.key]) }}</span>
        </span>
      </template>
    </span>
    <template #content>
      <div class="whitespace-normal" data-testid="topbar-live-rates-detail">
        <div class="mb-2 font-semibold">{{ t('nav.liveRates.label') }}</div>
        <dl class="tabular-nums">
          <div v-for="f in FIGURES" :key="f.key" class="flex justify-between gap-6 border-t border-line py-1" :data-live-row="f.key">
            <dt class="font-medium" :class="FIGURE_COLOR[f.key].fg">{{ t(`nav.liveRates.${f.detail}`) }}</dt>
            <dd class="font-semibold">{{ formatNumber(liveRates.live?.[f.key]) }}</dd>
          </div>
        </dl>
        <p v-if="liveRates.loaded && !liveRates.live" class="mt-1 text-warning-700 dark:text-warning-300" data-testid="topbar-live-degraded">{{ t('nav.liveRates.degraded') }}</p>
        <p class="mt-2 text-xxs leading-4 text-fg-muted">{{ t('nav.liveRates.hint') }}</p>
      </div>
    </template>
  </STooltip>
</template>

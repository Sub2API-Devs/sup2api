<script setup lang="ts">
// Figures against their caps as a row of pills, one colour per figure: each is
// "used/cap" with the used share as the pill's fill, or only the usage when
// there is no cap. From 80 % of the cap the text and fill take the level's
// colour and a ring marks the pill. `muted` fades the row and drops the
// levels, for an entity that takes no requests. #after adds to a figure's text.
import { FIGURE_COLOR, LEVEL_TEXT, NEAR_CAP, figureTone, formatLimitFigure, usedShare, type LimitFigure } from './limitFigures'

const props = defineProps<{ figures: LimitFigure[]; muted?: boolean }>()
defineSlots<{ after?: (scope: { figure: LimitFigure }) => unknown }>()

function look(f: LimitFigure) {
  const color = FIGURE_COLOR[f.key]
  const tone = props.muted ? 'none' : figureTone(f)
  if (tone === 'warning' || tone === 'danger') return { pill: [color.bg, LEVEL_TEXT[tone], NEAR_CAP[tone].ring], fill: NEAR_CAP[tone].fill }
  const idle = !props.muted && !f.used && !f.limit
  return { pill: [color.bg, color.fg, idle ? 'opacity-60' : ''], fill: color.fill }
}
</script>

<template>
  <span class="inline-flex items-center gap-1 whitespace-nowrap" :class="{ 'opacity-50': muted }">
    <span
      v-for="f in figures"
      :key="f.key"
      class="relative inline-flex h-5 min-w-7 items-center justify-center overflow-hidden rounded-full px-2 text-xxs tabular-nums"
      :class="look(f).pill"
      :data-limit="f.key"
    >
      <span v-if="f.limit > 0" class="absolute inset-y-0 left-0" :class="look(f).fill" :style="{ width: `${usedShare(f) * 100}%` }" aria-hidden="true" />
      <span class="relative">{{ formatLimitFigure(f) }}<slot name="after" :figure="f" /></span>
    </span>
  </span>
</template>

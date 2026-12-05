<script setup lang="ts">
// A column of links of the protocol flow on a wide screen, stretched to the
// column's width; not drawn on a phone.
import { computed } from 'vue'
import { linkDrawing, type FlowLink } from './flowLayout'

const props = defineProps<{ links: readonly FlowLink[]; height: number }>()
const drawing = computed(() => linkDrawing(props.links, props.height))
</script>

<template>
  <svg class="max-sm:hidden" :viewBox="drawing.viewBox" preserveAspectRatio="none" width="100%" :height="height" fill="none" aria-hidden="true">
    <path
      v-for="p in drawing.paths"
      :key="p.key"
      :d="p.d"
      stroke="currentColor"
      stroke-width="1.5"
      vector-effect="non-scaling-stroke"
      :stroke-dasharray="p.dashed ? '4 3' : undefined"
      :class="p.on ? 'text-primary-500' : 'text-line'"
    />
  </svg>
</template>

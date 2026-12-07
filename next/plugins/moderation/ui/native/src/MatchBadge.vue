<script setup lang="ts">
import { computed } from 'vue'
import { SBadge, type Tone } from '@sub2api/ui'
import { useModHost } from './host'
import type { MatchKind, SimMatch } from './types'

// What decided a record (0.16.0 `match`): the exact block cache, a similar
// blocked text, or the auditors; a similar match only counted (shadow) says
// so. Nothing on older records ('' or absent).
const props = defineProps<{ match?: MatchKind | '' | null; sim?: SimMatch | null }>()
const t = useModHost().t
const TONES: Record<MatchKind, Tone> = { exact: 'info', similar: 'purple', auditor: 'success' }
const kind = computed(() => (props.match && props.match in TONES ? (props.match as MatchKind) : null))
</script>

<template>
  <span v-if="kind" class="mod-inline mod-gap">
    <SBadge :tone="TONES[kind]" size="xs">{{ t(`match.${kind}`) }}</SBadge>
    <SBadge v-if="sim?.action === 'shadow'" tone="gray" size="xs">{{ t('sim.action.shadow') }}</SBadge>
  </span>
</template>

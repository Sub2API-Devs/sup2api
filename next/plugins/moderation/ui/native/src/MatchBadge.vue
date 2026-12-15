<script setup lang="ts">
import { computed } from 'vue'
import { SBadge, type Tone } from '@sub2api/ui'
import { useModHost } from './host'
import type { MatchKind } from './types'

// What decided a record (0.16.0 `match`): the exact block cache or the
// auditors. Nothing on older records ('' or absent).
const props = defineProps<{ match?: MatchKind | '' | null }>()
const t = useModHost().t
const TONES: Record<MatchKind, Tone> = { exact: 'info', auditor: 'success' }
const kind = computed(() => (props.match && props.match in TONES ? (props.match as MatchKind) : null))
</script>

<template>
  <SBadge v-if="kind" :tone="TONES[kind]" size="xs">{{ t(`match.${kind}`) }}</SBadge>
</template>

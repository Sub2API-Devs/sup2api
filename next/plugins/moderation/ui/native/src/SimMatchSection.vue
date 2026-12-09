<script setup lang="ts">
import { computed } from 'vue'
import { SBadge, SDescriptions, SLink, SSectionTitle, type DescItem, type Tone } from '@sub2api/ui'
import { charDiff } from './textDiff'
import { useModHost } from './host'
import type { ModEventDetail } from './types'

// What decided a record by the block cache (0.16.0, GET /events/:id): an
// exact match (the same blocked text, the trace's cache source) or a
// similar one (`sim`: the index entry, its strength, the action - block,
// review band, or shadow: counted only - and the scores), with the source
// record's text against this one as a character diff (`sim_source`). Any
// field may be missing: what is there is shown.
const props = defineProps<{ ev: ModEventDetail }>()
const emit = defineEmits<{ (e: 'open-event', id: number): void }>()
const t = useModHost().t

const sim = computed(() => props.ev.sim ?? null)
const exact = computed(() => props.ev.match === 'exact' && !sim.value)
const actionTone = (a: string | undefined): Tone => (a === 'block' ? 'danger' : a === 'review' ? 'warning' : 'purple')
const known = (key: string, v: string | undefined) => (v ? (['block', 'review', 'shadow', 'auditor', 'confirmed'].includes(v) ? t(`sim.${key}.${v}`) : v) : '')
const score = (v: number | undefined) => (typeof v === 'number' && Number.isFinite(v) ? v.toFixed(2) : '—')

const items = computed<DescItem[]>(() => {
  const s = sim.value
  if (!s) return []
  const list: DescItem[] = [
    { key: 'jaccard', label: t('sim.jaccard'), value: score(s.jaccard) },
    { key: 'containment', label: t('sim.containment'), value: score(s.containment) },
    { key: 'estimate', label: t('sim.estimate'), value: score(s.estimate) },
    { key: 'strength', label: t('sim.strengthLabel'), value: known('strength', s.strength) || '—' }
  ]
  if (s.window !== undefined) list.push({ key: 'window', label: t('sim.window'), value: String(s.window) })
  if (s.entry_id !== undefined) list.push({ key: 'entry', label: t('sim.entry'), value: `#${s.entry_id}` })
  return list
})

/** The source record (sim.source_event_id, else sim_source.event_id). */
const sourceId = computed(() => sim.value?.source_event_id || props.ev.sim_source?.event_id || 0)
const sourceText = computed(() => props.ev.sim_source?.text ?? '')
const text = computed(() => props.ev.text ?? '')
const diff = computed(() => (sourceText.value && text.value ? charDiff(sourceText.value, text.value) : null))
</script>

<template>
  <section v-if="sim" class="mod-sim" data-testid="mod-sim-match">
    <SSectionTitle tag="p">{{ t('sim.title') }}</SSectionTitle>
    <div class="mod-inline mod-gap mod-wrap mod-block">
      <SBadge v-if="sim.action" :tone="actionTone(sim.action)">{{ known('action', sim.action) }}</SBadge>
      <span v-if="sourceId">
        {{ t('sim.source') }}
        <SLink as="button" class="mod-num" @click="emit('open-event', sourceId)">#{{ sourceId }}</SLink>
      </span>
    </div>
    <SDescriptions :items="items" :columns="3" dense />
    <p v-if="sim.reason" class="mod-sub mod-prewrap">{{ sim.reason }}</p>
    <template v-if="diff">
      <p class="mod-sub">{{ t('sim.diffLegend') }}</p>
      <div class="mod-diff" data-testid="mod-sim-diff">
        <template v-for="(p, i) in diff.parts" :key="i">
          <del v-if="p.op === 'del'">{{ p.text }}</del>
          <ins v-else-if="p.op === 'ins'">{{ p.text }}</ins>
          <span v-else>{{ p.text }}</span>
        </template>
      </div>
      <p v-if="diff.truncated" class="mod-sub">{{ t('sim.diffTruncated') }}</p>
    </template>
    <p v-else-if="sourceId" class="mod-sub">{{ t('sim.noSourceText') }}</p>
  </section>
  <section v-else-if="exact" class="mod-sim mod-sim-exact" data-testid="mod-exact-match">
    <SSectionTitle tag="p">{{ t('sim.exactTitle') }}</SSectionTitle>
    <p class="mod-sub">
      {{ t('sim.exactHint') }}
      <template v-if="ev.trace?.cache?.source_request_id">{{ t('sim.exactSource', { id: ev.trace.cache.source_request_id }) }}</template>
    </p>
  </section>
</template>

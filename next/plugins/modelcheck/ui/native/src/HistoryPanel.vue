<script setup lang="ts">
import { ref, watch } from 'vue'
import { SAlert, SBadge, SCode, SDateTime, SDisclosure, SHint, SSpinner } from '@sub2api/ui'
import { errorMessage, fetchHistory, percent, referenceDate, stateTone, unixDate, useMcHost, votesText, type Attempt, type HistoryRun, type RoundTrace } from './host'

// The account tab's "recent verification details": a collapsed section
// that reads GET /history when first opened (and again when `stamp`
// changes while open). Each run (5 per model, newest first) folds open to
// its rounds: the round's vote, the detector's decision and top model, and
// every challenge with each send's outcome, finish reason, diagnostics and
// answer text (behind its own toggle).
const props = defineProps<{ accountId: number; stamp?: number }>()
const t = useMcHost().t

const open = ref(false)
const runs = ref<HistoryRun[]>([])
const loading = ref(false)
const error = ref('')

async function load() {
  const id = props.accountId
  loading.value = true
  try {
    const items = await fetchHistory(id)
    if (props.accountId !== id) return
    runs.value = items
    error.value = ''
  } catch (e) {
    if (props.accountId === id) error.value = errorMessage(e, t('history.loadFailed'))
  } finally {
    if (props.accountId === id) loading.value = false
  }
}
watch(
  () => [open.value, props.accountId, props.stamp] as const,
  ([isOpen]) => {
    if (isOpen) void load()
  }
)

const roundTop = (r: RoundTrace) =>
  r.top_model ? t('history.top', { model: r.top_model, p: r.top_probability == null ? t('history.noProbability') : percent(r.top_probability) }) : ''

/** Whether the answer kept is the start of a longer one (text_bytes counts UTF-8 bytes). */
const clipped = (a: Attempt) => a.text_bytes > new TextEncoder().encode(a.text).length

/** One send in a line: its outcome, finish reason, numbers and tokens. */
function attemptLine(a: Attempt): string {
  const parts: string[] = []
  if (a.error_code || a.error) parts.push([a.status ? `HTTP ${a.status}` : '', a.error_code, a.error].filter(Boolean).join(' '))
  if (a.diagnostic) {
    parts.push(t(a.diagnostic.accepted ? 'history.accepted' : 'history.refused'))
    parts.push(t('history.parsed', { p: a.diagnostic.parsed_numbers, min: a.diagnostic.minimum_numbers }))
  }
  if (a.finish_reason) parts.push(t('history.finish', { v: a.finish_reason }))
  if (a.input_tokens || a.output_tokens) parts.push(t('history.tokens', { i: a.input_tokens ?? 0, o: a.output_tokens ?? 0 }))
  return parts.join(' · ')
}
</script>

<template>
  <SDisclosure v-model:open="open" variant="section" class="mc-block" :label="t('history.title')" :description="t('history.description')" data-testid="mc-history">
    <SSpinner v-if="loading && !runs.length" />
    <SAlert v-else-if="error" tone="danger">{{ error }}</SAlert>
    <SHint v-else-if="!runs.length" size="xs">{{ t('history.empty') }}</SHint>
    <div v-else class="mc-history">
      <SDisclosure v-for="run in runs" :key="run.id" variant="section" class="mc-history-run" data-testid="mc-history-run">
        <template #title>
          <span class="mc-history-head">
            <span class="mc-mono">{{ run.model }}</span>
            <SBadge :tone="stateTone(run.state)" size="xs" dot>{{ t(`state.${run.state}`) }}</SBadge>
            <SDateTime :value="unixDate(run.checked_at)" mode="relative" />
            <span v-if="votesText(run.state, run.summary?.votes)" class="mc-muted">{{ votesText(run.state, run.summary?.votes) }}</span>
            <span v-if="run.reference_built_at" class="mc-muted" :title="run.reference_built_at">{{ t('status.reference', { v: referenceDate(run.reference_built_at) }) }}</span>
          </span>
        </template>
        <SHint v-if="run.summary?.message" size="xs" tone="warning">{{ run.summary.message }}</SHint>
        <div v-for="(round, ri) in run.rounds ?? []" :key="ri" class="mc-history-round">
          <div class="mc-history-head">
            <b>{{ t('history.round', { n: ri + 1 }) }}</b>
            <SBadge :tone="stateTone(round.vote)" size="xs">{{ t(`history.vote.${round.vote}`) }}</SBadge>
            <span v-if="round.analysis" class="mc-muted">{{ t(`history.analysis.${round.analysis}`) }}</span>
            <span v-if="roundTop(round)" class="mc-mono">{{ roundTop(round) }}</span>
          </div>
          <SHint v-if="round.error" size="xs" tone="warning">{{ round.error }}</SHint>
          <div v-for="(sample, si) in round.samples ?? []" :key="si" class="mc-history-sample">
            <div class="mc-history-head">
              <span>{{ t('history.sample', { n: si + 1, count: sample.expected_count }) }}</span>
              <span class="mc-muted">{{ t('history.attempts', { n: sample.attempts?.length ?? 0 }) }}</span>
            </div>
            <div v-for="(a, ai) in sample.attempts ?? []" :key="ai" class="mc-history-attempt">
              <span class="mc-muted">{{ t('history.attempt', { n: ai + 1 }) }}</span>
              <span>{{ attemptLine(a) }}</span>
              <SDisclosure v-if="a.text" :label="t('history.answer')">
                <SHint v-if="clipped(a)" size="xs">{{ t('history.truncated', { n: a.text_bytes }) }}</SHint>
                <SCode class="mc-history-text" :text="a.text" />
              </SDisclosure>
            </div>
          </div>
        </div>
      </SDisclosure>
    </div>
  </SDisclosure>
</template>

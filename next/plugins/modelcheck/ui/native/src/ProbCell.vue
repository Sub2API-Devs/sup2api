<script setup lang="ts">
import { computed } from 'vue'
import { SHint, SProgress } from '@sub2api/ui'
import { candidatesText, percent, useMcHost, type Result } from './host'

// The "highest-probability model & probability" cell of the result tables:
// the top model, a bar and its probability, and the Top-3 candidates under
// it; a failed check shows its message, a check not run yet a short note.
const props = defineProps<{ row: Pick<Result, 'state' | 'top_model' | 'top_probability' | 'top_candidates' | 'message' | 'probability_status'> }>()
const t = useMcHost().t

const tone = computed(() => (props.row.state === 'mismatched' ? 'danger' : props.row.state === 'matched' ? 'success' : 'neutral'))
const top3 = computed(() => candidatesText(props.row.top_candidates))
</script>

<template>
  <SHint v-if="row.state === 'error'" inline size="xs" tone="warning" class="mc-msg">{{ row.message || t('state.error') }}</SHint>
  <div v-else-if="row.top_model" class="mc-top">
    <div class="mc-top-line">
      <span class="mc-mono mc-top-model" :title="row.top_model">{{ row.top_model }}</span>
      <SProgress class="mc-bar" :value="row.top_probability * 100" :tone="tone" />
      <span class="mc-num">{{ percent(row.top_probability) }}</span>
      <SHint v-if="row.probability_status === 'uncalibrated'" inline size="xs">{{ t('status.uncalibrated') }}</SHint>
    </div>
    <div v-if="top3" class="mc-sub mc-mono">{{ t('status.top3', { list: top3 }) }}</div>
  </div>
  <span v-else class="mc-muted">{{ t(row.state === 'running' ? 'status.running' : 'status.notRun') }}</span>
</template>

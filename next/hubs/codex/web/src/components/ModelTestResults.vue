<script setup lang="ts">
import { probeErrorCode, probeStatusCode, type Probe, type ProbeState, type TagType } from '@subhub/web-kit'
import type { GptAccount, TestAccountResult } from '@/api/types'
import { describeError, localizeBilingualMessage, t } from '@/kit'
import { formatAccountLabel } from '@/utils/format'
import { formatTransportMeta } from '@/utils/models'

/** Progress and answers of a model test. */
type CodexProbe = Probe<GptAccount, TestAccountResult>

const props = defineProps<{ probes: CodexProbe[] }>()

const asProbe = (row: unknown): CodexProbe => row as CodexProbe
const count = (state: ProbeState): number => props.probes.filter((probe) => probe.state === state).length

const STATE_TAGS: Record<ProbeState, { type: TagType; effect: 'light' | 'plain' }> = {
  queued: { type: 'info', effect: 'plain' },
  running: { type: 'primary', effect: 'light' },
  success: { type: 'success', effect: 'light' },
  failed: { type: 'danger', effect: 'light' },
  stopped: { type: 'info', effect: 'plain' }
}

function stateLabel(probe: CodexProbe): string {
  if (probe.state === 'queued') return t('modelTest.stateQueued')
  if (probe.state === 'running') return t('modelTest.stateRunning')
  if (probe.state === 'success') return t('modelTest.stateSuccess')
  if (probe.state === 'stopped') return t('modelTest.stateCancelled')
  const status = probeStatusCode(probe)
  return status ? t('modelTest.stateFailedHttp', { status }) : t('modelTest.stateFailed')
}

function hasModelMismatch(probe: CodexProbe): boolean {
  const answered = (probe.result?.response_model ?? '').trim()
  return Boolean(answered && answered !== probe.model)
}

/** Latency and token counts, as far as the answer has them. */
function metrics(result?: TestAccountResult): string[] {
  if (!result) return []
  const { latency_ms: latency, input_tokens: input, output_tokens: output, reasoning_tokens: reasoning } = result
  const hasTokens = [input, output, reasoning].some((value) => value !== undefined)
  return [
    latency === undefined ? '' : `${latency} ms`,
    hasTokens ? `In ${input ?? 0} / Out ${output ?? 0} / R ${reasoning ?? 0}` : ''
  ].filter(Boolean)
}

// Evaluated at render time so error details follow a language switch.
function formatFailedDetail(probe: CodexProbe): string {
  if (probe.error !== undefined) return describeError(probe.error, 'modelTest.requestExceptionFallback')
  return localizeBilingualMessage(probe.result?.message ?? '') || t('modelTest.probeFailedFallback')
}
</script>

<template>
  <div class="cxh-probe-section" data-testid="probe-section">
    <div class="cxh-summary-bar" data-testid="probe-summary">
      <span>{{ t('modelTest.summaryTotal') }} <strong>{{ probes.length }}</strong>{{ t('modelTest.summaryTotalUnit') ? ` ${t('modelTest.summaryTotalUnit')}` : '' }}</span>
      <span class="cxh-sep"> · </span>
      <span class="is-running">{{ t('modelTest.summaryRunning') }} <strong>{{ count('running') }}</strong></span>
      <span class="cxh-sep"> · </span>
      <span class="is-ok">{{ t('modelTest.summaryAvailable') }} <strong>{{ count('success') }}</strong></span>
      <span class="cxh-sep"> · </span>
      <span class="is-fail">{{ t('modelTest.summaryUnavailable') }} <strong>{{ count('failed') }}</strong></span>
      <template v-if="count('stopped') > 0">
        <span class="cxh-sep"> · </span>
        <span class="is-muted">{{ t('modelTest.summaryStopped') }} <strong>{{ count('stopped') }}</strong></span>
      </template>
    </div>

    <el-table
      :data="probes"
      row-key="key"
      size="small"
      stripe
      max-height="360"
      class="cxh-probe-table"
    >
      <el-table-column :label="t('modelTest.colAccount')" width="130">
        <template #default="{ row }">
          <div class="cxh-probe-acc">
            <span class="cxh-mono cxh-id-chip">#{{ asProbe(row).account.id }}</span>
            <span class="cxh-acc-email">{{ formatAccountLabel(asProbe(row).account) }}</span>
          </div>
        </template>
      </el-table-column>

      <el-table-column :label="t('modelTest.colModel')" width="170">
        <template #default="{ row }">
          <div class="cxh-model-cell">
            <span class="cxh-mono cxh-req-model">{{ asProbe(row).model }}</span>
            <el-tag
              v-if="hasModelMismatch(asProbe(row))"
              size="small"
              type="warning"
              effect="light"
              class="cxh-mono"
            >
              -&gt; {{ asProbe(row).result?.response_model }}
            </el-tag>
          </div>
        </template>
      </el-table-column>

      <el-table-column :label="t('modelTest.colTransport')" width="100">
        <template #default="{ row }">
          <el-tag
            v-if="formatTransportMeta(asProbe(row).result?.transport)"
            size="small"
            :type="formatTransportMeta(asProbe(row).result?.transport)!.type"
            effect="plain"
            class="cxh-mono"
          >
            {{ formatTransportMeta(asProbe(row).result?.transport)!.label }}
          </el-tag>
          <span v-else class="cxh-muted-text">—</span>
        </template>
      </el-table-column>

      <el-table-column :label="t('modelTest.colResult')" width="175">
        <template #default="{ row }">
          <el-tag size="small" :type="STATE_TAGS[asProbe(row).state].type" :effect="STATE_TAGS[asProbe(row).state].effect">
            {{ stateLabel(asProbe(row)) }}
          </el-tag>
        </template>
      </el-table-column>

      <el-table-column :label="t('modelTest.colMetrics')" width="165">
        <template #default="{ row }">
          <div v-if="metrics(asProbe(row).result).length > 0" class="cxh-metrics-cell cxh-mono">
            <span v-for="line in metrics(asProbe(row).result)" :key="line">{{ line }}</span>
          </div>
          <span v-else class="cxh-muted-text">—</span>
        </template>
      </el-table-column>

      <el-table-column :label="t('modelTest.colDetail')" min-width="260">
        <template #default="{ row }">
          <div v-if="asProbe(row).state === 'success'" class="cxh-output-ok cxh-mono">
            {{ asProbe(row).result?.output_text || asProbe(row).result?.message || 'OK' }}
          </div>
          <div v-else-if="asProbe(row).state === 'failed'" class="cxh-output-err">
            <code v-if="probeErrorCode(asProbe(row))" class="cxh-err-code cxh-mono">
              [{{ probeErrorCode(asProbe(row)) }}]
            </code>
            <span>{{ formatFailedDetail(asProbe(row)) }}</span>
          </div>
          <span v-else class="cxh-muted-text">
            {{ asProbe(row).state === 'running' ? t('modelTest.probeRunningDetail') : '—' }}
          </span>
        </template>
      </el-table-column>
    </el-table>
  </div>
</template>

<style scoped>
.cxh-probe-section {
  margin-top: 8px;
  border-top: 1px solid var(--cxh-border);
  padding-top: 12px;
}

.cxh-summary-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  font-size: 13px;
  padding: 8px 12px;
  border-radius: 6px;
  background: var(--cxh-surface-muted);
  color: var(--cxh-text-secondary);
  margin-bottom: 10px;
}

.cxh-summary-bar .is-running {
  color: var(--cxh-accent-text);
}

.cxh-summary-bar .is-ok {
  color: var(--cxh-success-text);
}

.cxh-summary-bar .is-fail {
  color: var(--cxh-danger-text);
}

.cxh-summary-bar .is-muted {
  color: var(--cxh-muted);
}

.cxh-sep {
  color: var(--cxh-subtle);
}

.cxh-probe-acc {
  display: flex;
  align-items: center;
  gap: 5px;
}

.cxh-id-chip {
  font-size: 12px;
  color: var(--cxh-muted);
}

.cxh-acc-email {
  font-size: 12.5px;
  color: var(--cxh-text);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.cxh-model-cell {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.cxh-req-model {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--cxh-text);
}

.cxh-metrics-cell {
  font-size: 12px;
  color: var(--cxh-text-secondary);
  display: flex;
  flex-direction: column;
}

.cxh-output-ok {
  font-size: 12px;
  color: var(--cxh-success-text);
  word-break: break-word;
}

.cxh-output-err {
  font-size: 12px;
  color: var(--cxh-danger-text);
  word-break: break-word;
}

.cxh-err-code {
  margin-right: 4px;
  color: var(--cxh-danger-text);
}
</style>

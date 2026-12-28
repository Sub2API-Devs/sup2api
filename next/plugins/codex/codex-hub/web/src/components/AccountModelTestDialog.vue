<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { HubApiError, describeError } from '@/api/client'
import { testAccountLiveness } from '@/api/hub'
import type {
  GptAccount,
  NativeTestTransport,
  TestAccountPayload,
  TestAccountResult
} from '@/api/types'
import { formatPlanLabel, formatStatusMeta, planTagType } from '@/utils/format'
import { localizeBilingualMessage, usePreferences } from '@/composables/usePreferences'
import {
  DEFAULT_TEST_MODEL,
  DEFAULT_TEST_PROMPT,
  OFFICIAL_CODEX_MODELS,
  formatTransportMeta,
  getModelPresetGroups,
  getNativeTransportOptions,
  matchesModelPreset,
  normalizeModelSelection
} from '@/utils/models'
import { summarizeClientIdentity } from '@/utils/presets'

export type ProbeRowState = 'queued' | 'running' | 'success' | 'failed' | 'cancelled'

export interface ProbeRow {
  key: string
  accountId: number
  accountLabel: string
  requestedModel: string
  state: ProbeRowState
  result: TestAccountResult | null
  error?: unknown
}

const BATCH_ACCOUNT_CONCURRENCY = 3

const props = withDefaults(
  defineProps<{
    visible: boolean
    account: GptAccount | null
    accounts?: GptAccount[]
  }>(),
  {
    accounts: () => []
  }
)

const emit = defineEmits<{
  (e: 'update:visible', val: boolean): void
  (e: 'completed'): void
}>()

const selectedAccountIds = ref<number[]>([])
const selectedModels = ref<string[]>([DEFAULT_TEST_MODEL])
const transport = ref<NativeTestTransport>('auto')
const prompt = ref<string>(DEFAULT_TEST_PROMPT)

const running = ref(false)
const stopRequested = ref(false)
const probeRows = ref<ProbeRow[]>([])

let activeRunToken = 0

const { t } = usePreferences()

const isBatchMode = computed(() => props.account === null)
const availableAccounts = computed(() => props.accounts ?? [])
const modelPresetGroups = computed(() => getModelPresetGroups())
const nativeTransportOptions = computed(() => getNativeTransportOptions())

const dialogTitle = computed(() => {
  if (props.account) {
    const label = props.account.email || props.account.name || `#${props.account.id}`
    return t('modelTest.singleTitle', { id: props.account.id, name: label })
  }
  return t('modelTest.batchTitle')
})

const modelOptions = computed(() =>
  normalizeModelSelection([...OFFICIAL_CODEX_MODELS, ...selectedModels.value])
)

const summary = computed(() => {
  let runningCount = 0
  let availableCount = 0
  let unavailableCount = 0
  let cancelledCount = 0
  for (const r of probeRows.value) {
    if (r.state === 'running') runningCount += 1
    else if (r.state === 'success') availableCount += 1
    else if (r.state === 'failed') unavailableCount += 1
    else if (r.state === 'cancelled') cancelledCount += 1
  }
  return {
    total: probeRows.value.length,
    running: runningCount,
    available: availableCount,
    unavailable: unavailableCount,
    cancelled: cancelledCount
  }
})

function cancelInFlightRuns() {
  activeRunToken += 1
  running.value = false
  stopRequested.value = false
}

function initDialogState() {
  cancelInFlightRuns()
  probeRows.value = []
  selectedModels.value = [DEFAULT_TEST_MODEL]
  transport.value = 'auto'
  prompt.value = DEFAULT_TEST_PROMPT
  if (props.account === null) {
    selectedAccountIds.value = availableAccounts.value
      .filter((acc) => acc.status === 'active')
      .map((acc) => acc.id)
  } else {
    selectedAccountIds.value = [props.account.id]
  }
}

watch(
  () => [props.visible, props.account?.id] as const,
  ([vis]) => {
    if (vis) {
      initDialogState()
    } else {
      cancelInFlightRuns()
    }
  },
  { immediate: true }
)

onBeforeUnmount(() => {
  cancelInFlightRuns()
})

const asProbe = (row: unknown): ProbeRow => row as ProbeRow

function formatAccountOptionLabel(acc: GptAccount): string {
  const title = acc.email || acc.name || acc.chatgpt_account_id || t('common.unnamedAccount')
  const plan = formatPlanLabel(acc.plan_type)
  const status = formatStatusMeta(acc.status).label
  return `#${acc.id} ${title} (${plan} · ${status})`
}

function selectAllAccounts() {
  selectedAccountIds.value = availableAccounts.value.map((acc) => acc.id)
}

function selectActiveAccounts() {
  selectedAccountIds.value = availableAccounts.value
    .filter((acc) => acc.status === 'active')
    .map((acc) => acc.id)
}

function applyModelPreset(models: readonly string[]) {
  selectedModels.value = [...models]
}

function resolveTargetAccounts(): GptAccount[] {
  if (props.account) return [props.account]
  const idSet = new Set(selectedAccountIds.value)
  return availableAccounts.value.filter((acc) => idSet.has(acc.id))
}

function hasModelMismatch(row: ProbeRow): boolean {
  const resp = (row.result?.response_model ?? '').trim()
  return Boolean(resp && resp !== row.requestedModel)
}

function formatFailedLabel(res: TestAccountResult | null): string {
  return typeof res?.status_code === 'number' && res.status_code > 0
    ? t('modelTest.stateFailedHttp', { status: res.status_code })
    : t('modelTest.stateFailed')
}

function formatLatencyAndTokens(res: TestAccountResult | null): {
  latency: string
  tokens: string
} {
  const latency = typeof res?.latency_ms === 'number' ? `${res.latency_ms} ms` : ''
  const hasTokens =
    res !== null &&
    (typeof res.input_tokens === 'number' ||
      typeof res.output_tokens === 'number' ||
      typeof res.reasoning_tokens === 'number')
  const tokens =
    hasTokens && res
      ? `In ${res.input_tokens ?? 0} / Out ${res.output_tokens ?? 0} / R ${res.reasoning_tokens ?? 0}`
      : ''
  return { latency, tokens }
}

// Evaluated at render time so error details follow a language switch.
function formatFailedDetail(row: ProbeRow): string {
  if (row.error !== undefined) return describeError(row.error, 'modelTest.requestExceptionFallback')
  return localizeBilingualMessage(row.result?.message ?? '') || t('modelTest.probeFailedFallback')
}

async function executeSingleProbe(
  row: ProbeRow,
  reqTransport: NativeTestTransport,
  reqPrompt: string,
  runToken: number
): Promise<void> {
  const payload: TestAccountPayload = {
    model: row.requestedModel,
    transport: reqTransport
  }
  if (reqPrompt) {
    payload.prompt = reqPrompt
  }

  try {
    const res = await testAccountLiveness(row.accountId, payload, true)
    if (runToken !== activeRunToken) return
    row.result = res
    row.state = res.ok ? 'success' : 'failed'
  } catch (err) {
    if (runToken !== activeRunToken) return
    const isApiErr = err instanceof HubApiError
    row.result = {
      ok: false,
      status: 'error',
      status_code: isApiErr && err.status > 0 ? err.status : undefined,
      model: row.requestedModel,
      error_code: isApiErr ? err.code : 'request_failed'
    }
    row.error = err
    row.state = 'failed'
  }
}

async function startProbeRun() {
  if (running.value) return

  const targets = resolveTargetAccounts()
  if (targets.length === 0) {
    ElMessage.warning(t('modelTest.selectAccountWarn'))
    return
  }

  const models = normalizeModelSelection(selectedModels.value)
  if (models.length === 0) {
    ElMessage.warning(t('modelTest.selectModelWarn'))
    return
  }

  const runToken = ++activeRunToken
  const reqTransport = transport.value
  const reqPrompt = prompt.value.trim()

  const initialRows: ProbeRow[] = []
  for (const acc of targets) {
    const label = acc.email || acc.name || acc.chatgpt_account_id
    for (const model of models) {
      initialRows.push({
        key: `${acc.id}:${model}`,
        accountId: acc.id,
        accountLabel: label,
        requestedModel: model,
        state: 'queued',
        result: null
      })
    }
  }
  probeRows.value = initialRows

  const rowsByAccount = new Map<number, ProbeRow[]>()
  for (const row of probeRows.value) {
    const bucket = rowsByAccount.get(row.accountId)
    if (bucket) bucket.push(row)
    else rowsByAccount.set(row.accountId, [row])
  }

  stopRequested.value = false
  running.value = true

  let cursor = 0
  const workerCount = Math.min(BATCH_ACCOUNT_CONCURRENCY, targets.length)

  async function runAccountWorker() {
    while (cursor < targets.length) {
      const acc = targets[cursor++]
      if (!acc) break
      const accountRows = rowsByAccount.get(acc.id) ?? []
      // Strictly serial per-account turn execution (never parallel turns on one account)
      for (const row of accountRows) {
        if (runToken !== activeRunToken || stopRequested.value || row.state === 'cancelled') {
          if (row.state === 'queued') row.state = 'cancelled'
          continue
        }
        row.state = 'running'
        await executeSingleProbe(row, reqTransport, reqPrompt, runToken)
      }
    }
  }

  try {
    await Promise.all(Array.from({ length: workerCount }, () => runAccountWorker()))
  } finally {
    if (runToken === activeRunToken) {
      running.value = false
      stopRequested.value = false
      emit('completed')
    }
  }
}

function handleStopRun() {
  if (!running.value) return
  stopRequested.value = true
  for (const row of probeRows.value) {
    if (row.state === 'queued') {
      row.state = 'cancelled'
    }
  }
}

function handleClose() {
  emit('update:visible', false)
}
</script>

<template>
  <el-dialog
    :model-value="visible"
    :title="dialogTitle"
    width="min(1080px, 94vw)"
    destroy-on-close
    @update:model-value="(v: boolean) => emit('update:visible', v)"
  >
    <div v-if="account" class="cxh-account-banner" data-testid="single-account-banner">
      <div class="cxh-banner-primary">
        <span class="cxh-mono cxh-banner-id">#{{ account.id }}</span>
        <span class="cxh-banner-email">
          {{ account.email || account.name || account.chatgpt_account_id || t('common.unnamedAccount') }}
        </span>
        <el-tag size="small" :type="planTagType(account.plan_type)" effect="light">
          {{ formatPlanLabel(account.plan_type) }}
        </el-tag>
        <el-tag size="small" :type="formatStatusMeta(account.status).type">
          {{ formatStatusMeta(account.status).label }}
        </el-tag>
      </div>
      <div class="cxh-banner-meta">
        <span>
          {{ t('modelTest.proxyPrefix') }}<code class="cxh-mono">{{ account.proxy_display || t('common.direct') }}</code>
        </span>
        <span class="cxh-sep"> · </span>
        <span>
          {{ t('modelTest.identityPrefix') }}<strong>{{
            summarizeClientIdentity(account.originator, account.user_agent).badge
          }}</strong>
        </span>
      </div>
    </div>

    <div v-else-if="isBatchMode" class="cxh-batch-accounts-box" data-testid="batch-accounts-box">
      <div class="cxh-batch-header">
        <span class="cxh-field-title">
          {{
            t('modelTest.batchTargetTitle', {
              selected: selectedAccountIds.length,
              total: availableAccounts.length,
              concurrency: BATCH_ACCOUNT_CONCURRENCY
            })
          }}
        </span>
        <div class="cxh-batch-quick-btns">
          <el-button
            size="small"
            link
            type="primary"
            :disabled="running"
            data-testid="btn-select-all-accounts"
            @click="selectAllAccounts"
          >
            {{ t('modelTest.selectAllPage') }}
          </el-button>
          <el-button
            size="small"
            link
            type="primary"
            :disabled="running"
            data-testid="btn-select-active-accounts"
            @click="selectActiveAccounts"
          >
            {{ t('modelTest.selectActiveOnly') }}
          </el-button>
          <el-button
            size="small"
            link
            type="info"
            :disabled="running"
            data-testid="btn-clear-accounts"
            @click="selectedAccountIds = []"
          >
            {{ t('common.clear') }}
          </el-button>
        </div>
      </div>

      <el-select
        v-model="selectedAccountIds"
        multiple
        filterable
        collapse-tags
        collapse-tags-tooltip
        :max-collapse-tags="4"
        :disabled="running"
        :placeholder="t('modelTest.selectPlaceholder')"
        style="width: 100%"
        data-testid="batch-account-select"
      >
        <el-option
          v-for="acc in availableAccounts"
          :key="acc.id"
          :value="acc.id"
          :label="formatAccountOptionLabel(acc)"
        />
      </el-select>
    </div>

    <el-form label-position="top" class="cxh-test-config-form">
      <el-form-item :label="t('modelTest.modelsFormLabel')">
        <el-select
          v-model="selectedModels"
          multiple
          filterable
          allow-create
          default-first-option
          collapse-tags-tooltip
          :disabled="running"
          :placeholder="t('modelTest.modelsPlaceholder')"
          style="width: 100%"
          data-testid="model-select"
        >
          <el-option v-for="m in modelOptions" :key="m" :label="m" :value="m" />
        </el-select>

        <div class="cxh-preset-row">
          <span class="cxh-preset-label">{{ t('modelTest.quickPresetLabel') }}</span>
          <el-button
            v-for="group in modelPresetGroups"
            :key="group.key"
            size="small"
            :type="matchesModelPreset(selectedModels, group.models) ? 'primary' : ''"
            :plain="matchesModelPreset(selectedModels, group.models)"
            :disabled="running"
            :data-testid="`preset-${group.key}`"
            @click="applyModelPreset(group.models)"
          >
            {{ group.label }}
          </el-button>
        </div>
      </el-form-item>

      <div class="cxh-config-grid">
        <el-form-item :label="t('modelTest.transportLabel')">
          <el-radio-group
            v-model="transport"
            size="small"
            :disabled="running"
            data-testid="transport-group"
          >
            <el-radio-button
              v-for="opt in nativeTransportOptions"
              :key="opt.value"
              :value="opt.value"
            >
              {{ opt.label }}
            </el-radio-button>
          </el-radio-group>
          <div class="cxh-transport-note">
            {{ t('modelTest.transportNote') }}
          </div>
        </el-form-item>

        <el-form-item :label="t('modelTest.promptLabel')">
          <el-input
            v-model="prompt"
            :disabled="running"
            clearable
            :placeholder="t('modelTest.promptPlaceholder')"
            data-testid="prompt-input"
          />
        </el-form-item>
      </div>
    </el-form>

    <div v-if="probeRows.length > 0" class="cxh-probe-section" data-testid="probe-section">
      <div class="cxh-summary-bar" data-testid="probe-summary">
        <span>{{ t('modelTest.summaryTotal') }} <strong>{{ summary.total }}</strong>{{ t('modelTest.summaryTotalUnit') ? ` ${t('modelTest.summaryTotalUnit')}` : '' }}</span>
        <span class="cxh-sep"> · </span>
        <span class="is-running">{{ t('modelTest.summaryRunning') }} <strong>{{ summary.running }}</strong></span>
        <span class="cxh-sep"> · </span>
        <span class="is-ok">{{ t('modelTest.summaryAvailable') }} <strong>{{ summary.available }}</strong></span>
        <span class="cxh-sep"> · </span>
        <span class="is-fail">{{ t('modelTest.summaryUnavailable') }} <strong>{{ summary.unavailable }}</strong></span>
        <template v-if="summary.cancelled > 0">
          <span class="cxh-sep"> · </span>
          <span class="is-muted">{{ t('modelTest.summaryStopped') }} <strong>{{ summary.cancelled }}</strong></span>
        </template>
      </div>

      <el-table
        :data="probeRows"
        row-key="key"
        size="small"
        stripe
        max-height="360"
        class="cxh-probe-table"
      >
        <el-table-column :label="t('modelTest.colAccount')" min-width="150">
          <template #default="{ row }">
            <div class="cxh-probe-acc">
              <span class="cxh-mono cxh-id-chip">#{{ asProbe(row).accountId }}</span>
              <span class="cxh-acc-email">{{ asProbe(row).accountLabel || t('common.unnamedAccount') }}</span>
            </div>
          </template>
        </el-table-column>

        <el-table-column :label="t('modelTest.colModel')" min-width="180">
          <template #default="{ row }">
            <div class="cxh-model-cell">
              <span class="cxh-mono cxh-req-model">{{ asProbe(row).requestedModel }}</span>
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

        <el-table-column :label="t('modelTest.colTransport')" width="110">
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

        <el-table-column :label="t('modelTest.colResult')" width="190">
          <template #default="{ row }">
            <el-tag v-if="asProbe(row).state === 'queued'" size="small" type="info" effect="plain">
              {{ t('modelTest.stateQueued') }}
            </el-tag>
            <el-tag
              v-else-if="asProbe(row).state === 'running'"
              size="small"
              type="primary"
              effect="light"
            >
              {{ t('modelTest.stateRunning') }}
            </el-tag>
            <el-tag
              v-else-if="asProbe(row).state === 'cancelled'"
              size="small"
              type="info"
              effect="plain"
            >
              {{ t('modelTest.stateCancelled') }}
            </el-tag>
            <el-tag v-else-if="asProbe(row).state === 'success'" size="small" type="success">
              {{ t('modelTest.stateSuccess') }}
            </el-tag>
            <el-tag v-else size="small" type="danger">
              {{ formatFailedLabel(asProbe(row).result) }}
            </el-tag>
          </template>
        </el-table-column>

        <el-table-column :label="t('modelTest.colMetrics')" min-width="195">
          <template #default="{ row }">
            <div
              v-if="
                formatLatencyAndTokens(asProbe(row).result).latency ||
                formatLatencyAndTokens(asProbe(row).result).tokens
              "
              class="cxh-metrics-cell cxh-mono"
            >
              <span v-if="formatLatencyAndTokens(asProbe(row).result).latency">
                {{ formatLatencyAndTokens(asProbe(row).result).latency }}
              </span>
              <span
                v-if="
                  formatLatencyAndTokens(asProbe(row).result).latency &&
                  formatLatencyAndTokens(asProbe(row).result).tokens
                "
                class="cxh-sep"
              > · </span>
              <span
                v-if="formatLatencyAndTokens(asProbe(row).result).tokens"
                class="cxh-token-text"
              >
                {{ formatLatencyAndTokens(asProbe(row).result).tokens }}
              </span>
            </div>
            <span v-else class="cxh-muted-text">—</span>
          </template>
        </el-table-column>

        <el-table-column :label="t('modelTest.colDetail')" min-width="200">
          <template #default="{ row }">
            <div v-if="asProbe(row).state === 'success'" class="cxh-output-ok cxh-mono">
              {{ asProbe(row).result?.output_text || asProbe(row).result?.message || 'OK' }}
            </div>
            <div v-else-if="asProbe(row).state === 'failed'" class="cxh-output-err">
              <code v-if="asProbe(row).result?.error_code" class="cxh-err-code cxh-mono">
                [{{ asProbe(row).result?.error_code }}]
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

    <template #footer>
      <div class="cxh-dialog-footer">
        <el-button @click="handleClose">{{ t('common.close') }}</el-button>
        <el-button
          v-if="running"
          type="danger"
          plain
          :disabled="stopRequested"
          data-testid="btn-stop-test"
          @click="handleStopRun"
        >
          {{ stopRequested ? t('modelTest.stoppingBtn') : t('modelTest.stopBtn') }}
        </el-button>
        <el-button
          type="primary"
          :loading="running"
          :disabled="running"
          data-testid="btn-start-test"
          @click="startProbeRun"
        >
          {{ running ? t('modelTest.runningBtn') : t('modelTest.startBtn') }}
        </el-button>
      </div>
    </template>
  </el-dialog>
</template>

<style scoped>
.cxh-account-banner,
.cxh-batch-accounts-box {
  padding: 10px 14px;
  border-radius: 8px;
  background: var(--cxh-surface-soft);
  border: 1px solid var(--cxh-border);
  margin-bottom: 14px;
}

.cxh-banner-primary {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.cxh-banner-id {
  font-size: 12.5px;
  color: var(--cxh-muted);
}

.cxh-banner-email {
  font-weight: 600;
  color: var(--cxh-text);
  font-size: 13.5px;
}

.cxh-banner-meta {
  margin-top: 6px;
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  font-size: 12px;
  color: var(--cxh-text-secondary);
}

.cxh-batch-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
  margin-bottom: 8px;
}

.cxh-field-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--cxh-text-secondary);
}

.cxh-batch-quick-btns {
  display: flex;
  align-items: center;
  gap: 6px;
}

.cxh-test-config-form :deep(.el-form-item) {
  margin-bottom: 12px;
}

.cxh-preset-row {
  margin-top: 8px;
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.cxh-preset-label {
  font-size: 12px;
  color: var(--cxh-muted);
}

.cxh-config-grid {
  display: grid;
  grid-template-columns: 1.45fr 1fr;
  gap: 16px;
}

.cxh-transport-note {
  margin-top: 6px;
  font-size: 11.5px;
  line-height: 1.45;
  color: var(--cxh-muted);
}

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
  align-items: center;
  gap: 5px;
  flex-wrap: wrap;
}

.cxh-token-text {
  color: var(--cxh-muted);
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

.cxh-dialog-footer {
  display: flex;
  justify-content: flex-end;
  align-items: center;
  gap: 8px;
}

@media (max-width: 768px) {
  .cxh-config-grid {
    grid-template-columns: 1fr;
    gap: 4px;
  }
}
</style>

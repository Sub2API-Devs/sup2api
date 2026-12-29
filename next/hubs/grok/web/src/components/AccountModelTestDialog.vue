<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { HubApiError } from '@subhub/web-kit'
import { testAccount } from '@/api/hub'
import type { GrokAccount, TestAccountPayload, TestAccountResult, TestProtocol } from '@/api/types'
import { describeError, localizeBilingualMessage, t } from '@/kit'
import { formatAccountLabel, formatPlanLabel, formatStatusMeta, planTagType, type ElTagType } from '@/utils/format'
import { summarizeIdentity } from '@/utils/identity'
import {
  DEFAULT_TEST_MODEL,
  DEFAULT_TEST_PROMPT,
  GROK_CHAT_MODELS,
  TEST_PROTOCOLS,
  formatProtocol,
  normalizeModels
} from '@/utils/models'
import { runPool } from '@/utils/pool'

const ACCOUNT_CONCURRENCY = 3

type ProbeState = 'queued' | 'running' | 'success' | 'failed' | 'stopped'

interface Probe {
  key: string
  account: GrokAccount
  model: string
  state: ProbeState
  result?: TestAccountResult
  /** Kept as thrown, so its text follows a language switch. */
  error?: unknown
}

const props = defineProps<{
  visible: boolean
  /** The account to test; null tests several of `accounts`. */
  account: GrokAccount | null
  accounts: GrokAccount[]
}>()

const emit = defineEmits<{
  (e: 'update:visible', val: boolean): void
  (e: 'completed'): void
}>()

const selectedIds = ref<number[]>([])
const models = ref<string[]>([])
const protocol = ref<TestProtocol>('responses')
const prompt = ref('')
const probes = ref<Probe[]>([])
const running = ref(false)
const stopping = ref(false)

/** Answers of a run that was closed or replaced are dropped. */
let currentRun = 0

const activeIds = (): number[] => props.accounts.filter((acc) => acc.status === 'active').map((acc) => acc.id)

function reset() {
  currentRun += 1
  running.value = false
  stopping.value = false
  probes.value = []
}

watch(
  () => [props.visible, props.account?.id] as const,
  ([visible]) => {
    reset()
    if (!visible) return
    selectedIds.value = activeIds()
    models.value = [DEFAULT_TEST_MODEL]
    protocol.value = 'responses'
    prompt.value = DEFAULT_TEST_PROMPT
  },
  { immediate: true }
)
onBeforeUnmount(reset)

const title = computed(() =>
  props.account
    ? t('modelTest.singleTitle', { id: props.account.id, name: formatAccountLabel(props.account) })
    : t('modelTest.batchTitle')
)
const modelOptions = computed(() => normalizeModels([...GROK_CHAT_MODELS, ...models.value]))
const count = (state: ProbeState): number => probes.value.filter((p) => p.state === state).length

const STATE_TAGS: Record<ProbeState, ElTagType> = {
  queued: 'info',
  running: 'primary',
  success: 'success',
  failed: 'danger',
  stopped: 'info'
}
const stateLabels = computed<Record<ProbeState, string>>(() => ({
  queued: t('modelTest.stateQueued'),
  running: t('modelTest.stateRunning'),
  success: t('modelTest.stateSuccess'),
  failed: t('modelTest.stateFailed'),
  stopped: t('modelTest.stateStopped')
}))

const asProbe = (row: unknown): Probe => row as Probe

const optionLabel = (acc: GrokAccount): string =>
  `#${acc.id} ${formatAccountLabel(acc)} (${formatPlanLabel(acc.plan_type)} · ${formatStatusMeta(acc.status).label})`

function statusCode(probe: Probe): string {
  const code = probe.error instanceof HubApiError ? probe.error.status : probe.result?.status_code
  return code ? String(code) : '—'
}

function errorCode(probe: Probe): string {
  return probe.error instanceof HubApiError ? probe.error.code : (probe.result?.error_code ?? '')
}

function errorText(probe: Probe): string {
  if (probe.error !== undefined) return describeError(probe.error, 'modelTest.failedFallback')
  return localizeBilingualMessage(probe.result?.message ?? '') || t('modelTest.failedFallback')
}

function tokenText(result?: TestAccountResult): string {
  if (result?.input_tokens === undefined && result?.output_tokens === undefined) return ''
  return t('modelTest.tokens', { input: result.input_tokens ?? 0, output: result.output_tokens ?? 0 })
}

async function runProbe(probe: Probe, payload: TestAccountPayload, run: number) {
  probe.state = 'running'
  try {
    const result = await testAccount(probe.account.id, { ...payload, model: probe.model }, true)
    if (run !== currentRun) return
    probe.result = result
    probe.state = result.ok ? 'success' : 'failed'
  } catch (err) {
    if (run !== currentRun) return
    probe.error = err
    probe.state = 'failed'
  }
}

async function handleStart() {
  const targets = props.account ? [props.account] : props.accounts.filter((acc) => selectedIds.value.includes(acc.id))
  const names = normalizeModels(models.value)
  if (targets.length === 0 || names.length === 0) {
    ElMessage.warning(targets.length === 0 ? t('modelTest.accountRequired') : t('modelTest.modelRequired'))
    return
  }
  reset()
  const run = currentRun
  const payload: TestAccountPayload = { protocol: protocol.value, prompt: prompt.value.trim() || undefined }
  probes.value = targets.flatMap((account) =>
    names.map((model): Probe => ({ key: `${account.id}:${model}`, account, model, state: 'queued' }))
  )
  running.value = true
  // Accounts run side by side, the models of one account one after another.
  await runPool(targets, ACCOUNT_CONCURRENCY, async (account) => {
    for (const probe of probes.value.filter((p) => p.account.id === account.id)) {
      if (run !== currentRun) return
      if (probe.state === 'queued') await runProbe(probe, payload, run)
    }
  })
  if (run !== currentRun) return
  running.value = false
  stopping.value = false
  emit('completed')
}

/** Skips what has not started; requests already on their way finish. */
function handleStop() {
  stopping.value = true
  for (const probe of probes.value) {
    if (probe.state === 'queued') probe.state = 'stopped'
  }
}
</script>

<template>
  <el-dialog
    :model-value="visible"
    :title="title"
    width="min(1040px, 94vw)"
    destroy-on-close
    :close-on-click-modal="false"
    @update:model-value="(v: boolean) => emit('update:visible', v)"
  >
    <div v-if="account" class="cxh-target-box" data-testid="single-target">
      <el-tag size="small" :type="planTagType(account.plan_type)" effect="light">{{ formatPlanLabel(account.plan_type) }}</el-tag>
      <el-tag size="small" :type="formatStatusMeta(account.status).type">{{ formatStatusMeta(account.status).label }}</el-tag>
      <span>{{ t('accounts.proxy', { proxy: account.proxy_display || t('common.direct') }) }}</span>
      <span>{{ t('modelTest.identity', { name: summarizeIdentity(account).badge }) }}</span>
    </div>

    <el-form label-position="top" :disabled="running" @submit.prevent>
      <el-form-item v-if="!account">
        <template #label>
          {{ t('modelTest.accountsLabel', { selected: selectedIds.length, total: accounts.length, limit: ACCOUNT_CONCURRENCY }) }}
          <el-button size="small" link type="primary" data-testid="btn-select-all" @click="selectedIds = accounts.map((acc) => acc.id)">
            {{ t('modelTest.selectAll') }}
          </el-button>
          <el-button size="small" link type="primary" @click="selectedIds = activeIds()">{{ t('modelTest.selectActive') }}</el-button>
        </template>
        <el-select v-model="selectedIds" multiple filterable clearable collapse-tags :max-collapse-tags="4" style="width: 100%">
          <el-option v-for="acc in accounts" :key="acc.id" :value="acc.id" :label="optionLabel(acc)" />
        </el-select>
      </el-form-item>

      <el-form-item :label="t('modelTest.modelsLabel')">
        <el-select
          v-model="models"
          multiple
          filterable
          allow-create
          default-first-option
          :placeholder="t('modelTest.modelsPlaceholder')"
          data-testid="test-models"
          style="width: 100%"
        >
          <el-option v-for="model in modelOptions" :key="model" :label="model" :value="model" />
        </el-select>
        <div class="cxh-model-shortcuts">
          <el-button size="small" @click="models = [DEFAULT_TEST_MODEL]">{{ DEFAULT_TEST_MODEL }}</el-button>
          <el-button size="small" data-testid="btn-all-models" @click="models = [...GROK_CHAT_MODELS]">
            {{ t('modelTest.allModels', { count: GROK_CHAT_MODELS.length }) }}
          </el-button>
        </div>
      </el-form-item>

      <div class="cxh-test-options">
        <el-form-item :label="t('modelTest.protocolLabel')">
          <el-radio-group v-model="protocol" size="small" data-testid="test-protocol">
            <el-radio-button v-for="opt in TEST_PROTOCOLS" :key="opt.value" :value="opt.value">{{ opt.label }}</el-radio-button>
          </el-radio-group>
        </el-form-item>
        <el-form-item :label="t('modelTest.promptLabel')">
          <el-input v-model="prompt" :placeholder="t('modelTest.promptPlaceholder')" data-testid="test-prompt" clearable />
        </el-form-item>
      </div>
    </el-form>

    <template v-if="probes.length > 0">
      <div class="cxh-summary" data-testid="test-summary">
        {{
          t('modelTest.summary', {
            total: probes.length,
            running: count('running'),
            ok: count('success'),
            failed: count('failed'),
            stopped: count('stopped')
          })
        }}
      </div>
      <el-table :data="probes" row-key="key" size="small" stripe max-height="360">
        <el-table-column :label="t('modelTest.colAccount')" width="170" show-overflow-tooltip>
          <template #default="{ row }">
            <span class="cxh-mono cxh-muted-text">#{{ asProbe(row).account.id }}</span> {{ formatAccountLabel(asProbe(row).account) }}
          </template>
        </el-table-column>
        <el-table-column :label="t('modelTest.colModel')" width="190">
          <template #default="{ row }">
            <div class="cxh-mono">{{ asProbe(row).model }}</div>
            <div v-if="asProbe(row).result?.response_model && asProbe(row).result?.response_model !== asProbe(row).model" class="cxh-mono cxh-model-actual">
              → {{ asProbe(row).result?.response_model }}
            </div>
            <div class="cxh-muted-text">{{ formatProtocol(asProbe(row).result?.protocol ?? '') }}</div>
          </template>
        </el-table-column>
        <el-table-column :label="t('modelTest.colState')" width="96">
          <template #default="{ row }">
            <el-tag size="small" :type="STATE_TAGS[asProbe(row).state]">{{ stateLabels[asProbe(row).state] }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column :label="t('modelTest.colStatusCode')" width="84">
          <template #default="{ row }"><span class="cxh-mono">{{ statusCode(asProbe(row)) }}</span></template>
        </el-table-column>
        <el-table-column :label="t('modelTest.colLatency')" width="120">
          <template #default="{ row }">
            <div class="cxh-mono">{{ asProbe(row).result?.latency_ms === undefined ? '—' : `${asProbe(row).result?.latency_ms} ms` }}</div>
            <div class="cxh-muted-text">{{ tokenText(asProbe(row).result) }}</div>
          </template>
        </el-table-column>
        <el-table-column :label="t('modelTest.colDetail')" min-width="240">
          <template #default="{ row }">
            <div v-if="asProbe(row).state === 'success'" class="cxh-output">{{ asProbe(row).result?.output_text || t('modelTest.noText') }}</div>
            <div v-else-if="asProbe(row).state === 'failed'" class="cxh-output is-error">
              <code v-if="errorCode(asProbe(row))" class="cxh-mono">[{{ errorCode(asProbe(row)) }}]</code>
              {{ errorText(asProbe(row)) }}
            </div>
            <span v-else class="cxh-muted-text">—</span>
          </template>
        </el-table-column>
      </el-table>
    </template>

    <template #footer>
      <el-button @click="emit('update:visible', false)">{{ t('common.close') }}</el-button>
      <el-button v-if="running" type="danger" plain :disabled="stopping" data-testid="btn-stop-test" @click="handleStop">
        {{ stopping ? t('modelTest.stopping') : t('modelTest.stopBtn') }}
      </el-button>
      <el-button type="primary" :loading="running" data-testid="btn-start-test" @click="handleStart">{{ t('modelTest.startBtn') }}</el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.cxh-target-box {
  display: flex;
  align-items: center;
  gap: 8px 12px;
  flex-wrap: wrap;
  margin-bottom: 14px;
  padding: 10px 14px;
  border-radius: 8px;
  font-size: 12.5px;
  color: var(--cxh-text-secondary);
  background: var(--cxh-surface-soft);
  border: 1px solid var(--cxh-border);
}
.cxh-model-shortcuts { margin-top: 8px; }
.cxh-test-options { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: 20px; }
@media (max-width: 760px) { .cxh-test-options { grid-template-columns: minmax(0, 1fr); gap: 0; } }
.cxh-summary {
  margin-bottom: 10px;
  padding: 8px 12px;
  border-radius: 6px;
  font-size: 13px;
  background: var(--cxh-surface-muted);
  color: var(--cxh-text-secondary);
}
.cxh-model-actual { color: var(--cxh-warn-text); }
.cxh-output { font-size: 12px; white-space: pre-wrap; overflow-wrap: anywhere; color: var(--cxh-success-text); }
.cxh-output.is-error { color: var(--cxh-danger-text); }
</style>

<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { SAlert, SBadge, SButton, SCheckbox, SCode, SDisclosure, SHint, SInput, SLink, SModal, SSpinner, STable, type TableColumn } from '@sub2api/ui'
import ProbCell from './ProbCell.vue'
import {
  attemptClipped,
  attemptLine,
  attemptOutcome,
  attemptProbeLabel,
  cancelProbes,
  elapsedText,
  errorMessage,
  fetchProbes,
  fetchResults,
  outcomeTone,
  partialVerdict,
  PROBES,
  startProbe,
  stateTone,
  summaryVersion,
  useCatalog,
  useMcHost,
  type Candidate,
  type ProbabilityStatus,
  type ProbeItem,
  type Trace
} from './host'

// Interactive single-account model verification dialog (manifest
// ui.accountActions[].component = "ModelCheckModal", UI 4.5, and opened from
// ModelCheckAccountTab): modeled after AccountModelTest.vue, using only
// @sub2api/ui and mc- prefixed styles (CONTRACTS §23.4). Runs up to
// PROBE_CONCURRENCY probes at once via POST /probe + GET /probes, cancels
// in-flight probes on Stop or close via POST /probe/cancel, and refreshes
// rule-covered badges without ever auto-disabling the account.

const PROBE_CONCURRENCY = 3
const POLL_MS = 800

type RowSource = 'account' | 'rule' | 'custom'
type RowState = 'idle' | 'running' | 'matched' | 'mismatched' | 'low_confidence' | 'insufficient' | 'error' | 'canceled'

interface ModalRow {
  model: string
  source: RowSource
  protocol: string
  state: RowState
  probeId?: number
  latency_ms?: number
  top_model: string
  top_probability: number
  probability_status: ProbabilityStatus
  top_candidates: Candidate[]
  valid_samples: number
  reference_built_at: string
  message: string
  trace?: Trace | null
}

const props = defineProps<{ open: boolean; account: { id: number; name?: string } | null }>()
const emit = defineEmits<{ (e: 'update:open', v: boolean): void; (e: 'changed'): void }>()

const host = useMcHost()
const t = host.t
const catalog = useCatalog()

const loading = ref(false)
const loadError = ref('')
const nativeProtocols = ref<string[]>([])
const rows = ref<ModalRow[]>([])
const selected = reactive(new Set<string>())
const search = ref('')
const custom = ref('')
const customError = ref('')
const batchRunning = ref(false)

let sessionGen = 0
let batchAborted = false
let pollTimer: ReturnType<typeof setTimeout> | null = null
const waiters = new Map<number, () => void>()

const accountLabel = computed(() => {
  const a = props.account
  if (!a) return ''
  return a.name || catalog.account(a.id)?.name || `#${a.id}`
})
const nativeProtocolsText = computed(() => nativeProtocols.value.join(' / '))

function blankRow(model: string, source: RowSource, protocol: string): ModalRow {
  return {
    model,
    source,
    protocol,
    state: 'idle',
    top_model: '',
    top_probability: 0,
    probability_status: '',
    top_candidates: [],
    valid_samples: 0,
    reference_built_at: '',
    message: ''
  }
}

async function init() {
  await stopAll(true)
  const a = props.account
  if (!a) return
  const gen = ++sessionGen
  loading.value = true
  loadError.value = ''
  rows.value = []
  selected.clear()
  search.value = ''
  custom.value = ''
  customError.value = ''
  try {
    const [, res] = await Promise.all([catalog.reload(), fetchResults({ account_id: String(a.id), page_size: 200 }).catch(() => null)])
    if (gen !== sessionGen || props.account?.id !== a.id) return
    const catAcct = catalog.account(a.id)
    nativeProtocols.value = catAcct?.native_protocols ?? []
    if (!nativeProtocols.value.length) return
    const proto = nativeProtocols.value[0]
    const covered = new Set((res?.items ?? []).map((r) => r.model))
    const models = [...(catAcct?.inspectable_models ?? [])]
    for (const m of covered) {
      if (!models.includes(m)) models.push(m)
    }
    rows.value = models.map((m) => blankRow(m, covered.has(m) ? 'rule' : 'account', proto))
  } catch (e) {
    if (gen === sessionGen) loadError.value = errorMessage(e, t('status.loadFailed'))
  } finally {
    if (gen === sessionGen) loading.value = false
  }
}

watch(
  () => [props.open, props.account?.id] as const,
  ([isOpen], prev) => {
    if (isOpen && (!prev?.[0] || prev[1] !== props.account?.id)) void init()
    if (!isOpen && prev?.[0]) void stopAll(true)
  },
  { immediate: true }
)

onBeforeUnmount(() => {
  void stopAll(true)
})

const visible = computed(() => {
  const q = search.value.trim().toLowerCase()
  return q ? rows.value.filter((r) => r.model.toLowerCase().includes(q)) : rows.value
})

const sum = computed(() => {
  const s = { total: rows.value.length, matched: 0, mismatched: 0, other: 0, error: 0, running: 0, canceled: 0 }
  for (const r of rows.value) {
    if (r.state === 'matched') s.matched++
    else if (r.state === 'mismatched') s.mismatched++
    else if (r.state === 'low_confidence' || r.state === 'insufficient') s.other++
    else if (r.state === 'error') s.error++
    else if (r.state === 'running') s.running++
    else if (r.state === 'canceled') s.canceled++
  }
  return s
})

const busy = computed(() => batchRunning.value || sum.value.running > 0)
const matchedModels = computed(() => rows.value.filter((r) => r.state === 'matched').map((r) => r.model))
const mismatchedModels = computed(() => rows.value.filter((r) => r.state === 'mismatched').map((r) => r.model))
const abnormalModels = computed(() =>
  rows.value.filter((r) => r.state === 'mismatched' || r.state === 'low_confidence' || r.state === 'insufficient' || r.state === 'error').map((r) => r.model)
)
const allVisibleSelected = computed(() => visible.value.length > 0 && visible.value.every((r) => selected.has(r.model)))
const someVisibleSelected = computed(() => !allVisibleSelected.value && visible.value.some((r) => selected.has(r.model)))

const columns = computed<TableColumn[]>(() => [
  { key: 'select', label: '', width: '2rem' },
  { key: 'model', label: t('status.col.model'), nowrap: true, mobile: 'title' },
  { key: 'state', label: t('status.col.state'), nowrap: true, mobile: 'status' },
  { key: 'top', label: t('status.col.top'), mobile: 'detail', mobileSpan: 2 },
  { key: 'actions', label: '', align: 'right', width: '5.5rem', nowrap: true }
])

function toggle(model: string, v: boolean) {
  if (v) selected.add(model)
  else selected.delete(model)
}

function selectVisible(v: boolean) {
  for (const r of visible.value) toggle(r.model, v)
}

function selectAbnormal() {
  selected.clear()
  for (const m of abnormalModels.value) selected.add(m)
}

function validModelId(s: string): boolean {
  return s.length > 0 && s.length <= 200 && !/[\s\x00-\x1f\x7f]/.test(s)
}

function addCustom() {
  const parts = custom.value
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)
  const bad = parts.find((p) => !validModelId(p))
  if (bad) {
    customError.value = t('modal.invalidModel', { model: bad })
    return
  }
  customError.value = ''
  if (!parts.length) return
  const proto = nativeProtocols.value[0] ?? ''
  const existing = new Set(rows.value.map((r) => r.model))
  for (const p of parts) {
    if (!existing.has(p)) {
      rows.value.push(blankRow(p, 'custom', proto))
      existing.add(p)
    }
    selected.add(p)
  }
  custom.value = ''
}

async function copyModels(list: string[]) {
  if (!list.length) return
  try {
    await navigator.clipboard?.writeText(list.join(','))
    host.toast(t('modal.copied', { n: list.length }), 'success')
  } catch {
    host.toast(t('actionFailed'), 'error')
  }
}

function applyProbe(row: ModalRow, it: ProbeItem) {
  row.state = (it.state as RowState) || 'error'
  row.protocol = it.protocol || row.protocol
  row.latency_ms = it.latency_ms
  row.top_model = it.top_model ?? ''
  row.top_probability = it.top_probability ?? 0
  row.probability_status = it.probability_status ?? ''
  row.top_candidates = it.top_candidates ?? []
  row.valid_samples = it.valid_samples ?? 0
  row.reference_built_at = it.reference_built_at ?? ''
  row.message = it.message ?? ''
  row.trace = it.trace ?? null
  if (row.state !== 'running') {
    const id = row.probeId
    row.probeId = undefined
    if (id != null) resolveWaiter(id)
    if (row.state !== 'canceled' && row.source === 'rule') {
      summaryVersion.value++
      emit('changed')
    }
  }
}

function resolveWaiter(id: number) {
  const fn = waiters.get(id)
  if (fn) {
    waiters.delete(id)
    fn()
  }
}

function schedulePoll() {
  if (pollTimer != null) return
  pollTimer = setTimeout(() => {
    pollTimer = null
    void pollActive()
  }, POLL_MS)
}

async function pollActive() {
  const acctId = props.account?.id
  const active = rows.value.filter((r) => r.state === 'running' && r.probeId != null)
  if (!acctId || !active.length) return
  const gen = sessionGen
  try {
    const items = await fetchProbes(
      acctId,
      active.map((r) => r.probeId!)
    )
    if (gen !== sessionGen) return
    const byId = new Map(items.map((it) => [it.id, it]))
    for (const r of active) {
      const it = r.probeId != null ? byId.get(r.probeId) : undefined
      if (it) applyProbe(r, it)
    }
  } catch {
    /* next poll retries while rows stay running */
  }
  if (gen === sessionGen && rows.value.some((r) => r.state === 'running' && r.probeId != null)) {
    schedulePoll()
  }
}

async function probeOne(row: ModalRow) {
  const acctId = props.account?.id
  if (!acctId || !nativeProtocols.value.length) return
  const gen = sessionGen
  Object.assign(row, {
    state: 'running' as const,
    probeId: undefined,
    latency_ms: undefined,
    top_model: '',
    top_probability: 0,
    probability_status: '' as const,
    top_candidates: [],
    valid_samples: 0,
    reference_built_at: '',
    message: '',
    trace: null
  })
  try {
    const started = await startProbe({ account_id: acctId, model: row.model })
    if (gen !== sessionGen) return
    if (started.state !== 'running') {
      applyProbe(row, started)
      return
    }
    row.probeId = started.id
    row.protocol = started.protocol || row.protocol
    await new Promise<void>((resolve) => {
      waiters.set(started.id, resolve)
      schedulePoll()
    })
  } catch (e) {
    if (gen !== sessionGen) return
    row.state = 'error'
    row.message = errorMessage(e, t('actionFailed'))
  }
}

async function stopRow(row: ModalRow) {
  const acctId = props.account?.id
  const id = row.probeId
  row.probeId = undefined
  row.state = 'canceled'
  if (id != null) {
    resolveWaiter(id)
    if (acctId) await cancelProbes(acctId, [id]).catch(() => undefined)
  }
}

async function stopAll(silent = false) {
  batchAborted = true
  if (pollTimer != null) {
    clearTimeout(pollTimer)
    pollTimer = null
  }
  const acctId = props.account?.id
  const ids: number[] = []
  for (const r of rows.value) {
    if (r.state === 'running') {
      if (r.probeId != null) ids.push(r.probeId)
      r.probeId = undefined
      r.state = 'canceled'
    }
  }
  for (const id of [...waiters.keys()]) resolveWaiter(id)
  if (acctId && ids.length) {
    if (silent) void cancelProbes(acctId, ids).catch(() => undefined)
    else await cancelProbes(acctId, ids).catch(() => undefined)
  }
}

async function runMany(list: ModalRow[]) {
  if (batchRunning.value || !list.length) return
  batchRunning.value = true
  batchAborted = false
  let cursor = 0
  const workers = Array.from({ length: Math.min(PROBE_CONCURRENCY, list.length) }, async () => {
    while (!batchAborted && cursor < list.length) {
      const r = list[cursor++]
      await probeOne(r)
    }
  })
  try {
    await Promise.all(workers)
  } finally {
    batchRunning.value = false
  }
  let matched = 0
  let mismatched = 0
  let other = 0
  for (const r of list) {
    if (r.state === 'matched') matched++
    else if (r.state === 'mismatched') mismatched++
    else if (r.state !== 'idle' && r.state !== 'canceled') other++
  }
  if (batchAborted) {
    host.toast(t('modal.stoppedToast', { matched, mismatched }), 'info')
  } else {
    host.toast(t('modal.doneToast', { matched, mismatched, other }), mismatched || other ? 'warning' : 'success')
  }
}

const runAll = () => runMany(visible.value)
const runSelected = () => runMany(rows.value.filter((r) => selected.has(r.model)))

function close() {
  void stopAll(true)
  emit('update:open', false)
}

const rowTone = (r: ModalRow) => (r.state === 'idle' || r.state === 'canceled' ? 'gray' : stateTone(r.state))
</script>

<template>
  <SModal :open="open" :title="t('modal.title', { name: accountLabel })" width="2xl" @update:open="(v) => (v ? emit('update:open', true) : close())">
    <div v-if="account" class="mc-modal-body" data-testid="mc-modal">
      <SSpinner v-if="loading" block />
      <SAlert v-else-if="loadError" tone="danger">{{ loadError }}</SAlert>
      <SAlert v-else-if="!nativeProtocols.length" tone="warning" data-testid="mc-modal-no-native">{{ t('modal.noNative') }}</SAlert>
      <template v-else>
        <!-- summary bar -->
        <div class="mc-modal-summary" data-testid="mc-modal-summary">
          <span class="mc-muted mc-num">{{ t('modal.total', { n: sum.total }) }}</span>
          <SBadge tone="success" dot>{{ t('modal.matchedCount', { n: sum.matched }) }}</SBadge>
          <SBadge tone="danger" dot>{{ t('modal.mismatchedCount', { n: sum.mismatched }) }}</SBadge>
          <SBadge v-if="sum.other" tone="purple" dot>{{ t('modal.otherCount', { n: sum.other }) }}</SBadge>
          <SBadge v-if="sum.error" tone="warning" dot>{{ t('modal.errorCount', { n: sum.error }) }}</SBadge>
          <SBadge v-if="sum.running" tone="info" dot>{{ t('modal.runningCount', { n: sum.running }) }}</SBadge>
          <SBadge v-if="sum.canceled" tone="gray" dot>{{ t('modal.canceledCount', { n: sum.canceled }) }}</SBadge>
          <span class="mc-modal-summary-actions">
            <SButton size="sm" variant="ghost" icon="copy" :disabled="!matchedModels.length" data-testid="mc-modal-copy-matched" @click="copyModels(matchedModels)">
              {{ t('modal.copyMatched') }}
            </SButton>
            <SButton size="sm" variant="ghost" icon="copy" :disabled="!mismatchedModels.length" data-testid="mc-modal-copy-mismatched" @click="copyModels(mismatchedModels)">
              {{ t('modal.copyMismatched') }}
            </SButton>
          </span>
        </div>

        <SHint size="xs">{{ t('modal.hint', { proto: nativeProtocolsText }) }}</SHint>

        <!-- search + custom model toolbar -->
        <div class="mc-modal-toolbar">
          <div class="mc-modal-search">
            <SInput v-model="search" icon="search" clearable :placeholder="t('modal.search')" :aria-label="t('modal.search')" data-testid="mc-modal-search" />
          </div>
          <form class="mc-modal-custom" @submit.prevent="addCustom">
            <div class="mc-modal-custom-row">
              <div class="mc-modal-custom-input">
                <SInput v-model="custom" mono :error="!!customError" :placeholder="t('models.placeholder')" data-testid="mc-modal-custom" />
              </div>
              <SButton type="submit" icon="plus" :disabled="!custom.trim()" data-testid="mc-modal-add">{{ t('models.add') }}</SButton>
            </div>
            <SHint v-if="customError" tone="danger" size="xs">{{ customError }}</SHint>
          </form>
        </div>

        <!-- selection bar -->
        <div class="mc-modal-selectbar">
          <SCheckbox
            size="xs"
            :model-value="allVisibleSelected"
            :indeterminate="someVisibleSelected"
            :disabled="!visible.length"
            data-testid="mc-modal-select-all"
            @update:model-value="selectVisible"
          >
            {{ t('modal.selectVisible', { n: visible.length }) }}
          </SCheckbox>
          <span class="mc-modal-selectbar-right">
            <SLink v-if="abnormalModels.length" as="button" data-testid="mc-modal-select-abnormal" @click="selectAbnormal">{{ t('modal.selectAbnormal') }}</SLink>
            <span class="mc-num">{{ t('modal.selected', { n: selected.size }) }}</span>
          </span>
        </div>

        <SHint v-if="!rows.length" tone="warning">{{ t('models.none') }}</SHint>
        <STable v-else-if="visible.length" :columns="columns" :rows="visible" row-key="model" expandable dense data-testid="mc-modal-table">
          <template #cell-select="{ row }">
            <SCheckbox bare :model-value="selected.has(row.model)" :aria-label="row.model" @update:model-value="toggle(row.model, $event)" />
          </template>
          <template #cell-model="{ row }">
            <div class="mc-modal-model">
              <span class="mc-mono mc-modal-model-name" :title="row.model">{{ row.model }}</span>
              <SBadge v-if="row.source !== 'account'" :tone="row.source === 'rule' ? 'primary' : 'gray'" size="xs">
                {{ t(row.source === 'rule' ? 'modal.sourceRule' : 'modal.sourceCustom') }}
              </SBadge>
            </div>
            <div v-if="row.protocol" class="mc-sub mc-mono">{{ row.protocol }}</div>
          </template>
          <template #cell-state="{ row }">
            <div class="mc-modal-state">
              <SBadge :tone="rowTone(row)" dot>{{ t(`state.${row.state}`) }}</SBadge>
              <SBadge
                v-if="partialVerdict(row)"
                tone="warning"
                size="xs"
                :title="t('status.partialHint', { n: row.valid_samples, total: PROBES })"
                data-testid="mc-modal-partial"
              >
                {{ t('status.partialBadge', { n: row.valid_samples, total: PROBES }) }}
              </SBadge>
              <span v-if="row.latency_ms != null && row.state !== 'running'" class="mc-muted mc-num">{{ elapsedText(row.latency_ms) }}</span>
            </div>
          </template>
          <template #cell-top="{ row }">
            <span v-if="row.state === 'idle' || row.state === 'canceled'" class="mc-muted">—</span>
            <ProbCell v-else :row="row" />
          </template>
          <template #cell-actions="{ row }">
            <SButton v-if="row.state === 'running'" size="sm" variant="ghost" icon="stop" data-testid="mc-modal-stop-one" @click="stopRow(row)">
              {{ t('modal.stop') }}
            </SButton>
            <SButton v-else size="sm" variant="ghost" :disabled="batchRunning" data-testid="mc-modal-run-one" @click="probeOne(row)">
              {{ t(row.state === 'idle' ? 'modal.probeOne' : 'run.retest') }}
            </SButton>
          </template>
          <template #expand="{ row }">
            <div class="mc-modal-expand">
              <SHint v-if="row.message && row.state !== 'error'" size="xs" tone="warning">{{ row.message }}</SHint>
              <template v-if="row.trace?.samples?.length">
                <div v-if="row.trace.analysis" class="mc-history-head mc-muted">{{ t(`history.analysis.${row.trace.analysis}`) }}</div>
                <div v-for="(sample, si) in row.trace.samples" :key="si" class="mc-history-sample">
                  <div class="mc-history-head">{{ t('history.sample', { n: si + 1, count: sample.expected_count }) }}</div>
                  <div v-for="(a, ai) in sample.attempts ?? []" :key="ai" class="mc-history-attempt">
                    <SBadge :tone="outcomeTone(attemptOutcome(a))" size="xs">{{ attemptProbeLabel(a) }}</SBadge>
                    <span>{{ attemptLine(a) }}</span>
                    <SDisclosure v-if="a.text" :label="t('history.answer')">
                      <SHint v-if="attemptClipped(a)" size="xs">{{ t('history.truncated', { n: a.text_bytes }) }}</SHint>
                      <SCode class="mc-history-text" :text="a.text" />
                    </SDisclosure>
                  </div>
                </div>
              </template>
              <SAlert v-else-if="row.state === 'error' && row.message" tone="warning" dense>{{ row.message }}</SAlert>
              <SHint v-else size="xs">{{ t(row.state === 'running' ? 'status.running' : 'status.notRun') }}</SHint>
            </div>
          </template>
        </STable>
        <SHint v-else size="xs">{{ t('modal.noMatch') }}</SHint>
      </template>
    </div>
    <template #footer>
      <SButton v-if="busy" variant="danger" icon="stop" data-testid="mc-modal-stop" @click="stopAll(false)">{{ t('modal.stop') }}</SButton>
      <SButton @click="close">{{ t('modal.close') }}</SButton>
      <SButton v-if="nativeProtocols.length" :disabled="!selected.size || batchRunning" data-testid="mc-modal-run-selected" @click="runSelected">
        {{ t('modal.runSelected', { n: selected.size }) }}
      </SButton>
      <SButton
        v-if="nativeProtocols.length"
        variant="primary"
        :loading="batchRunning"
        :disabled="!visible.length || batchRunning"
        data-testid="mc-modal-run-all"
        @click="runAll"
      >
        {{ t('modal.runAll', { n: visible.length }) }}
      </SButton>
    </template>
  </SModal>
</template>

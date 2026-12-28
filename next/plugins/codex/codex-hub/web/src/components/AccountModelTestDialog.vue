<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { ElMessage } from 'element-plus'
import { HubApiError } from '@/api/client'
import { testAccountLiveness } from '@/api/hub'
import type {
  GptAccount,
  NativeTestTransport,
  TestAccountPayload,
  TestAccountResult
} from '@/api/types'
import { formatPlanLabel, formatStatusMeta, planTagType } from '@/utils/format'
import {
  DEFAULT_TEST_MODEL,
  DEFAULT_TEST_PROMPT,
  MODEL_PRESET_GROUPS,
  NATIVE_TRANSPORT_OPTIONS,
  OFFICIAL_CODEX_MODELS,
  formatTransportMeta,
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

const isBatchMode = computed(() => props.account === null)
const availableAccounts = computed(() => props.accounts ?? [])

const dialogTitle = computed(() => {
  if (props.account) {
    const label = props.account.email || props.account.name || `#${props.account.id}`
    return `原生模型可用性测试 · #${props.account.id} (${label})`
  }
  return '批量原生模型可用性测试'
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
  const title = acc.email || acc.name || acc.chatgpt_account_id || '未命名账号'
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
    ? `✗ 不可用 (HTTP ${res.status_code})`
    : '✗ 不可用'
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
      error_code: isApiErr ? err.code : 'request_failed',
      message: err instanceof Error ? err.message : '测试请求异常'
    }
    row.state = 'failed'
  }
}

async function startProbeRun() {
  if (running.value) return

  const targets = resolveTargetAccounts()
  if (targets.length === 0) {
    ElMessage.warning('请至少选择 1 个待测账号')
    return
  }

  const models = normalizeModelSelection(selectedModels.value)
  if (models.length === 0) {
    ElMessage.warning('请至少选择或输入 1 个测试模型')
    return
  }

  const runToken = ++activeRunToken
  const reqTransport = transport.value
  const reqPrompt = prompt.value.trim()

  const initialRows: ProbeRow[] = []
  for (const acc of targets) {
    const label = acc.email || acc.name || acc.chatgpt_account_id || '未命名账号'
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
    width="940px"
    destroy-on-close
    @update:model-value="(v: boolean) => emit('update:visible', v)"
  >
    <div v-if="account" class="cxh-account-banner" data-testid="single-account-banner">
      <div class="cxh-banner-primary">
        <span class="cxh-mono cxh-banner-id">#{{ account.id }}</span>
        <span class="cxh-banner-email">
          {{ account.email || account.name || account.chatgpt_account_id || '未命名账号' }}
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
          代理：<code class="cxh-mono">{{ account.proxy_display || '直连' }}</code>
        </span>
        <span class="cxh-sep"> · </span>
        <span>
          客户端身份：<strong>{{
            summarizeClientIdentity(account.originator, account.user_agent).badge
          }}</strong>
        </span>
      </div>
    </div>

    <div v-else-if="isBatchMode" class="cxh-batch-accounts-box" data-testid="batch-accounts-box">
      <div class="cxh-batch-header">
        <span class="cxh-field-title">
          目标测试账号（已选 {{ selectedAccountIds.length }} / {{ availableAccounts.length }} 个，跨账号最多 3 并发，单账号内严格串行）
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
            全选当前页
          </el-button>
          <el-button
            size="small"
            link
            type="primary"
            :disabled="running"
            data-testid="btn-select-active-accounts"
            @click="selectActiveAccounts"
          >
            仅选启用账号
          </el-button>
          <el-button
            size="small"
            link
            type="info"
            :disabled="running"
            data-testid="btn-clear-accounts"
            @click="selectedAccountIds = []"
          >
            清空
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
        placeholder="请选择当前页待测试账号"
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
      <el-form-item label="测试模型（可多选，支持输入自定义模型名后按回车添加）">
        <el-select
          v-model="selectedModels"
          multiple
          filterable
          allow-create
          default-first-option
          collapse-tags-tooltip
          :disabled="running"
          placeholder="选择官方模型或输入自定义模型名按回车"
          style="width: 100%"
          data-testid="model-select"
        >
          <el-option v-for="m in modelOptions" :key="m" :label="m" :value="m" />
        </el-select>

        <div class="cxh-preset-row">
          <span class="cxh-preset-label">快捷预设：</span>
          <el-button
            v-for="group in MODEL_PRESET_GROUPS"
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
        <el-form-item label="原生调用通道 (transport)">
          <el-radio-group
            v-model="transport"
            size="small"
            :disabled="running"
            data-testid="transport-group"
          >
            <el-radio-button
              v-for="opt in NATIVE_TRANSPORT_OPTIONS"
              :key="opt.value"
              :value="opt.value"
            >
              {{ opt.label }}
            </el-radio-button>
          </el-radio-group>
          <div class="cxh-transport-note">
            与 Codex 0.180.0 官方客户端实际请求链路 100% 一致（真实会话池、住宅代理、OS 匹配 TLS/zstd 压缩、&lt;environment_context&gt; 与遥测上报）
          </div>
        </el-form-item>

        <el-form-item label="测试提示词 (prompt)">
          <el-input
            v-model="prompt"
            :disabled="running"
            clearable
            placeholder="留空使用默认提示词"
            data-testid="prompt-input"
          />
        </el-form-item>
      </div>
    </el-form>

    <div v-if="probeRows.length > 0" class="cxh-probe-section" data-testid="probe-section">
      <div class="cxh-summary-bar" data-testid="probe-summary">
        <span>总计 <strong>{{ summary.total }}</strong> 项</span>
        <span class="cxh-sep"> · </span>
        <span class="is-running">进行中 <strong>{{ summary.running }}</strong></span>
        <span class="cxh-sep"> · </span>
        <span class="is-ok">可用 <strong>{{ summary.available }}</strong></span>
        <span class="cxh-sep"> · </span>
        <span class="is-fail">不可用 <strong>{{ summary.unavailable }}</strong></span>
        <template v-if="summary.cancelled > 0">
          <span class="cxh-sep"> · </span>
          <span class="is-muted">已停止 <strong>{{ summary.cancelled }}</strong></span>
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
        <el-table-column label="账号" min-width="155">
          <template #default="{ row }">
            <div class="cxh-probe-acc">
              <span class="cxh-mono cxh-id-chip">#{{ asProbe(row).accountId }}</span>
              <span class="cxh-acc-email">{{ asProbe(row).accountLabel }}</span>
            </div>
          </template>
        </el-table-column>

        <el-table-column label="请求模型 / 实际响应模型" min-width="205">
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

        <el-table-column label="原生通道" width="120">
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

        <el-table-column label="检测结果" width="150">
          <template #default="{ row }">
            <el-tag v-if="asProbe(row).state === 'queued'" size="small" type="info" effect="plain">
              待检测
            </el-tag>
            <el-tag
              v-else-if="asProbe(row).state === 'running'"
              size="small"
              type="primary"
              effect="light"
            >
              检测中...
            </el-tag>
            <el-tag
              v-else-if="asProbe(row).state === 'cancelled'"
              size="small"
              type="info"
              effect="plain"
            >
              已停止
            </el-tag>
            <el-tag v-else-if="asProbe(row).state === 'success'" size="small" type="success">
              ✓ 可用
            </el-tag>
            <el-tag v-else size="small" type="danger">
              {{ formatFailedLabel(asProbe(row).result) }}
            </el-tag>
          </template>
        </el-table-column>

        <el-table-column label="耗时 / Token" min-width="195">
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

        <el-table-column label="模型回复 / 错误详情" min-width="225">
          <template #default="{ row }">
            <div v-if="asProbe(row).state === 'success'" class="cxh-output-ok cxh-mono">
              {{ asProbe(row).result?.output_text || asProbe(row).result?.message || 'OK' }}
            </div>
            <div v-else-if="asProbe(row).state === 'failed'" class="cxh-output-err">
              <code v-if="asProbe(row).result?.error_code" class="cxh-err-code cxh-mono">
                [{{ asProbe(row).result?.error_code }}]
              </code>
              <span>{{ asProbe(row).result?.message || '检测失败' }}</span>
            </div>
            <span v-else class="cxh-muted-text">
              {{ asProbe(row).state === 'running' ? '正在经真实客户端链路请求...' : '—' }}
            </span>
          </template>
        </el-table-column>
      </el-table>
    </div>

    <template #footer>
      <div class="cxh-dialog-footer">
        <el-button @click="handleClose">关闭</el-button>
        <el-button
          v-if="running"
          type="danger"
          plain
          :disabled="stopRequested"
          data-testid="btn-stop-test"
          @click="handleStopRun"
        >
          {{ stopRequested ? '正在停止...' : '停止测试' }}
        </el-button>
        <el-button
          type="primary"
          :loading="running"
          :disabled="running"
          data-testid="btn-start-test"
          @click="startProbeRun"
        >
          {{ running ? '测试进行中...' : '开始测试' }}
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
  background: #f8fafc;
  border: 1px solid #e2e8f0;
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
  color: #64748b;
}

.cxh-banner-email {
  font-weight: 600;
  color: #0f172a;
  font-size: 13.5px;
}

.cxh-banner-meta {
  margin-top: 6px;
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  font-size: 12px;
  color: #475569;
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
  color: #334155;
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
  color: #64748b;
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
  color: #64748b;
}

.cxh-probe-section {
  margin-top: 8px;
  border-top: 1px solid #e2e8f0;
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
  background: #f1f5f9;
  color: #334155;
  margin-bottom: 10px;
}

.cxh-summary-bar .is-running {
  color: #2563eb;
}

.cxh-summary-bar .is-ok {
  color: #15803d;
}

.cxh-summary-bar .is-fail {
  color: #dc2626;
}

.cxh-summary-bar .is-muted {
  color: #64748b;
}

.cxh-sep {
  color: #cbd5e1;
}

.cxh-probe-acc {
  display: flex;
  align-items: center;
  gap: 5px;
}

.cxh-id-chip {
  font-size: 12px;
  color: #64748b;
}

.cxh-acc-email {
  font-size: 12.5px;
  color: #0f172a;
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
  color: #0f172a;
}

.cxh-metrics-cell {
  font-size: 12px;
  color: #334155;
  display: flex;
  align-items: center;
  gap: 5px;
  flex-wrap: wrap;
}

.cxh-token-text {
  color: #64748b;
}

.cxh-output-ok {
  font-size: 12px;
  color: #15803d;
  word-break: break-word;
}

.cxh-output-err {
  font-size: 12px;
  color: #dc2626;
  word-break: break-word;
}

.cxh-err-code {
  margin-right: 4px;
  color: #b91c1c;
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

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { ExternalLink } from '@subhub/web-kit'
import { testAccount } from '@/api/hub'
import type { HubAccount, TestAccountResult } from '@/api/types'
import { describeError, localizeBilingualMessage, t } from '@/kit'
import { accountLabel, transportLabel } from '@/utils/format'

const MODELS = ['gemini-2.5-flash', 'gemini-4-carbon-high', 'claude-sonnet-5-5']
const DEFAULT_PROMPT = 'Reply with OK'

const visible = defineModel<boolean>('visible', { required: true })
const props = defineProps<{ account: HubAccount }>()
const emit = defineEmits<{ (e: 'completed'): void }>()

const model = ref(MODELS[0])
const prompt = ref(DEFAULT_PROMPT)
const running = ref(false)
const result = ref<TestAccountResult | null>(null)
const failure = ref<unknown>(null)
/** The account had notices before this run; a passed test clears them in the Hub. */
const recovered = ref(false)
let latestRun = 0

const title = computed(() => t('test.title', { id: props.account.id, name: accountLabel(props.account) }))

function clearResult() {
  latestRun += 1
  running.value = false
  result.value = null
  failure.value = null
}

watch(visible, (shown) => {
  clearResult()
  if (shown) {
    model.value = MODELS[0]
    prompt.value = DEFAULT_PROMPT
  }
})

const metrics = computed(() => {
  const r = result.value
  if (!r) return []
  const tokens = r.input_tokens === null && r.output_tokens === null ? '' : `${r.input_tokens ?? 0} / ${r.output_tokens ?? 0}`
  return [
    { key: 'latency', label: t('test.latency'), value: r.latency_ms === null ? '' : `${r.latency_ms} ms` },
    { key: 'transport', label: t('test.transport'), value: transportLabel(r.transport) },
    { key: 'model', label: t('test.responseModel'), value: r.response_model },
    { key: 'tokens', label: t('test.tokens'), value: tokens }
  ].filter((metric) => metric.value)
})

const failureTitle = computed(() =>
  result.value?.status_code ? t('test.failedHttp', { status: result.value.status_code }) : t('test.failed')
)
// Computed, so that the text follows a language switch.
const failureText = computed(() => {
  if (failure.value) return describeError(failure.value, 'test.requestFailed')
  return localizeBilingualMessage(result.value?.message ?? '') || t('test.noDetail')
})

async function handleRun() {
  clearResult()
  const run = latestRun
  const { verify_url: verifyUrl, ban_code: banCode, last_error: lastError } = props.account
  running.value = true
  try {
    const answer = await testAccount(props.account.id, { model: model.value.trim(), prompt: prompt.value.trim() || DEFAULT_PROMPT })
    if (run !== latestRun) return
    result.value = answer
    recovered.value = answer.ok && Boolean(verifyUrl || banCode || lastError)
  } catch (err) {
    if (run === latestRun) failure.value = err ?? new Error()
  } finally {
    if (run === latestRun) running.value = false
    // Passed or not, a test changes what the Hub knows about the account, even once the dialog is closed.
    emit('completed')
  }
}
</script>

<template>
  <el-dialog v-model="visible" :title="title" width="min(640px, 94vw)" destroy-on-close>
    <el-form label-position="top" @submit.prevent>
      <el-form-item :label="t('test.model')">
        <el-select
          v-model="model"
          filterable
          allow-create
          default-first-option
          :disabled="running"
          :placeholder="t('test.modelPlaceholder')"
          data-testid="select-model"
        >
          <el-option v-for="name in MODELS" :key="name" :label="name" :value="name" />
        </el-select>
      </el-form-item>
      <el-form-item :label="t('test.prompt')">
        <el-input v-model="prompt" type="textarea" :rows="2" :disabled="running" :placeholder="DEFAULT_PROMPT" data-testid="input-prompt" />
      </el-form-item>
    </el-form>

    <div v-if="running" class="cxh-muted-text" role="status">{{ t('test.running') }}</div>

    <div v-if="result?.ok" class="agh-result is-ok" role="status" data-testid="test-ok">
      <div class="agh-result-title">{{ t('test.success') }}</div>
      <div v-if="recovered">{{ t('test.recovered') }}</div>
    </div>
    <div v-else-if="result || failure" class="agh-result is-failed" role="alert" data-testid="test-failed">
      <div class="agh-result-title">
        {{ failureTitle }} <code v-if="result?.error_code" class="cxh-mono">{{ result.error_code }}</code>
      </div>
      <div class="agh-result-text">{{ failureText }}</div>
      <div v-if="result?.verify_url" class="agh-result-action">
        {{ t('test.needsVerification') }}
        <ExternalLink :url="result.verify_url" :label="t('accounts.verifyBtn')" type="warning" />
      </div>
      <div v-if="result?.appeal_url" class="agh-result-action">
        {{ t('test.banned') }}
        <ExternalLink :url="result.appeal_url" :label="t('accounts.appealBtn')" type="danger" />
      </div>
    </div>

    <dl v-if="metrics.length" class="agh-metrics">
      <div v-for="metric in metrics" :key="metric.key" :data-testid="`metric-${metric.key}`">
        <dt>{{ metric.label }}</dt>
        <dd class="cxh-mono">{{ metric.value }}</dd>
      </div>
    </dl>
    <template v-if="result?.ok">
      <div class="agh-reply-label">{{ t('test.reply') }}</div>
      <pre class="agh-reply cxh-mono" data-testid="test-reply">{{ result.output_text || t('test.emptyReply') }}</pre>
    </template>

    <template #footer>
      <el-button @click="visible = false">{{ t('common.close') }}</el-button>
      <el-button type="primary" :loading="running" :disabled="!model?.trim()" data-testid="btn-run-test" @click="handleRun">
        {{ t('test.start') }}
      </el-button>
    </template>
  </el-dialog>
</template>

<style scoped>
.agh-result { padding: 10px 14px; border-radius: 8px; font-size: 13px; line-height: 1.55; }
.agh-result.is-ok { background: var(--cxh-success-bg); color: var(--cxh-success-text); }
.agh-result.is-failed { background: var(--cxh-danger-bg); color: var(--cxh-danger-text); }
.agh-result-title { font-weight: 600; }
.agh-result-text { overflow-wrap: anywhere; }
.agh-result-action { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; margin-top: 8px; }
.agh-metrics { display: grid; grid-template-columns: repeat(auto-fit, minmax(130px, 1fr)); gap: 10px; margin: 12px 0; }
.agh-metrics dt { font-size: 12px; color: var(--cxh-muted); }
.agh-metrics dd { margin: 2px 0 0; font-size: 13px; color: var(--cxh-text); overflow-wrap: anywhere; }
.agh-reply-label { font-size: 12px; color: var(--cxh-muted); }
.agh-reply {
  max-height: 220px;
  margin: 4px 0 0;
  padding: 10px 12px;
  overflow-y: auto;
  border-radius: 8px;
  background: var(--cxh-code-bg);
  border: 1px solid var(--cxh-code-border);
  font-size: 12.5px;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
</style>

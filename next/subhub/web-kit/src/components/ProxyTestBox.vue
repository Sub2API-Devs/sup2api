<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { HubApiError } from '../api/createClient'
import type { ProxyTestInput, ProxyTestResult, ProxyTestVerdict } from '../api/types'
import type { MessageKey } from '../composables/createPreferences'
import { useHubKit } from '../kit'

/** The test button of a dialog's proxy field, with what the Hub found below it. */
const props = defineProps<{
  /** The address typed into the dialog. */
  proxyUrl?: string
  /** The account edited: its saved proxy is tested while no address is typed. */
  accountId?: number
  hasSavedProxy?: boolean
  /** The dialog is about to remove the saved proxy. */
  clearProxy?: boolean
  testFn: (input: ProxyTestInput) => Promise<ProxyTestResult>
  disabled?: boolean
}>()

const { client, preferences } = useHubKit()
const { t, localizeBilingualMessage } = preferences

const TITLES: Record<ProxyTestVerdict, MessageKey> = {
  reachable: 'proxyTest.reachable',
  edge_blocked: 'proxyTest.edgeBlocked',
  proxy_error: 'proxyTest.proxyError',
  upstream_error: 'proxyTest.upstreamError',
  invalid_proxy: 'proxyTest.invalidProxy'
}
const INVALID_CODES = ['invalid_proxy', 'invalid_proxy_url', 'missing_proxy_url']

const testing = ref(false)
const result = ref<ProxyTestResult | null>(null)
/** Why there is no result: the request was refused or failed. */
const failure = ref<unknown>(null)
/** Counts the proxies shown: an answer about an earlier one is dropped. */
let current = 0

const input = computed<ProxyTestInput | null>(() => {
  const url = props.proxyUrl?.trim()
  if (url) return { proxy_url: url }
  return props.accountId && props.hasSavedProxy && !props.clearProxy ? { account_id: props.accountId } : null
})

watch(
  () => [props.proxyUrl?.trim(), props.accountId, props.clearProxy, props.hasSavedProxy],
  () => {
    current++
    testing.value = false
    result.value = null
    failure.value = null
  }
)

async function run() {
  if (!input.value || testing.value || props.disabled) return
  const mine = ++current
  testing.value = true
  result.value = null
  failure.value = null
  try {
    const found = await props.testFn(input.value)
    if (mine === current) result.value = found
  } catch (err) {
    if (mine === current) failure.value = err
  } finally {
    if (mine === current) testing.value = false
  }
}

const reachable = computed(() => !!result.value?.ok && result.value.verdict === 'reachable')
const tone = computed(() => {
  if (reachable.value) return 'success'
  return result.value?.verdict === 'edge_blocked' ? 'warning' : 'error'
})
const title = computed(() => {
  const r = result.value
  if (r) {
    // Not ok, whatever the verdict says, is no success.
    const verdict = r.verdict === 'reachable' && !r.ok ? 'upstream_error' : r.verdict
    return t(TITLES[verdict] ?? TITLES.upstream_error, { status: r.status_code || 403 })
  }
  const invalid = failure.value instanceof HubApiError && INVALID_CODES.includes(failure.value.code)
  return t(invalid ? 'proxyTest.invalidProxy' : 'proxyTest.notRun')
})
const message = computed(() =>
  result.value ? localizeBilingualMessage(result.value.message ?? '') : client.describeError(failure.value, 'proxyTest.notRun')
)
const facts = computed(() => {
  const r = result.value
  if (!r) return []
  return [
    { label: t('proxyTest.helper'), value: r.helper },
    { label: t('proxyTest.target'), value: r.target },
    { label: t('proxyTest.proxy'), value: r.proxy_display },
    { label: t('proxyTest.statusCode'), value: r.status_code ? `HTTP ${r.status_code}` : '' },
    { label: t('proxyTest.latency'), value: `${r.latency_ms} ms` },
    { label: t('proxyTest.errorCode'), value: r.error_code }
  ].filter((fact) => fact.value)
})
</script>

<template>
  <div class="cxh-proxy-test" data-testid="proxy-test">
    <div class="cxh-proxy-test-row">
      <el-button
        size="small"
        :loading="testing"
        :disabled="disabled || !input"
        :title="input ? undefined : t('proxyTest.noProxy')"
        data-testid="proxy-test-button"
        @click="run"
      >
        {{ testing ? t('proxyTest.testing') : t('proxyTest.button') }}
      </el-button>
      <span class="cxh-proxy-test-hint" data-testid="proxy-test-hint">{{ t(input ? 'proxyTest.hint' : 'proxyTest.noProxy') }}</span>
    </div>
    <el-alert
      v-if="result || failure"
      :type="tone"
      :title="title"
      :closable="false"
      show-icon
      role="status"
      data-testid="proxy-test-result"
    >
      <div v-if="message" class="cxh-proxy-test-message">{{ message }}</div>
      <div v-if="result?.verdict === 'edge_blocked'">{{ t('proxyTest.edgeBlockedAdvice') }}</div>
      <div v-if="facts.length" class="cxh-proxy-test-facts">
        <span v-for="fact in facts" :key="fact.label">{{ fact.label }}: <code class="cxh-mono">{{ fact.value }}</code></span>
      </div>
    </el-alert>
  </div>
</template>

<style scoped>
.cxh-proxy-test {
  display: flex;
  flex-direction: column;
  gap: 8px;
  width: 100%;
  margin-top: 8px;
}

.cxh-proxy-test-row,
.cxh-proxy-test-facts {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 12px;
}

.cxh-proxy-test-hint {
  color: var(--cxh-muted);
  font-size: 12px;
  line-height: 1.4;
}

.cxh-proxy-test-message,
.cxh-proxy-test-facts code {
  overflow-wrap: anywhere;
}
</style>

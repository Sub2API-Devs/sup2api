<script setup lang="ts">
// The answer of the account editor's proxy test (useAccountProxyTest): what
// was reached through the proxy, from where and how fast. A proxy whose exit
// IP the upstream's Cloudflare / WAF turns away connects, but is of no use: a
// warning of its own.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SAlert, SCode } from '@sub2api/ui'
import { localizedHalf } from '@/utils/bilingual'
import type { AccountProxyTestOutcome } from './useAccountProxyTest'

const props = defineProps<{ result: AccountProxyTestOutcome }>()
const { t, locale } = useI18n()

const TITLES: Record<AccountProxyTestOutcome['verdict'], string> = {
  reachable: 'reachable',
  edge_blocked: 'edgeBlocked',
  proxy_error: 'proxyError',
  upstream_error: 'upstreamError',
  invalid_proxy: 'invalidProxy',
  not_run: 'notRun'
}
/** Not ok, whatever the verdict says, is no success. */
const verdict = computed(() => (props.result.verdict === 'reachable' && !props.result.ok ? 'upstream_error' : props.result.verdict))
const tone = computed(() => (verdict.value === 'reachable' ? 'success' : verdict.value === 'edge_blocked' ? 'warning' : 'danger'))
const title = computed(() => t(`accounts.proxyTest.${TITLES[verdict.value] ?? 'upstreamError'}`, { status: props.result.status_code || 403 }))
const message = computed(() => localizedHalf(props.result.message ?? '', locale.value))
const facts = computed(() => {
  const r = props.result
  return [
    { label: t('accounts.proxyTest.exitIp'), value: r.ip },
    { label: t('accounts.proxyTest.location'), value: [r.location?.country_code, r.location?.timezone].filter(Boolean).join(' · ') },
    { label: t('accounts.proxyTest.target'), value: r.target },
    { label: t('accounts.proxyTest.via'), value: r.via },
    { label: 'HTTP', value: r.status_code ? String(r.status_code) : '' },
    { label: t('accounts.proxyTest.latency'), value: r.latency_ms > 0 ? `${r.latency_ms} ms` : '' },
    { label: t('accounts.proxyTest.errorCode'), value: r.error_code }
  ].filter((f): f is { label: string; value: string } => !!f.value)
})
</script>

<template>
  <SAlert dense :tone="tone" :title="title" data-testid="proxy-test-result" :data-verdict="result.verdict">
    <p v-if="message" class="break-words">{{ message }}</p>
    <p v-if="facts.length" class="flex flex-wrap gap-x-3 gap-y-0.5">
      <span v-for="f in facts" :key="f.label">{{ f.label }}: <SCode inline :text="f.value" /></span>
    </p>
  </SAlert>
</template>

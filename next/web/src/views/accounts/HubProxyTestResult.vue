<script setup lang="ts">
// What a Hub's helper process found at the official upstream through the
// proxy (useHubProxyTest). A proxy whose exit IP the upstream's Cloudflare /
// WAF turns away connects, but is of no use: a warning of its own.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SAlert, SCode } from '@sub2api/ui'
import { localizedHalf } from '@/utils/bilingual'
import type { HubProxyOutcome } from './useHubProxyTest'

const props = defineProps<{ result: HubProxyOutcome }>()
const { t, locale } = useI18n()

const TITLES: Record<HubProxyOutcome['verdict'], string> = {
  reachable: 'reachable',
  edge_blocked: 'edgeBlocked',
  proxy_error: 'proxyError',
  upstream_error: 'upstreamError',
  invalid_proxy: 'invalidProxy',
  not_run: 'notRun'
}
const reachable = computed(() => props.result.ok && props.result.verdict === 'reachable')
/** Not ok, whatever the verdict says, is no success. */
const verdict = computed(() => (props.result.verdict === 'reachable' && !props.result.ok ? 'upstream_error' : props.result.verdict))
const tone = computed(() => (reachable.value ? 'success' : verdict.value === 'edge_blocked' ? 'warning' : 'danger'))
const title = computed(() => t(`accounts.hubProxyTest.${TITLES[verdict.value] ?? 'upstreamError'}`, { status: props.result.status_code || 403 }))
const message = computed(() => localizedHalf(props.result.message ?? '', locale.value))
const facts = computed(() => {
  const r = props.result
  if (r.verdict === 'not_run') return []
  return [
    { label: t('accounts.hubProxyTest.helper'), value: [r.hub, r.helper].filter(Boolean).join(' · ') },
    { label: t('accounts.hubProxyTest.target'), value: r.target },
    { label: 'HTTP', value: r.status_code ? String(r.status_code) : '' },
    { label: t('accounts.hubProxyTest.latency'), value: `${r.latency_ms} ms` },
    { label: t('accounts.hubProxyTest.errorCode'), value: r.error_code }
  ].filter((f): f is { label: string; value: string } => !!f.value)
})
</script>

<template>
  <SAlert dense :tone="tone" :title="title" data-testid="proxy-hub-result" :data-verdict="result.verdict">
    <p v-if="message" class="break-words">{{ message }}</p>
    <p v-if="facts.length" class="flex flex-wrap gap-x-3 gap-y-0.5">
      <span v-for="f in facts" :key="f.label">{{ f.label }}: <SCode inline :text="f.value" /></span>
    </p>
  </SAlert>
</template>

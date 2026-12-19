<script setup lang="ts">
// Compact summary of an account's bound proxy: its URL with any stored password
// partially masked (omitting userinfo altogether when none is configured), its
// detected exit IP, and actions to reveal or copy the full URL when the caller
// can manage the proxy (CONTRACTS §15.4, §80.2).
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { api } from '@sub2api/host'
import { SBadge, SCode, SHint, SLink, toast } from '@sub2api/ui'
import { useProxyById } from '@/composables/lookups'
import { PROXY_ACTIONS, useScope } from '@/composables/useScope'
import { copyText } from '@/utils/clipboard'
import { notifyError } from '@/utils/errors'
import { formatProxyDisplayURL } from '@/utils/proxyUrl'

const props = defineProps<{ proxyId: number | null | undefined; showId?: boolean }>()
const { t } = useI18n()
const scope = useScope()

const proxy = useProxyById(() => props.proxyId)
const revealedUrl = ref('')
const revealing = ref(false)
const copying = ref(false)

watch(
  () => props.proxyId,
  () => {
    revealedUrl.value = ''
  }
)

const maskedUrl = computed(() => (proxy.value ? formatProxyDisplayURL(proxy.value) : ''))
const baseAddr = computed(() =>
  proxy.value ? formatProxyDisplayURL({ protocol: proxy.value.protocol, host: proxy.value.host, port: proxy.value.port }) : ''
)
const displayUrl = computed(() => revealedUrl.value || maskedUrl.value)
const customName = computed(() => {
  const n = proxy.value?.name?.trim()
  return !!n && n !== maskedUrl.value && n !== baseAddr.value
})

const canManage = computed(() => !!proxy.value && scope.can(proxy.value, PROXY_ACTIONS.manage))
const canReveal = computed(() => !!proxy.value?.has_password && canManage.value)
const canCopy = computed(() => !!proxy.value && (!proxy.value.has_password || canManage.value))

async function toggleReveal() {
  if (revealedUrl.value) {
    revealedUrl.value = ''
    return
  }
  if (!proxy.value || revealing.value) return
  const id = proxy.value.id
  revealing.value = true
  try {
    const { url } = await api.post<{ url: string }>(`/proxies/${id}/reveal-url`)
    if (props.proxyId === id) revealedUrl.value = url
  } catch (e) {
    notifyError(e)
  } finally {
    revealing.value = false
  }
}

async function copyUrl() {
  if (!proxy.value || copying.value) return
  const current = proxy.value
  if (!current.has_password || revealedUrl.value) {
    const ok = await copyText(revealedUrl.value || maskedUrl.value)
    toast(t(ok ? 'common.copied' : 'proxies.copyFailed'), ok ? 'success' : 'error')
    return
  }
  copying.value = true
  try {
    const { url } = await api.post<{ url: string }>(`/proxies/${current.id}/reveal-url`)
    const ok = await copyText(url)
    if (!ok && props.proxyId === current.id) revealedUrl.value = url
    toast(t(ok ? 'common.copied' : 'proxies.copyFailed'), ok ? 'success' : 'error')
  } catch (e) {
    notifyError(e)
  } finally {
    copying.value = false
  }
}
</script>

<template>
  <div v-if="proxy" class="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs" data-testid="proxy-selected-info">
    <span v-if="showId" class="font-mono text-fg-subtle">#{{ proxy.id }}</span>
    <span v-if="showId && customName" class="text-fg">{{ proxy.name }}</span>
    <SCode inline :text="displayUrl" data-testid="proxy-display-url" />
    <SHint v-if="proxy.real_ip" inline size="xs">{{ t('proxies.exitIp') }}: <SCode inline :text="proxy.real_ip" /></SHint>
    <SBadge v-if="proxy.status && proxy.status !== 'active'" tone="warning" size="xs">{{ t('common.disabled') }}</SBadge>
    <span v-if="canReveal || canCopy" class="inline-flex items-center gap-2">
      <SLink
        v-if="canReveal"
        as="button"
        class="text-xs"
        :disabled="revealing"
        :title="revealedUrl ? undefined : t('proxies.revealHint')"
        data-testid="proxy-reveal-toggle"
        @click="toggleReveal"
      >
        {{ revealedUrl ? t('proxies.hideUrl') : t('common.view') }}
      </SLink>
      <SLink
        v-if="canCopy"
        as="button"
        class="text-xs"
        :disabled="copying"
        :title="t('proxies.copyHint')"
        data-testid="proxy-copy-url"
        @click="copyUrl"
      >
        {{ t('common.copy') }}
      </SLink>
    </span>
  </div>
  <SHint v-else-if="showId && proxyId" inline size="xs" class="font-mono">#{{ proxyId }}</SHint>
</template>

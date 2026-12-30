<script setup lang="ts">
// The proxy row of the account editor's basics (useProxyChoice): pick an
// existing proxy, or paste a URL and test it (a working one is saved and
// selected). A type with a Hub has either one tested there instead
// (useHubProxyTest), the result below the field. v-model is the form's proxy_id.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SButton, SField, SHint, SInput, SSegmented } from '@sub2api/ui'
import ProxyPicker from '@/components/ProxyPicker.vue'
import AccountProxySummary from './AccountProxySummary.vue'
import HubProxyTestResult from './HubProxyTestResult.vue'
import type { ProxyChoice } from './useProxyChoice'

const props = defineProps<{ proxy: ProxyChoice; required?: boolean }>()
const proxyId = defineModel<number | null>({ required: true })
const { t } = useI18n()
const { mode, url, error, urlHint, probing, probed, showProbed, hubTest } = props.proxy
const { available: viaHub, permitted, canTest, testing, result: hubResult } = hubTest
const testPasted = () => (viaHub.value ? hubTest.test() : props.proxy.probe())
const modeOptions = computed(() => [
  { value: 'existing', label: t('accounts.proxyPickExisting') },
  ...(props.proxy.canPasteUrl.value ? [{ value: 'url', label: t('accounts.proxyPasteUrl') }] : [])
])
const testLabel = computed(() => t(testing.value ? 'accounts.hubProxyTest.testing' : 'accounts.hubProxyTest.button'))
const testTitle = computed(() =>
  permitted.value ? t('accounts.hubProxyTest.hint') : t('accounts.hubProxyTest.noPermission', { permission: props.proxy.hubTest.permission.value })
)
</script>

<template>
  <div data-testid="proxy-field">
    <div class="mb-1.5 flex flex-wrap items-center justify-between gap-2">
      <span class="text-sm font-medium text-fg">{{ t('accounts.proxy') }}<span v-if="required" class="ml-0.5 text-red-500" aria-hidden="true">*</span></span>
      <SSegmented v-if="modeOptions.length > 1" :model-value="mode" :options="modeOptions" size="sm" :aria-label="t('accounts.proxy')" data-testid="proxy-mode" @update:model-value="proxy.setMode(String($event))" />
    </div>
    <SField :error="error">
      <div v-if="mode === 'existing'" class="flex gap-2">
        <ProxyPicker v-model="proxyId" class="min-w-0 flex-1" />
        <SButton v-if="viaHub" :disabled="!canTest" :loading="testing" :title="testTitle" data-testid="proxy-hub-test" @click="hubTest.test">{{ testLabel }}</SButton>
      </div>
      <div v-else class="flex gap-2">
        <SInput v-model="url" class="flex-1" mono autocomplete="off" spellcheck="false" data-testid="proxy-url" placeholder="socks5://user:pass@host:port" @keydown.enter.prevent="testPasted" />
        <SButton v-if="viaHub" :disabled="!canTest" :loading="testing" :title="testTitle" data-testid="proxy-hub-test" @click="hubTest.test">{{ testLabel }}</SButton>
        <SButton v-else :disabled="!url.trim()" :loading="probing" data-testid="proxy-url-probe" @click="proxy.probe">
          {{ probing ? t('proxies.probing') : t('proxies.probeProxy') }}
        </SButton>
      </div>
      <template v-if="mode === 'url'" #hint>
        <SHint v-if="urlHint" inline size="xs" tone="warning" data-testid="proxy-url-hint">{{ urlHint }}</SHint>
        <template v-else>{{ t(viaHub ? 'accounts.hubProxyTest.urlHint' : 'accounts.proxyUrlHint') }}</template>
      </template>
    </SField>
    <HubProxyTestResult v-if="hubResult" :result="hubResult" class="mt-1.5" />
    <AccountProxySummary v-if="mode === 'existing' && proxyId" :proxy-id="proxyId" class="mt-1.5" />
    <SHint v-if="showProbed" tone="success" size="xs" class="mt-1" role="status" data-testid="proxy-probe-result">
      {{ t(probed!.created ? 'accounts.proxyProbeCreated' : 'accounts.proxyProbeReused', { protocol: probed!.protocol, ip: probed!.ip, id: probed!.id }) }}
    </SHint>
  </div>
</template>

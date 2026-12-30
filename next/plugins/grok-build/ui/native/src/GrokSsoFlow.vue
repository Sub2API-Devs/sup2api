<script setup lang="ts">
import { ref } from 'vue'
import { SAlert, SButton, SField, SSecretInput } from '@sub2api/ui'
import type { ProxyTicketSource } from '@sub2api/host'
import { useLatest } from '@subhub/plugin-ui'
import {
  convertSSO,
  errorMessage,
  useGrokBuildHost,
  type AuthorizedAccount,
  type AuthPayload,
} from './host'

const props = defineProps<{
  proxyTicket?: ProxyTicketSource
  auth: AuthPayload
}>()

const emit = defineEmits<{
  (e: 'authorized', account: AuthorizedAccount): void
}>()

const host = useGrokBuildHost()
const t = host.t

// Used once by Grok Hub; never part of the v-model.
const ssoInput = ref('')
const busy = ref(false)
// Raw failure: localized where it is shown, so it follows a language switch.
const failure = ref<unknown>(null)

const latest = useLatest()

async function onConvert() {
  if (!ssoInput.value.trim() || busy.value) return
  const current = latest.next()
  busy.value = true
  failure.value = null
  try {
    const res = await convertSSO(props.auth, ssoInput.value, await props.proxyTicket?.())
    if (!current()) return
    ssoInput.value = ''
    busy.value = false
    emit('authorized', res)
  } catch (err: unknown) {
    if (!current()) return
    failure.value = err
    busy.value = false
  }
}
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-sso-flow">
    <SAlert tone="warning" dense data-testid="grok-build-sso-notice">{{ t('auth.ssoOffByDefault') }}</SAlert>
    <SAlert v-if="failure" tone="danger" dense data-testid="grok-build-sso-error">
      <span class="grok-build-break">{{ errorMessage(failure, t('actionFailed')) }}</span>
    </SAlert>

    <SField :label="t('auth.ssoLabel')" :hint="t('auth.ssoHint')">
      <SSecretInput
        v-model="ssoInput"
        :disabled="busy"
        :placeholder="t('auth.ssoPlaceholder')"
        data-testid="grok-build-sso-input"
      />
    </SField>

    <div class="grok-build-row">
      <SButton
        type="button"
        variant="primary"
        :loading="busy"
        :disabled="!ssoInput.trim()"
        data-testid="grok-build-sso-convert"
        @click="onConvert"
      >
        {{ t('auth.convertSSO') }}
      </SButton>
    </div>
  </div>
</template>

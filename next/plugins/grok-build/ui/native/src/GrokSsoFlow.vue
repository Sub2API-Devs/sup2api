<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { SAlert, SButton, SField, SSecretInput } from '@sub2api/ui'
import type { ProxyTicketSource } from '@sub2api/host'
import {
  convertSSO,
  formatError,
  useGrokBuildHost,
  type GrokCredentials,
  type IdentityOverrides,
} from './host'

const props = defineProps<{
  proxyTicket?: ProxyTicketSource
  overrides: IdentityOverrides
}>()

const emit = defineEmits<{
  (e: 'authorized', creds: GrokCredentials): void
  (e: 'busy', busy: boolean): void
}>()

const host = useGrokBuildHost()
const t = host.t

// Web SSO cookie is strictly ephemeral and never persisted to v-model.
const ssoInput = ref('')
const busy = ref(false)
const errorMsg = ref('')

let generation = 0
onBeforeUnmount(() => {
  generation++
})

function setBusy(next: boolean) {
  busy.value = next
  emit('busy', next)
}

async function onConvert() {
  if (!ssoInput.value.trim()) return
  const gen = ++generation
  setBusy(true)
  errorMsg.value = ''
  try {
    const res = await convertSSO(ssoInput.value, props.proxyTicket, props.overrides)
    if (gen !== generation) return
    ssoInput.value = ''
    setBusy(false)
    emit('authorized', res.credentials)
  } catch (err: unknown) {
    if (gen !== generation) return
    errorMsg.value = formatError(err, t('auth.actionFailed'))
    setBusy(false)
  }
}

function reset() {
  generation++
  ssoInput.value = ''
  errorMsg.value = ''
  setBusy(false)
}

defineExpose({ reset })
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-sso-flow">
    <SAlert v-if="errorMsg" tone="danger" dense>{{ errorMsg }}</SAlert>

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

<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { SAlert, SButton, SCopyButton, SField, SHint, SInput, SLink, SSwitch } from '@sub2api/ui'
import type { ProxyTicketSource } from '@sub2api/host'
import {
  exchangeOAuth,
  formatError,
  startOAuth,
  useGrokBuildHost,
  type GrokCredentials,
  type IdentityOverrides,
  type OAuthStartResponse,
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

const team = ref(false)
const session = ref<OAuthStartResponse | null>(null)
const callbackInput = ref('')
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

async function onStart() {
  const gen = ++generation
  setBusy(true)
  errorMsg.value = ''
  try {
    const res = await startOAuth(team.value)
    if (gen !== generation) return
    session.value = res
    callbackInput.value = ''
  } catch (err: unknown) {
    if (gen !== generation) return
    errorMsg.value = formatError(err, t('auth.actionFailed'))
  } finally {
    if (gen === generation) setBusy(false)
  }
}

async function onExchange() {
  if (!session.value || !callbackInput.value.trim()) return
  const gen = ++generation
  setBusy(true)
  errorMsg.value = ''
  try {
    const res = await exchangeOAuth(
      session.value.session_id,
      callbackInput.value,
      props.proxyTicket,
      props.overrides
    )
    if (gen !== generation) return
    session.value = null
    callbackInput.value = ''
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
  session.value = null
  callbackInput.value = ''
  errorMsg.value = ''
  setBusy(false)
}

defineExpose({ reset })
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-oauth-flow">
    <SAlert v-if="errorMsg" tone="danger" dense>{{ errorMsg }}</SAlert>

    <SField :hint="t('auth.teamHint')" size="sm">
      <SSwitch v-model="team" :disabled="busy" :label="t('auth.teamLabel')" data-testid="grok-build-oauth-team" />
    </SField>

    <div class="grok-build-row">
      <SButton type="button" variant="primary" :loading="busy" data-testid="grok-build-oauth-start" @click="onStart">
        {{ t('auth.startOAuth') }}
      </SButton>
      <template v-if="session">
        <SLink :href="session.authorize_url" external data-testid="grok-build-oauth-open">
          {{ t('auth.openOAuth') }}
        </SLink>
        <SCopyButton
          :text="session.authorize_url"
          :label="t('auth.copyLink')"
          variant="secondary"
          size="sm"
          data-testid="grok-build-oauth-copy"
        />
      </template>
    </div>

    <template v-if="session">
      <SField :label="t('auth.callbackLabel')">
        <SInput
          v-model="callbackInput"
          mono
          autocomplete="off"
          :disabled="busy"
          :placeholder="t('auth.callbackPlaceholder')"
          data-testid="grok-build-oauth-callback"
          @keydown.enter.prevent="onExchange"
        />
      </SField>
      <div class="grok-build-row">
        <SButton
          type="button"
          variant="primary"
          :loading="busy"
          :disabled="!callbackInput.trim()"
          data-testid="grok-build-oauth-exchange"
          @click="onExchange"
        >
          {{ t('auth.exchangeCode') }}
        </SButton>
      </div>
    </template>
  </div>
</template>

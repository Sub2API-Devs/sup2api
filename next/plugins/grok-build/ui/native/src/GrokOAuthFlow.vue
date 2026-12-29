<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { SAlert, SButton, SCopyButton, SField, SInput, SLink, SSwitch } from '@sub2api/ui'
import type { ProxyTicketSource } from '@sub2api/host'
import { isHttpsUrl } from './flow'
import {
  exchangeOAuth,
  errorMessage,
  startOAuth,
  useGrokBuildHost,
  type AuthorizedAccount,
  type AuthPayload,
  type OAuthStartResponse,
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

const team = ref(false)
const session = ref<OAuthStartResponse | null>(null)
const callbackInput = ref('')
const busy = ref(false)
// Raw failure: localized where it is shown, so it follows a language switch.
const failure = ref<unknown>(null)

let generation = 0
onBeforeUnmount(() => {
  generation++
})

async function onStart() {
  const gen = ++generation
  busy.value = true
  failure.value = null
  try {
    const res = await startOAuth(props.auth, team.value, props.proxyTicket)
    if (gen !== generation) return
    if (!isHttpsUrl(res.authorize_url)) throw new Error(t('auth.unsafeUrl'))
    session.value = res
    callbackInput.value = ''
  } catch (err: unknown) {
    if (gen !== generation) return
    failure.value = err
  } finally {
    if (gen === generation) busy.value = false
  }
}

async function onExchange() {
  if (!session.value || !callbackInput.value.trim()) return
  const gen = ++generation
  busy.value = true
  failure.value = null
  try {
    const res = await exchangeOAuth(props.auth, session.value.session_id, callbackInput.value, props.proxyTicket)
    if (gen !== generation) return
    session.value = null
    callbackInput.value = ''
    busy.value = false
    emit('authorized', res)
  } catch (err: unknown) {
    if (gen !== generation) return
    failure.value = err
    busy.value = false
  }
}
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-oauth-flow">
    <SAlert v-if="failure" tone="danger" dense data-testid="grok-build-oauth-error">
      <span class="grok-build-break">{{ errorMessage(failure, t('actionFailed')) }}</span>
    </SAlert>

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

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { SAlert, SBadge, SButton, SDescItem, SDescriptions, SField, SHint, SInput } from '@sub2api/ui'
import type { ProxyTicketSource } from '@sub2api/host'
import {
  convertSSO,
  exchangeOAuth,
  pollDevice,
  startDevice,
  startOAuth,
  useGrokBuildHost,
  type DeviceStartResponse,
  type GrokCredentials,
  type IdentityOverrides,
  type OAuthStartResponse,
} from './host'

const props = withDefaults(
  defineProps<{
    modelValue: Record<string, unknown> | null | undefined
    mode?: 'create' | 'edit'
    account?: ({ id?: number; type?: string } & Record<string, unknown>) | null
    errors?: Record<string, string>
    accountType: { type: string }
    proxyTicket?: ProxyTicketSource
  }>(),
  { mode: 'create', account: null, errors: () => ({}) }
)

const emit = defineEmits<{ (e: 'update:modelValue', value: Record<string, unknown>): void }>()
const host = useGrokBuildHost()
const t = host.t

const type = computed(() => props.accountType.type)
const isApiKey = computed(() => type.value === 'grok_apikey')
const editing = computed(() => props.mode === 'edit')

const original = ref<Record<string, unknown>>({ ...(props.modelValue || {}) })
const fresh = ref<GrokCredentials | null>(null)
const reauthOpen = ref(false)
const busy = ref(false)
const errorMsg = ref('')

// OAuth PKCE state
const oauthSession = ref<OAuthStartResponse | null>(null)
const callbackInput = ref('')

// Device Code state with automatic interval polling & countdown
const deviceSession = ref<DeviceStartResponse | null>(null)
const deviceStatus = ref('')
const deviceRemainingSec = ref(0)
let pollGeneration = 0
let pollTimer: ReturnType<typeof setTimeout> | null = null
let countdownTimer: ReturnType<typeof setInterval> | null = null

function stopDevicePolling() {
  pollGeneration++
  if (pollTimer) {
    clearTimeout(pollTimer)
    pollTimer = null
  }
  if (countdownTimer) {
    clearInterval(countdownTimer)
    countdownTimer = null
  }
}

onBeforeUnmount(stopDevicePolling)

function currentOverrides(): IdentityOverrides {
  return {
    client_version: clientVersionInput.value,
    client_identifier: clientIdentifierInput.value,
    user_agent: userAgentInput.value,
  }
}

// Web SSO state (ephemeral, never written to v-model)
const ssoInput = ref('')

// API Key / Base URL / optional per-account identity overrides
const apiKeyInput = ref(String(props.modelValue?.api_key ?? ''))
const baseUrlInput = ref(String(props.modelValue?.base_url ?? ''))
const clientVersionInput = ref(String(props.modelValue?.client_version ?? ''))
const clientIdentifierInput = ref(String(props.modelValue?.client_identifier ?? ''))
const userAgentInput = ref(String(props.modelValue?.user_agent ?? ''))

const hasToken = computed(() => {
  const cur = (props.modelValue || {}) as Record<string, unknown>
  if (isApiKey.value) return String(cur.api_key || '').trim().length > 0
  return String(cur.access_token || '').trim().length > 0
})

const currentEmail = computed(() => String(fresh.value?.email ?? props.modelValue?.email ?? ''))
const currentUserId = computed(() => String(fresh.value?.user_id ?? props.modelValue?.user_id ?? ''))

watch(
  () => [props.account?.id, type.value] as const,
  () => {
    stopDevicePolling()
    original.value = { ...(props.modelValue || {}) }
    fresh.value = null
    reauthOpen.value = false
    busy.value = false
    errorMsg.value = ''
    oauthSession.value = null
    callbackInput.value = ''
    deviceSession.value = null
    deviceStatus.value = ''
    deviceRemainingSec.value = 0
    ssoInput.value = ''
    apiKeyInput.value = String(props.modelValue?.api_key ?? '')
    baseUrlInput.value = String(props.modelValue?.base_url ?? '')
    clientVersionInput.value = String(props.modelValue?.client_version ?? '')
    clientIdentifierInput.value = String(props.modelValue?.client_identifier ?? '')
    userAgentInput.value = String(props.modelValue?.user_agent ?? '')
  }
)

function emitMerged(patch: Record<string, unknown>) {
  const next: Record<string, unknown> = { ...(props.modelValue || {}), ...patch }
  const setOrDel = (k: string, raw: string) => {
    const v = raw.trim()
    if (v) next[k] = v
    else delete next[k]
  }
  setOrDel('base_url', baseUrlInput.value)
  if (!isApiKey.value) {
    setOrDel('client_version', clientVersionInput.value)
    setOrDel('client_identifier', clientIdentifierInput.value)
    setOrDel('user_agent', userAgentInput.value)
  }
  delete next.sso_token
  emit('update:modelValue', next)
}

function onApiKeyChange(val: string | number | FileList | null) {
  const s = String(val ?? '')
  apiKeyInput.value = s
  emitMerged({ api_key: s.trim() })
}

function onBaseUrlChange(val: string | number | FileList | null) {
  baseUrlInput.value = String(val ?? '')
  emitMerged({})
}

function onClientVersionChange(val: string | number | FileList | null) {
  clientVersionInput.value = String(val ?? '')
  emitMerged({})
}

function onClientIdentifierChange(val: string | number | FileList | null) {
  clientIdentifierInput.value = String(val ?? '')
  emitMerged({})
}

function onUserAgentChange(val: string | number | FileList | null) {
  userAgentInput.value = String(val ?? '')
  emitMerged({})
}

async function onStartOAuth() {
  busy.value = true
  errorMsg.value = ''
  try {
    oauthSession.value = await startOAuth(false)
  } catch (err: unknown) {
    errorMsg.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function onExchangeOAuth() {
  if (!oauthSession.value) return
  busy.value = true
  errorMsg.value = ''
  try {
    const res = await exchangeOAuth(
      oauthSession.value.session_id,
      callbackInput.value,
      props.proxyTicket,
      currentOverrides()
    )
    fresh.value = res.credentials
    reauthOpen.value = false
    emitMerged(res.credentials as Record<string, unknown>)
  } catch (err: unknown) {
    errorMsg.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

function scheduleDevicePoll(gen: number, intervalSec: number) {
  if (gen !== pollGeneration) return
  const delayMs = Math.max(1, intervalSec) * 1000
  pollTimer = setTimeout(() => void runDevicePoll(gen), delayMs)
}

async function onStartDevice() {
  stopDevicePolling()
  const gen = pollGeneration
  busy.value = true
  errorMsg.value = ''
  deviceStatus.value = ''
  try {
    const s = await startDevice(props.proxyTicket, false, currentOverrides())
    if (gen !== pollGeneration) return
    deviceSession.value = s
    deviceStatus.value = t('auth.devicePending')
    deviceRemainingSec.value = Math.max(0, Number(s.expires_in) || 900)
    countdownTimer = setInterval(() => {
      if (deviceRemainingSec.value <= 1) {
        deviceRemainingSec.value = 0
        stopDevicePolling()
        deviceStatus.value = ''
        errorMsg.value = t('auth.deviceExpired')
        return
      }
      deviceRemainingSec.value -= 1
    }, 1000)
    scheduleDevicePoll(gen, s.interval || 5)
  } catch (err: unknown) {
    if (gen !== pollGeneration) return
    errorMsg.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

async function runDevicePoll(gen: number) {
  if (!deviceSession.value || gen !== pollGeneration) return
  try {
    const res = await pollDevice(deviceSession.value.session_id, props.proxyTicket, currentOverrides())
    if (gen !== pollGeneration) return
    if (res.status === 'complete' && res.credentials) {
      stopDevicePolling()
      fresh.value = res.credentials
      reauthOpen.value = false
      deviceStatus.value = ''
      emitMerged(res.credentials as Record<string, unknown>)
      return
    }
    deviceStatus.value = t('auth.devicePending')
    scheduleDevicePoll(gen, res.interval || deviceSession.value.interval || 5)
  } catch (err: unknown) {
    if (gen !== pollGeneration) return
    stopDevicePolling()
    errorMsg.value = err instanceof Error ? err.message : String(err)
  }
}

async function onPollDevice() {
  if (!deviceSession.value) return
  if (pollTimer) {
    clearTimeout(pollTimer)
    pollTimer = null
  }
  busy.value = true
  errorMsg.value = ''
  try {
    await runDevicePoll(pollGeneration)
  } finally {
    busy.value = false
  }
}

async function onConvertSSO() {
  busy.value = true
  errorMsg.value = ''
  try {
    const res = await convertSSO(ssoInput.value, props.proxyTicket)
    ssoInput.value = ''
    fresh.value = res.credentials
    reauthOpen.value = false
    emitMerged(res.credentials as Record<string, unknown>)
  } catch (err: unknown) {
    errorMsg.value = err instanceof Error ? err.message : String(err)
  } finally {
    busy.value = false
  }
}

function validate(): boolean {
  errorMsg.value = ''
  if (isApiKey.value) {
    if (!hasToken.value) {
      errorMsg.value = t('auth.needApiKey')
      return false
    }
    return true
  }
  if (!hasToken.value) {
    errorMsg.value = t('auth.needAuth')
    return false
  }
  return true
}

defineExpose({ validate })
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-auth-form">
    <SAlert v-if="errorMsg" tone="danger">{{ errorMsg }}</SAlert>

    <template v-if="isApiKey">
      <SField :label="t('auth.apiKeyLabel')" :error="errors?.api_key">
        <SInput
          :model-value="apiKeyInput"
          type="password"
          mono
          autocomplete="off"
          :placeholder="t('auth.apiKeyPlaceholder')"
          data-testid="grok-build-api-key"
          @update:model-value="onApiKeyChange"
        />
      </SField>
    </template>

    <template v-else>
      <div v-if="(editing || fresh) && hasToken && !reauthOpen" class="grok-build-stack">
        <div class="grok-build-row">
          <SBadge tone="success">{{ t('auth.authorized') }}</SBadge>
          <SButton type="button" variant="secondary" @click="reauthOpen = true">
            {{ t('auth.reauthorize') }}
          </SButton>
        </div>
        <SDescriptions v-if="currentEmail || currentUserId">
          <SDescItem v-if="currentEmail" :label="t('auth.email')">{{ currentEmail }}</SDescItem>
          <SDescItem v-if="currentUserId" :label="t('auth.userId')">{{ currentUserId }}</SDescItem>
        </SDescriptions>
      </div>

      <div v-else class="grok-build-stack">
        <div v-if="editing && hasToken" class="grok-build-row">
          <SButton type="button" variant="secondary" @click="reauthOpen = false">
            {{ t('auth.cancelReauth') }}
          </SButton>
        </div>

        <template v-if="type === 'grok_oauth'">
          <div class="grok-build-row">
            <SButton type="button" :loading="busy" data-testid="grok-build-oauth-start" @click="onStartOAuth">
              {{ t('auth.startOAuth') }}
            </SButton>
            <a
              v-if="oauthSession"
              class="grok-build-link"
              :href="oauthSession.authorize_url"
              target="_blank"
              rel="noopener noreferrer"
            >
              {{ t('auth.openOAuth') }}
            </a>
          </div>
          <SField v-if="oauthSession" :label="t('auth.callbackLabel')">
            <SInput
              v-model="callbackInput"
              mono
              autocomplete="off"
              :placeholder="t('auth.callbackPlaceholder')"
              data-testid="grok-build-oauth-callback"
            />
          </SField>
          <div v-if="oauthSession" class="grok-build-row">
            <SButton type="button" :loading="busy" :disabled="!callbackInput.trim()" @click="onExchangeOAuth">
              {{ t('auth.exchangeCode') }}
            </SButton>
          </div>
        </template>

        <template v-else-if="type === 'grok_device'">
          <div class="grok-build-row">
            <SButton type="button" :loading="busy" data-testid="grok-build-device-start" @click="onStartDevice">
              {{ t('auth.startDevice') }}
            </SButton>
          </div>
          <template v-if="deviceSession">
            <div class="grok-build-row">
              <span>{{ t('auth.deviceCodeLabel') }}:</span>
              <span class="grok-build-code">{{ deviceSession.user_code }}</span>
            </div>
            <div class="grok-build-row">
              <span>{{ t('auth.deviceUrlLabel') }}:</span>
              <a
                class="grok-build-link"
                :href="deviceSession.verification_uri_complete || deviceSession.verification_uri"
                target="_blank"
                rel="noopener noreferrer"
              >
                {{ deviceSession.verification_uri_complete || deviceSession.verification_uri }}
              </a>
            </div>
            <SHint v-if="deviceStatus">
              {{ deviceStatus }}
              <span v-if="deviceRemainingSec > 0">
                ({{ t('auth.deviceCountdown') }}: {{ deviceRemainingSec }}s)
              </span>
            </SHint>
            <div class="grok-build-row">
              <SButton type="button" :loading="busy" @click="onPollDevice">
                {{ t('auth.pollDevice') }}
              </SButton>
            </div>
          </template>
        </template>

        <template v-else-if="type === 'grok_sso'">
          <SField :label="t('auth.ssoLabel')">
            <SInput
              v-model="ssoInput"
              type="password"
              mono
              autocomplete="off"
              :placeholder="t('auth.ssoPlaceholder')"
              data-testid="grok-build-sso-input"
            />
            <SHint>{{ t('auth.ssoHint') }}</SHint>
          </SField>
          <div class="grok-build-row">
            <SButton type="button" :loading="busy" :disabled="!ssoInput.trim()" @click="onConvertSSO">
              {{ t('auth.convertSSO') }}
            </SButton>
          </div>
        </template>
      </div>
    </template>

    <SField :label="t('auth.baseUrlLabel')" :error="errors?.base_url">
      <SInput
        :model-value="baseUrlInput"
        mono
        autocomplete="off"
        placeholder="https://cli-chat-proxy.grok.com/v1"
        data-testid="grok-build-base-url"
        @update:model-value="onBaseUrlChange"
      />
      <SHint>{{ t('auth.baseUrlHint') }}</SHint>
    </SField>

    <template v-if="!isApiKey">
      <SField :label="t('auth.clientVersionLabel')" :error="errors?.client_version">
        <SInput
          :model-value="clientVersionInput"
          mono
          autocomplete="off"
          placeholder="1.0.45"
          data-testid="grok-build-client-version"
          @update:model-value="onClientVersionChange"
        />
      </SField>
      <SField :label="t('auth.clientIdentifierLabel')" :error="errors?.client_identifier">
        <SInput
          :model-value="clientIdentifierInput"
          mono
          autocomplete="off"
          placeholder="grok-shell"
          data-testid="grok-build-client-identifier"
          @update:model-value="onClientIdentifierChange"
        />
      </SField>
      <SField :label="t('auth.userAgentLabel')" :error="errors?.user_agent">
        <SInput
          :model-value="userAgentInput"
          mono
          autocomplete="off"
          placeholder="grok-shell/1.0.45 (linux; x86_64)"
          data-testid="grok-build-user-agent"
          @update:model-value="onUserAgentChange"
        />
        <SHint>{{ t('auth.identityOverrideHint') }}</SHint>
      </SField>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { SAlert, SButton, SCopyButton, SField, SHint, SLink, SSwitch } from '@sub2api/ui'
import type { ProxyTicketSource } from '@sub2api/host'
import {
  formatError,
  pollDevice,
  startDevice,
  useGrokBuildHost,
  type DeviceStartResponse,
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

const team = ref(false)
const session = ref<DeviceStartResponse | null>(null)
const statusText = ref('')
const remainingSec = ref(0)
const busy = ref(false)
const errorMsg = ref('')

let pollGeneration = 0
let pollTimer: ReturnType<typeof setTimeout> | null = null
let countdownTimer: ReturnType<typeof setInterval> | null = null

const verificationUrl = computed(() =>
  session.value ? session.value.verification_uri_complete || session.value.verification_uri : ''
)

function setBusy(next: boolean) {
  busy.value = next
  emit('busy', next || Boolean(session.value && statusText.value))
}

function stopTimers() {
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

onBeforeUnmount(stopTimers)

function schedulePoll(gen: number, intervalSec: number) {
  if (gen !== pollGeneration) return
  if (pollTimer) clearTimeout(pollTimer)
  pollTimer = setTimeout(() => void executePoll(gen), Math.max(1, intervalSec) * 1000)
}

async function onStart() {
  stopTimers()
  const gen = pollGeneration
  setBusy(true)
  errorMsg.value = ''
  statusText.value = ''
  session.value = null
  try {
    const s = await startDevice(props.proxyTicket, team.value, props.overrides)
    if (gen !== pollGeneration) return
    session.value = s
    statusText.value = t('auth.devicePending')
    remainingSec.value = Math.max(0, Number(s.expires_in) || 900)
    countdownTimer = setInterval(() => {
      if (remainingSec.value <= 1) {
        remainingSec.value = 0
        stopTimers()
        statusText.value = ''
        errorMsg.value = t('auth.deviceExpired')
        setBusy(false)
        return
      }
      remainingSec.value -= 1
    }, 1000)
    schedulePoll(gen, s.interval || 5)
  } catch (err: unknown) {
    if (gen !== pollGeneration) return
    errorMsg.value = formatError(err, t('auth.actionFailed'))
  } finally {
    if (gen === pollGeneration) setBusy(false)
  }
}

async function executePoll(gen: number) {
  if (!session.value || gen !== pollGeneration) return
  try {
    const res = await pollDevice(session.value.session_id, props.proxyTicket, props.overrides)
    if (gen !== pollGeneration) return
    if (res.status === 'complete' && res.credentials) {
      stopTimers()
      session.value = null
      statusText.value = ''
      setBusy(false)
      emit('authorized', res.credentials)
      return
    }
    statusText.value = t('auth.devicePending')
    schedulePoll(gen, res.interval || session.value.interval || 5)
  } catch (err: unknown) {
    if (gen !== pollGeneration) return
    stopTimers()
    statusText.value = ''
    errorMsg.value = formatError(err, t('auth.actionFailed'))
    setBusy(false)
  }
}

async function onManualPoll() {
  if (!session.value) return
  if (pollTimer) {
    clearTimeout(pollTimer)
    pollTimer = null
  }
  setBusy(true)
  errorMsg.value = ''
  try {
    await executePoll(pollGeneration)
  } finally {
    setBusy(false)
  }
}

function reset() {
  stopTimers()
  session.value = null
  statusText.value = ''
  remainingSec.value = 0
  errorMsg.value = ''
  setBusy(false)
}

defineExpose({ reset })
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-device-flow">
    <SAlert v-if="errorMsg" tone="danger" dense>{{ errorMsg }}</SAlert>

    <SField :hint="t('auth.teamHint')" size="sm">
      <SSwitch v-model="team" :disabled="busy" :label="t('auth.teamLabel')" data-testid="grok-build-device-team" />
    </SField>

    <div class="grok-build-row">
      <SButton type="button" variant="primary" :loading="busy" data-testid="grok-build-device-start" @click="onStart">
        {{ t('auth.startDevice') }}
      </SButton>
    </div>

    <template v-if="session">
      <div class="grok-build-row">
        <span>{{ t('auth.deviceCodeLabel') }}:</span>
        <code class="grok-build-code" data-testid="grok-build-device-code">{{ session.user_code }}</code>
        <SCopyButton
          :text="session.user_code"
          :label="t('auth.copyCode')"
          variant="secondary"
          size="sm"
          data-testid="grok-build-device-copy"
        />
      </div>
      <div class="grok-build-row">
        <span>{{ t('auth.deviceUrlLabel') }}:</span>
        <SLink :href="verificationUrl" external class="grok-build-break" data-testid="grok-build-device-url">
          {{ verificationUrl }}
        </SLink>
        <SCopyButton
          :text="verificationUrl"
          :label="t('auth.copyLink')"
          icon-only
          variant="secondary"
          size="sm"
        />
      </div>
      <SHint v-if="statusText">
        {{ statusText }}
        <span v-if="remainingSec > 0" class="grok-build-num grok-build-muted">
          ({{ t('auth.deviceCountdown') }}: {{ remainingSec }}s)
        </span>
      </SHint>
      <div class="grok-build-row">
        <SButton type="button" variant="secondary" :loading="busy" data-testid="grok-build-device-poll" @click="onManualPoll">
          {{ t('auth.pollDevice') }}
        </SButton>
      </div>
    </template>
  </div>
</template>

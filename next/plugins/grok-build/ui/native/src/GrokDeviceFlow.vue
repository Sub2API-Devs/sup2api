<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { SAlert, SButton, SCopyButton, SField, SHint, SLink, SSwitch } from '@sub2api/ui'
import type { ProxyTicketSource } from '@sub2api/host'
import { isHttpsUrl, isTransient } from './flow'
import {
  errorMessage,
  pollDevice,
  startDevice,
  useGrokBuildHost,
  type DeviceStartResponse,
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

const team = ref(false)
const session = ref<DeviceStartResponse | null>(null)
const waiting = ref(false)
const remainingSec = ref(0)
const busy = ref(false)
// Raw failure: localized where it is shown, so it follows a language switch.
const failure = ref<unknown>(null)

/** How many polls in a row may fail on the way before the flow gives up. */
const MAX_TRANSIENT_FAILURES = 3

let pollGeneration = 0
let transientFailures = 0
/** A poll is on its way: the timer and the button must not send a second one. */
const pollingBusy = ref(false)
let latestPoll = 0
let pollTimer: ReturnType<typeof setTimeout> | null = null
let countdownTimer: ReturnType<typeof setInterval> | null = null

const verificationUrl = computed(() =>
  session.value ? session.value.verification_uri_complete || session.value.verification_uri : ''
)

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
  busy.value = true
  failure.value = null
  waiting.value = false
  session.value = null
  transientFailures = 0
  latestPoll++
  pollingBusy.value = false
  try {
    const s = await startDevice(props.auth, team.value, props.proxyTicket)
    if (gen !== pollGeneration) return
    if (!isHttpsUrl(s.verification_uri_complete || s.verification_uri)) throw new Error(t('auth.unsafeUrl'))
    session.value = s
    waiting.value = true
    remainingSec.value = Math.max(0, Number(s.expires_in) || 900)
    countdownTimer = setInterval(() => {
      if (remainingSec.value <= 1) {
        remainingSec.value = 0
        stopTimers()
        waiting.value = false
        session.value = null
        failure.value = new Error(t('auth.deviceExpired'))
        busy.value = false
        return
      }
      remainingSec.value -= 1
    }, 1000)
    schedulePoll(gen, s.interval || 5)
  } catch (err: unknown) {
    if (gen !== pollGeneration) return
    failure.value = err
  } finally {
    if (gen === pollGeneration) busy.value = false
  }
}

async function executePoll(gen: number) {
  if (!session.value || gen !== pollGeneration || pollingBusy.value) return
  const poll = ++latestPoll
  pollingBusy.value = true
  try {
    const res = await pollDevice(props.auth, session.value.session_id, props.proxyTicket)
    if (gen !== pollGeneration) return
    transientFailures = 0
    if (res.status !== 'pending') {
      stopTimers()
      session.value = null
      waiting.value = false
      busy.value = false
      if (res.credentials) emit('authorized', { credentials: res.credentials, account: res.account })
      else failure.value = res.message || new Error(t('auth.deviceExpired'))
      return
    }
    waiting.value = true
    schedulePoll(gen, res.interval || session.value.interval || 5)
  } catch (err: unknown) {
    if (gen !== pollGeneration) return
    if (isTransient(err) && ++transientFailures <= MAX_TRANSIENT_FAILURES) {
      schedulePoll(gen, session.value?.interval || 5)
      return
    }
    stopTimers()
    waiting.value = false
    failure.value = err
    busy.value = false
  } finally {
    if (poll === latestPoll) pollingBusy.value = false
  }
}

async function onManualPoll() {
  if (!session.value || pollingBusy.value) return
  if (pollTimer) {
    clearTimeout(pollTimer)
    pollTimer = null
  }
  failure.value = null
  await executePoll(pollGeneration)
}
</script>

<template>
  <div class="grok-build-stack" data-testid="grok-build-device-flow">
    <SAlert v-if="failure" tone="danger" dense data-testid="grok-build-device-error">
      <span class="grok-build-break">{{ errorMessage(failure, t('actionFailed')) }}</span>
    </SAlert>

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
      <SHint v-if="waiting">
        {{ t('auth.devicePending') }}
        <span v-if="remainingSec > 0" class="grok-build-num grok-build-muted">
          ({{ t('auth.deviceCountdown') }}: {{ remainingSec }}s)
        </span>
      </SHint>
      <div class="grok-build-row">
        <SButton type="button" variant="secondary" :loading="pollingBusy" data-testid="grok-build-device-poll" @click="onManualPoll">
          {{ t('auth.pollDevice') }}
        </SButton>
      </div>
    </template>
  </div>
</template>

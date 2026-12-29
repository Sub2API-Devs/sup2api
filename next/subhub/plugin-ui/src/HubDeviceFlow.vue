<script setup lang="ts" generic="T">
// Device code login: get a code, type it on the verification page, and ask the Hub until it is approved.
// Slots: guide (what to do first), options (what to choose before a code is made).
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import type { ProxyTicketSource } from '@sub2api/host'
import { SAlert, SButton, SCopyButton, SHint, SSpinner, SSteps, useNow } from '@sub2api/ui'
import {
  DEFAULT_CODE_TTL_SECONDS,
  DEFAULT_POLL_MS,
  formatCountdown,
  isTransient,
  MAX_TRANSIENT_FAILURES,
  pollDelay,
  type DeviceCode,
  type DevicePoll
} from './devicePolling'
import { safeExternalUrl } from './externalUrl'
import HubExternalLink from './HubExternalLink.vue'
import type { HubUi } from './hubUi'
import { useLatest } from './latest'

const props = defineProps<{
  ui: HubUi
  start: (ticket: string) => Promise<DeviceCode>
  poll: (sessionId: string, ticket: string) => Promise<DevicePoll<T>>
  /** A ticket of the proxy the account form has now, taken afresh for every call. */
  proxyTicket?: ProxyTicketSource
  /** Checked before a code is made; false stops it. */
  beforeStart?: () => boolean
}>()
const emit = defineEmits<{ (e: 'authorized', result: T): void; (e: 'busy', busy: boolean): void }>()

const t = props.ui.t
type Phase = 'idle' | 'starting' | 'waiting' | 'expired' | 'error'
const phase = ref<Phase>('idle')
const code = shallowRef<(DeviceCode & { url: string }) | null>(null)
const expiresAt = ref(0)
/** A poll is on its way: the timer and the button never send a second one. */
const polling = ref(false)
// Raw failures: localized where they are shown, so they follow a language switch.
const failure = shallowRef<unknown>(null)
const unsafe = ref(false)
const notice = shallowRef<unknown>(null)
const failureText = computed(() =>
  unsafe.value ? t('device.unsafeLink') : props.ui.errorMessage(failure.value, t('actionFailed'))
)
const noticeText = computed(() => (notice.value ? props.ui.errorMessage(notice.value, t('actionFailed')) : ''))
const now = useNow(() => (phase.value === 'waiting' ? 1000 : 0))
const left = computed(() => Math.max(0, Math.round((expiresAt.value - now.value) / 1000)))

// One login: next() begins it, everything that was on its way for the one before is dropped.
const login = useLatest()
let timer: ReturnType<typeof setTimeout> | undefined
let delay = DEFAULT_POLL_MS
let failures = 0

function setPhase(next: Phase) {
  phase.value = next
  emit('busy', next === 'starting' || next === 'waiting')
}

function stop() {
  login.cancel()
  clearTimeout(timer)
  polling.value = false
}
onBeforeUnmount(stop)

function end(next: Phase, error: unknown = null) {
  stop()
  code.value = null
  failure.value = error
  setPhase(next)
}

async function start() {
  if (props.beforeStart?.() === false) return
  stop()
  const current = login.next()
  failure.value = notice.value = code.value = null
  unsafe.value = false
  failures = 0
  setPhase('starting')
  try {
    const started = await props.start((await props.proxyTicket?.()) ?? '')
    if (!current()) return
    const url = safeExternalUrl(started.verification_url)
    if (!url) {
      unsafe.value = true
      return end('error')
    }
    code.value = { ...started, url }
    const ttl = Number(started.expires_in)
    expiresAt.value = Date.now() + (ttl > 0 ? ttl : DEFAULT_CODE_TTL_SECONDS) * 1000
    delay = pollDelay(started.interval)
    setPhase('waiting')
    schedule(current)
  } catch (e) {
    if (current()) end('error', e)
  }
}

let isCurrent = () => false
function schedule(current: () => boolean) {
  isCurrent = current
  clearTimeout(timer)
  timer = setTimeout(() => void ask(current), delay)
}

async function ask(current: () => boolean) {
  const id = code.value?.session_id
  if (!current() || !id || polling.value) return
  if (Date.now() >= expiresAt.value) return end('expired')
  clearTimeout(timer)
  polling.value = true
  try {
    const answer = await answerOf(id)
    if (!current()) return
    if (answer) settle(answer)
  } catch (e) {
    if (!current()) return
    notice.value = null
    if (!isTransient(e) || ++failures > MAX_TRANSIENT_FAILURES) end('error', e)
  } finally {
    if (current()) {
      polling.value = false
      schedule(current)
    }
  }
}

/** Null when no ticket could be had: the proxy may be edited while the code waits, so that ends nothing. */
async function answerOf(id: string): Promise<DevicePoll<T> | null> {
  let ticket = ''
  try {
    ticket = (await props.proxyTicket?.()) ?? ''
  } catch (e) {
    notice.value = e
    return null
  }
  return props.poll(id, ticket)
}

function settle(answer: DevicePoll<T>) {
  failures = 0
  if (answer.status === 'pending') {
    if (answer.interval) delay = pollDelay(answer.interval)
    notice.value = answer.message ?? null
    return
  }
  if (answer.status === 'done' && answer.result !== undefined) {
    end('idle')
    emit('authorized', answer.result)
  } else if (answer.status === 'expired') end('expired')
  else end('error', answer.message)
}

watch(left, (s) => {
  // An answer on its way may still be the approval.
  if (phase.value === 'waiting' && s <= 0 && !polling.value) end('expired')
})

const steps = computed(() => [
  { key: 'open', title: t('device.step1') },
  { key: 'code', title: t('device.step2') }
])
</script>

<template>
  <div :class="ui.cls('stack')" :data-testid="ui.id('device-flow')" :data-phase="phase">
    <SHint size="xs">{{ t('device.intro') }}</SHint>
    <slot name="guide" />
    <slot name="options" :disabled="phase === 'starting' || phase === 'waiting'" />

    <div v-if="phase === 'idle' || phase === 'starting'" :class="ui.cls('row')">
      <SButton variant="primary" icon="play" :loading="phase === 'starting'" :data-testid="ui.id('device-start')" @click="start">
        {{ t('device.start') }}
      </SButton>
    </div>

    <template v-else-if="phase === 'waiting' && code">
      <SSteps :steps="steps" direction="vertical" current="code">
        <template #step-open>
          <div :class="ui.cls('step-body')">
            <div :class="ui.cls('row-nowrap')">
              <HubExternalLink :ui="ui" :url="code.url" :copy-label="t('device.copyLink')" :testid="ui.id('device-url')" />
            </div>
          </div>
        </template>
        <template #step-code>
          <div :class="ui.cls('step-body')">
            <div :class="ui.cls('row')">
              <code :class="ui.cls('code')" :data-testid="ui.id('device-code')" :aria-label="t('device.codeLabel')">{{ code.user_code }}</code>
              <SCopyButton :text="code.user_code" :label="t('device.copyCode')" variant="secondary" :data-testid="ui.id('device-copy')" />
            </div>
          </div>
        </template>
      </SSteps>
      <SAlert v-if="noticeText" tone="warning" dense :data-testid="ui.id('device-notice')">
        <span :class="ui.cls('break')">{{ noticeText }}</span>
      </SAlert>
      <div :class="ui.cls('row')" role="status">
        <SSpinner size="sm" decorative />
        <span>{{ t('device.waiting') }}</span>
        <span :class="ui.cls('num', 'muted')" :data-testid="ui.id('device-countdown')">
          {{ t('device.expiresIn', { time: formatCountdown(left) }) }}
        </span>
        <SButton size="sm" variant="secondary" :loading="polling" :data-testid="ui.id('device-poll')" @click="ask(isCurrent)">
          {{ t('device.checkNow') }}
        </SButton>
        <SButton size="sm" variant="ghost" :data-testid="ui.id('device-cancel')" @click="end('idle')">{{ t('device.cancel') }}</SButton>
      </div>
    </template>

    <SAlert v-else-if="phase === 'expired'" tone="warning" dense :data-testid="ui.id('device-expired')">
      {{ t('device.expired') }}
      <template #actions>
        <SButton size="sm" icon="refresh" :data-testid="ui.id('device-retry')" @click="start">{{ t('device.retry') }}</SButton>
      </template>
    </SAlert>

    <SAlert v-else-if="phase === 'error'" tone="danger" dense :title="t('device.failed')" :data-testid="ui.id('device-error')">
      <span :class="ui.cls('break')">{{ failureText }}</span>
      <template #actions>
        <SButton size="sm" icon="refresh" :data-testid="ui.id('device-retry')" @click="start">{{ t('device.retry') }}</SButton>
      </template>
    </SAlert>
  </div>
</template>

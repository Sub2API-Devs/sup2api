import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { HubApiError } from '../api/createClient'
import { useHubKit } from '../kit'

const MAX_FAILURES = 4
const MIN_INTERVAL_SEC = 2
const DEFAULT_INTERVAL_SEC = 5
const DEFAULT_LIFETIME_SEC = 900
const EXPIRED_CODES = new Set(['session_expired', 'expired_token'])

export interface DeviceSession {
  session_id: string
  verification_url: string
  user_code: string
  interval: number
  expires_in: number
}

export interface DevicePollAnswer {
  status: 'pending' | 'done' | 'expired' | 'error'
  interval?: number
  message?: string
}

export interface DevicePollingOptions<A extends DevicePollAnswer> {
  /** The dialog is open; polling goes on while another tab is shown. */
  active: () => boolean
  start: () => Promise<DeviceSession>
  poll: (sessionId: string) => Promise<A>
  onDone: (answer: A) => void
}

/** A refused request stays refused; a network or upstream failure may pass. */
const isFinal = (err: unknown): boolean =>
  err instanceof HubApiError && err.status >= 400 && err.status < 500 && err.status !== 408 && err.status !== 429

/** Signs in with a device code: gets the code, then asks until the browser confirmed it, it expired or was refused. */
export function useDevicePolling<A extends DevicePollAnswer>({ active, start, poll, onDone }: DevicePollingOptions<A>) {
  const { client, preferences } = useHubKit()
  const starting = ref(false)
  const device = ref<DeviceSession | null>(null)
  const remainingSec = ref(0)
  const phase = ref<'idle' | 'polling' | 'expired' | 'failed'>('idle')
  // Kept unlocalized so the message follows a language switch while it stays on screen.
  const failure = shallowRef<{ message?: string } | { error: unknown }>({})
  const failureText = computed(() =>
    'error' in failure.value
      ? client.describeError(failure.value.error, 'device.failed')
      : preferences.localizeBilingualMessage(failure.value.message ?? '') || preferences.t('device.failed')
  )

  /** Counts the started flows: an answer belonging to an earlier one is dropped. */
  let flow = 0
  let failures = 0
  let pollTimer: ReturnType<typeof setTimeout> | undefined
  let countdownTimer: ReturnType<typeof setInterval> | undefined

  function endFlow(next: typeof phase.value): void {
    flow += 1
    clearTimeout(pollTimer)
    clearInterval(countdownTimer)
    starting.value = false
    phase.value = next
  }

  function fail(reason: typeof failure.value): void {
    endFlow('failed')
    failure.value = reason
  }

  watch(active, (isActive) => {
    if (isActive) return
    endFlow('idle')
    device.value = null
  })
  onBeforeUnmount(() => endFlow('idle'))

  function schedulePoll(sessionId: string, intervalSec: number): void {
    const delay = Math.max(MIN_INTERVAL_SEC, intervalSec || DEFAULT_INTERVAL_SEC)
    pollTimer = setTimeout(() => void ask(sessionId, delay), delay * 1000)
  }

  async function ask(sessionId: string, intervalSec: number): Promise<void> {
    const current = flow
    try {
      const answer = await poll(sessionId)
      if (current !== flow) return
      failures = 0
      if (answer.status === 'pending') {
        schedulePoll(sessionId, answer.interval ?? intervalSec)
      } else if (answer.status === 'expired') {
        endFlow('expired')
      } else if (answer.status === 'error') {
        fail({ message: answer.message })
      } else {
        endFlow('idle')
        onDone(answer)
      }
    } catch (error) {
      if (current !== flow) return
      failures += 1
      if (error instanceof HubApiError && EXPIRED_CODES.has(error.code)) endFlow('expired')
      else if (isFinal(error) || failures >= MAX_FAILURES) fail({ error })
      else schedulePoll(sessionId, intervalSec)
    }
  }

  function tickCountdown(): void {
    remainingSec.value -= 1
    if (remainingSec.value <= 0) endFlow('expired')
  }

  /** Gets a new code; one shown before is given up. */
  async function restart(): Promise<void> {
    endFlow('idle')
    const current = flow
    starting.value = true
    device.value = null
    failures = 0
    try {
      const session = await start()
      if (current !== flow) return
      device.value = session
      remainingSec.value = session.expires_in > 0 ? session.expires_in : DEFAULT_LIFETIME_SEC
      phase.value = 'polling'
      countdownTimer = setInterval(tickCountdown, 1000)
      schedulePoll(session.session_id, session.interval)
    } catch {
      // Shown by apiRequest
    } finally {
      if (current === flow) starting.value = false
    }
  }

  return { starting, device, remainingSec, phase, failureText, restart }
}

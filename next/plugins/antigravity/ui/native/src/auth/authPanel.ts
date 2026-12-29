import { computed, onBeforeUnmount, ref, shallowRef } from 'vue'
import { errorMessage, useAntigravityHost, type AuthCredentialsResponse, type HubAuthPayload } from '../host'

/** What the account form gives each of its authorization panels. */
export interface AuthPanelProps {
  /** The hub account to authorize again; empty for a new one. */
  payload: HubAuthPayload
  /** Seals the proxy chosen in the account form, saved or not. */
  proxyTicket?: () => Promise<string>
}

export interface AuthPanelEmits {
  (e: 'authorized', res: AuthCredentialsResponse): void
  /** An authorization was begun (true), or ended or given up (false). */
  (e: 'busy', busy: boolean): void
}

/** One request of a panel at a time, with its error. The answer to a panel that is gone is dropped. */
export function usePanelCall<Step extends string>() {
  const { t } = useAntigravityHost()
  const busy = ref<Step | ''>('')
  const failure = shallowRef<unknown>(null)
  const errorText = computed(() => (failure.value === null ? '' : errorMessage(failure.value, t('actionFailed'))))
  let gone = false
  onBeforeUnmount(() => {
    gone = true
  })

  async function run<T>(step: Step, call: () => Promise<T>, done: (res: T) => void) {
    if (busy.value) return
    busy.value = step
    failure.value = null
    try {
      const res = await call()
      if (!gone) done(res)
    } catch (e) {
      failure.value = e ?? new Error()
    } finally {
      busy.value = ''
    }
  }

  return { busy, failure, errorText, run }
}

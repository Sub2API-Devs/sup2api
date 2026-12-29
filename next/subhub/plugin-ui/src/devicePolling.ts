import { isApiError } from '@sub2api/host'

export interface DeviceCode {
  session_id: string
  user_code: string
  verification_url: string
  /** Seconds between polls. */
  interval?: number
  /** Seconds the code stays valid. */
  expires_in?: number
}

export interface DevicePoll<R> {
  /** Any other status than these ends the login with `message`. */
  status: 'pending' | 'done' | 'expired' | (string & {})
  result?: R
  interval?: number
  message?: string
}

export const DEFAULT_POLL_MS = 5000
export const MIN_POLL_SECONDS = 1
export const DEFAULT_CODE_TTL_SECONDS = 900
/** How many polls in a row may fail on the way before a device login gives up. */
export const MAX_TRANSIENT_FAILURES = 3

export function pollDelay(interval: unknown): number {
  const n = Number(interval)
  return Number.isFinite(n) && n > 0 ? Math.max(MIN_POLL_SECONDS, n) * 1000 : DEFAULT_POLL_MS
}

/** Whether a failed call may succeed when it is repeated: nothing was refused, the way to the Hub or upstream broke. */
export function isTransient(e: unknown): boolean {
  if (!isApiError(e)) return !(e instanceof DOMException && e.name === 'AbortError')
  return e.status < 400 || e.status >= 500 || e.status === 408 || e.status === 429
}

/** Seconds as m:ss (or h:mm:ss); negative counts as 0. */
export function formatCountdown(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const ss = String(s % 60).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${ss}` : `${m}:${ss}`
}

import type { ApiKey, KeyLimits } from '@/api/types'
import { usageLevel } from '@/components/limits/limitFigures'
import { rateLimitsBody, rateLimitsForm } from '@/components/limits/rateLimitForm'

/** Everything the owner caps: the per-minute limits and the quota in USD. */
export type KeyCaps = KeyLimits & { quota_limit: number }
/** Form values of the caps: unlimited ones empty. */
export type KeyCapsForm = Record<keyof KeyCaps, number | null>

export const capsForm = (k?: Partial<ApiKey>): KeyCapsForm => ({ ...rateLimitsForm(k), quota_limit: Number(k?.quota_limit) || null })

/** Request body of form values: empty = 0 (unlimited). */
export const capsBody = (form: KeyCapsForm): KeyCaps => ({ ...rateLimitsBody(form), quota_limit: form.quota_limit || 0 })

/**
 * A key's quota: limit 0 = unlimited; used is what its requests were charged
 * (it can pass the limit slightly), remaining what is left of a limit.
 */
export function quotaOf(k: ApiKey) {
  const limit = Number(k.quota_limit) || 0
  const used = Number(k.quota_used) || 0
  return { limit, used, remaining: Math.max(0, limit - used), exhausted: limit > 0 && used >= limit }
}

/** Bar tone of used against max: warning from 80 %, danger when reached. */
export function usageTone(used: number, max: number) {
  const level = usageLevel(used / max)
  return level === 'ok' ? 'primary' : level
}

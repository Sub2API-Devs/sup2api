import { RATE_LIMITS, rateLimitsBody as userLimitsBody, rateLimitsForm as userLimitsForm, type RateLimitsForm as UserLimitsForm } from '@/components/limits/rateLimitForm'
import type { RateLimits } from '@/api/types'
import { i18n } from '@/i18n'
import { formatNumber } from '@/utils/format'

// A user has the rate caps alone: the shared form is its whole form.
export { userLimitsBody, userLimitsForm, type UserLimitsForm }

/** The caps of form that differ from those read from the server; none when they were never read. */
export function changedLimits(form: UserLimitsForm, loaded: UserLimitsForm | null): Partial<RateLimits> {
  if (!loaded) return {}
  const body = userLimitsBody(form)
  const was = userLimitsBody(loaded)
  return Object.fromEntries(RATE_LIMITS.filter(({ field }) => body[field] !== was[field]).map(({ field }) => [field, body[field]]))
}

/** Field errors of values the server would refuse: caps are whole numbers from 0 to their maximum. */
export function userLimitsErrors(form: UserLimitsForm): Record<string, string> {
  const body = userLimitsBody(form)
  const bad = RATE_LIMITS.filter(({ field, max }) => !Number.isInteger(body[field]) || body[field] < 0 || body[field] > max)
  return Object.fromEntries(bad.map(({ field, max }) => [field, i18n.global.t('users.limits.invalid', { max: formatNumber(max) })]))
}

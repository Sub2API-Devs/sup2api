import type { RateLimits, User } from '@/api/types'
import { i18n } from '@/i18n'
import { formatNumber } from '@/utils/format'

/** The rate caps of a user in the order of the form, each with the largest value the server takes. */
export const USER_LIMITS = [
  { field: 'rpm_limit', label: 'users.limits.rpm', max: 1_000_000 },
  { field: 'tpm_limit', label: 'users.limits.tpm', max: 1_000_000_000_000 },
  { field: 'max_concurrency', label: 'users.limits.concurrency', max: 100_000 }
] as const

/** Form values of the caps: unlimited ones empty. */
export type UserLimitsForm = Record<keyof RateLimits, number | null>

export const userLimitsForm = (u?: Partial<User> | null): UserLimitsForm => ({
  rpm_limit: u?.rpm_limit || null,
  tpm_limit: u?.tpm_limit || null,
  max_concurrency: u?.max_concurrency || null
})

/** Request body of form values: empty = 0 (unlimited). */
export const userLimitsBody = (form: UserLimitsForm): RateLimits => ({
  rpm_limit: form.rpm_limit || 0,
  tpm_limit: form.tpm_limit || 0,
  max_concurrency: form.max_concurrency || 0
})

/** The caps of form that differ from those read from the server; none when they were never read. */
export function changedLimits(form: UserLimitsForm, loaded: UserLimitsForm | null): Partial<RateLimits> {
  if (!loaded) return {}
  const body = userLimitsBody(form)
  const was = userLimitsBody(loaded)
  return Object.fromEntries(USER_LIMITS.filter(({ field }) => body[field] !== was[field]).map(({ field }) => [field, body[field]]))
}

/** Field errors of values the server would refuse: caps are whole numbers from 0 to their maximum. */
export function userLimitsErrors(form: UserLimitsForm): Record<string, string> {
  const body = userLimitsBody(form)
  const bad = USER_LIMITS.filter(({ field, max }) => !Number.isInteger(body[field]) || body[field] < 0 || body[field] > max)
  return Object.fromEntries(bad.map(({ field, max }) => [field, i18n.global.t('users.limits.invalid', { max: formatNumber(max) })]))
}

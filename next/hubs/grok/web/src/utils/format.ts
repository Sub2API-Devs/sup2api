import { parseTimestampMs, titleCase } from '@subhub/web-kit'
import type { GrokAccount, Timestamp } from '@/api/types'
import { type MessageKey, t } from '@/kit'

export type ElTagType = 'primary' | 'success' | 'warning' | 'danger' | 'info'

export const PLAN_TYPES = ['SuperGrok', 'SuperGrok Heavy'] as const

export function formatPlanLabel(plan: string): string {
  const name = plan.trim()
  if (!name) return t('common.unknown')
  return PLAN_TYPES.find((known) => known.toLowerCase() === name.toLowerCase()) ?? titleCase(name)
}

export function planTagType(plan: string): ElTagType {
  const name = plan.trim().toLowerCase()
  if (name.includes('heavy')) return 'danger'
  return name.includes('supergrok') ? 'primary' : 'info'
}

/** The plan tag of the shared AccountKeyResultBox; without a plan there is none. */
export function planTagProps(plan = ''): { planLabel: string; planTag: ElTagType } {
  return { planLabel: plan ? formatPlanLabel(plan) : '', planTag: planTagType(plan) }
}

const AUTH_TYPES: Record<string, { key: MessageKey; type: ElTagType }> = {
  grok_oauth: { key: 'authType.oauth', type: 'primary' },
  grok_device: { key: 'authType.device', type: 'warning' },
  grok_sso: { key: 'authType.sso', type: 'success' },
  import: { key: 'authType.import', type: 'info' }
}

export function formatAuthType(authType: string): { label: string; type: ElTagType } {
  const known = AUTH_TYPES[authType]
  return known ? { label: t(known.key), type: known.type } : { label: authType || t('common.unknown'), type: 'info' }
}

export function formatAccountLabel(acc: Pick<GrokAccount, 'email' | 'name' | 'user_id'>): string {
  return acc.email || acc.name || acc.user_id || t('common.unnamedAccount')
}

export const ACCOUNT_STATUSES = ['active', 'rate_limited', 'auth_expired', 'error'] as const

const STATUS_META: Record<string, { key: MessageKey; type: ElTagType }> = {
  active: { key: 'status.active', type: 'success' },
  rate_limited: { key: 'status.rateLimited', type: 'warning' },
  auth_expired: { key: 'status.authExpired', type: 'danger' },
  error: { key: 'status.error', type: 'danger' }
}

export function formatStatusMeta(status: string): { label: string; type: ElTagType } {
  const known = STATUS_META[status]
  return known ? { label: t(known.key), type: known.type } : { label: status || t('common.unknown'), type: 'info' }
}

const QUOTA_WINDOWS: Record<string, MessageKey> = {
  weekly: 'quota.weekly',
  monthly: 'quota.monthly',
  daily: 'quota.daily'
}

export const formatQuotaWindow = (key: string): string => t(QUOTA_WINDOWS[key] ?? 'quota.period')

export function formatResetCountdown(raw: Timestamp): string {
  const ms = parseTimestampMs(raw)
  if (!ms) return ''
  const left = ms - Date.now()
  if (left <= 0) return t('quota.resetSoon')
  const totalMinutes = Math.floor(left / 60_000)
  const days = Math.floor(totalMinutes / 1440)
  const hours = Math.floor((totalMinutes % 1440) / 60)
  if (days > 0) return `${days}d ${hours}h`
  if (hours > 0) return `${hours}h ${totalMinutes % 60}m`
  return `${Math.max(1, totalMinutes)}m`
}

export function formatSecondsClock(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds))
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`
}

export function formatCents(cents: number): string {
  return `${cents < 0 ? '-' : ''}$${(Math.abs(cents) / 100).toFixed(2)}`
}

export function quotaColor(percent: number | null): string {
  const p = percent ?? 0
  if (p >= 95) return 'var(--cxh-quota-danger)'
  return p >= 80 ? 'var(--cxh-quota-warn)' : 'var(--cxh-quota-ok)'
}

/** Whether an address the Hub passed on is an HTTPS page, the only kind a sign-in may be opened on. */
export function isHttpsUrl(url: string): boolean {
  try {
    return new URL(url).protocol === 'https:'
  } catch {
    return false
  }
}

/** Opens a sign-in page in a new tab; only HTTPS addresses. */
export function openExternal(url: string): void {
  if (isHttpsUrl(url)) window.open(url, '_blank', 'noopener,noreferrer')
}

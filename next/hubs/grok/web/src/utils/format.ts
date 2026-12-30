import { titleCase, type TagType } from '@subhub/web-kit'
import type { GrokAccount } from '@/api/types'
import { type MessageKey, t } from '@/kit'

export const PLAN_TYPES = ['SuperGrok', 'SuperGrok Heavy'] as const

export function formatPlanLabel(plan: string): string {
  const name = plan.trim()
  if (!name) return t('common.unknown')
  return PLAN_TYPES.find((known) => known.toLowerCase() === name.toLowerCase()) ?? titleCase(name)
}

export function planTagType(plan: string): TagType {
  const name = plan.trim().toLowerCase()
  if (name.includes('heavy')) return 'danger'
  return name.includes('supergrok') ? 'primary' : 'info'
}

/** The plan tag of the shared AccountKeyResultBox; without a plan there is none. */
export function planTagProps(plan = ''): { planLabel: string; planTag: TagType } {
  return { planLabel: plan ? formatPlanLabel(plan) : '', planTag: planTagType(plan) }
}

const AUTH_TYPES: Record<string, { key: MessageKey; type: TagType }> = {
  grok_oauth: { key: 'authType.oauth', type: 'primary' },
  grok_device: { key: 'authType.device', type: 'warning' },
  grok_sso: { key: 'authType.sso', type: 'success' },
  import: { key: 'authType.import', type: 'info' }
}

export function formatAuthType(authType: string): { label: string; type: TagType } {
  const known = AUTH_TYPES[authType]
  return known ? { label: t(known.key), type: known.type } : { label: authType || t('common.unknown'), type: 'info' }
}

export function formatAccountLabel(acc: Pick<GrokAccount, 'email' | 'name' | 'user_id'>): string {
  return acc.email || acc.name || acc.user_id || t('common.unnamedAccount')
}

export const ACCOUNT_STATUSES = ['active', 'rate_limited', 'auth_expired', 'error'] as const

const STATUS_META: Record<string, { key: MessageKey; type: TagType }> = {
  active: { key: 'status.active', type: 'success' },
  rate_limited: { key: 'status.rateLimited', type: 'warning' },
  auth_expired: { key: 'status.authExpired', type: 'danger' },
  error: { key: 'status.error', type: 'danger' }
}

export function formatStatusMeta(status: string): { label: string; type: TagType } {
  const known = STATUS_META[status]
  return known ? { label: t(known.key), type: known.type } : { label: status || t('common.unknown'), type: 'info' }
}

const QUOTA_WINDOWS: Record<string, MessageKey> = {
  weekly: 'quota.weekly',
  monthly: 'quota.monthly',
  daily: 'quota.daily'
}

export const formatQuotaWindow = (key: string): string => t(QUOTA_WINDOWS[key] ?? 'quota.period')

export function formatCents(cents: number): string {
  return `${cents < 0 ? '-' : ''}$${(Math.abs(cents) / 100).toFixed(2)}`
}

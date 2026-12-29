import { formatDateTime, parseTimestampMs, titleCase } from '@subhub/web-kit'
import type { EgressReport, HubAccount } from '@/api/types'
import { localizeBilingualMessage, t, type MessageKey } from '@/kit'

export type TagType = 'primary' | 'success' | 'warning' | 'danger' | 'info'

interface TagMeta {
  label: string
  type: TagType
}

const PLANS = [
  { value: 'g1-ultra-tier', match: 'ultra', label: 'Google AI Ultra', type: 'danger' },
  { value: 'g1-pro-tier', match: 'pro', label: 'Google AI Pro', type: 'primary' },
  { value: 'free-tier', match: 'free', label: 'Free', type: 'info' }
] as const

/** Plan filter values; the Hub matches every tier of the same family. */
export const PLAN_FILTERS = PLANS.map(({ value, label }) => ({ value, label }))

export function planTag(account: Pick<HubAccount, 'plan_type' | 'plan_label'>): { planLabel: string; planTag: TagType } {
  const plan = PLANS.find(({ match }) => account.plan_type.toLowerCase().includes(match))
  return {
    planLabel: account.plan_label || plan?.label || titleCase(account.plan_type),
    planTag: plan?.type ?? 'info'
  }
}

export function accountLabel(account: Pick<HubAccount, 'name' | 'email'>): string {
  return account.name || account.email || t('common.unnamedAccount')
}

const STATUS_META: Record<string, { key: MessageKey; type: TagType }> = {
  active: { key: 'status.active', type: 'success' },
  verification_required: { key: 'accountStatus.verificationRequired', type: 'warning' },
  banned: { key: 'accountStatus.banned', type: 'danger' },
  rate_limited: { key: 'status.rateLimited', type: 'warning' },
  auth_expired: { key: 'status.authExpired', type: 'danger' },
  error: { key: 'status.error', type: 'danger' }
}

export const ACCOUNT_STATUSES = Object.keys(STATUS_META)

export function statusMeta(status: string): TagMeta {
  const meta = STATUS_META[status]
  return meta ? { label: t(meta.key), type: meta.type } : { label: status || t('common.unknown'), type: 'info' }
}

const ASN_META: Record<string, { key: MessageKey; type: TagType }> = {
  isp: { key: 'egress.kindIsp', type: 'success' },
  commercial: { key: 'egress.kindCommercial', type: 'info' },
  business: { key: 'egress.kindCommercial', type: 'info' },
  idc: { key: 'egress.kindIdc', type: 'danger' },
  rotating: { key: 'egress.kindRotating', type: 'warning' },
  dynamic: { key: 'egress.kindRotating', type: 'warning' }
}

const RISK_KEYS: Record<string, MessageKey> = {
  low: 'egress.riskLow',
  medium: 'egress.riskMedium',
  high: 'egress.riskHigh'
}

/** Network class and risk of an exit, e.g. "Data center · high risk". */
export function asnMeta(egress: Pick<EgressReport, 'asn_kind' | 'asn_risk' | 'asn_label'>): TagMeta {
  const meta = ASN_META[egress.asn_kind]
  const kind = meta ? t(meta.key) : localizeBilingualMessage(egress.asn_label) || t('egress.kindUnknown')
  const risk = RISK_KEYS[egress.asn_risk]
  return {
    label: risk ? `${kind} · ${t(risk)}` : kind,
    type: egress.asn_risk === 'high' ? 'danger' : (meta?.type ?? 'info')
  }
}

export function formatIdList(ids: number[]): string {
  return ids.map((id) => `#${id}`).join(', ')
}

/** Share of a quota that is left, 0 to 100; null when the Hub does not know it. */
export function remainingPercent(used: number | null): number | null {
  return used === null ? null : Math.min(100, Math.max(0, Math.round((100 - used) * 10) / 10))
}

export function remainingColor(remaining: number | null): string {
  if (remaining === null || remaining > 20) return 'var(--cxh-quota-ok)'
  return remaining > 5 ? 'var(--cxh-quota-warn)' : 'var(--cxh-quota-danger)'
}

/** Time left until a reset, e.g. "2d 4h". */
export function formatCountdown(raw: string | null): string {
  const ms = parseTimestampMs(raw)
  if (!ms) return '—'
  const minutes = Math.ceil((ms - Date.now()) / 60_000)
  if (minutes <= 0) return t('quota.resetSoon')
  const days = Math.floor(minutes / 1440)
  const hours = Math.floor((minutes % 1440) / 60)
  if (days > 0) return `${days}d ${hours}h`
  return hours > 0 ? `${hours}h ${minutes % 60}m` : `${minutes}m`
}

/** Full time with seconds: accounts of one family reset in the very same second. */
export function formatExactTime(raw: string | null): string {
  const ms = parseTimestampMs(raw)
  return ms ? `${formatDateTime(ms)}:${String(new Date(ms).getSeconds()).padStart(2, '0')}` : '—'
}

const TRANSPORT_LABELS: Record<string, string> = { utls: 'uTLS', acp: 'ACP' }

export function transportLabel(transport: string): string {
  return TRANSPORT_LABELS[transport.toLowerCase()] ?? transport
}

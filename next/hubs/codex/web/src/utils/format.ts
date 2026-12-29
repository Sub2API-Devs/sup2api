import { formatDateShort, parseTimestampMs, titleCase, type TagType } from '@subhub/web-kit'
import type { GptAccount } from '@/api/types'
import { t } from '@/kit'

const PLAN_LABELS: Record<string, string> = {
  promax: 'Pro Max',
  pro_max: 'Pro Max',
  prolite: 'Pro 5x',
  pro_lite: 'Pro 5x',
  pro5x: 'Pro 5x',
  pro: 'Pro',
  plus: 'Plus',
  team: 'Team',
  business: 'Business',
  enterprise: 'Enterprise',
  ent26: 'Enterprise',
  hc: 'Enterprise',
  edu: 'Edu',
  education: 'Edu',
  edu_plus: 'Edu Plus',
  edu_pro: 'Edu Pro',
  go: 'Go',
  free: 'Free',
  free_workspace: 'Free Workspace',
  guest: 'Guest'
}

export function getPlanFilterOptions() {
  return [
    { value: '', label: t('plan.all') },
    { value: 'promax', label: 'Pro Max' },
    { value: 'prolite', label: 'Pro 5x' },
    { value: 'pro', label: 'Pro' },
    { value: 'plus', label: 'Plus' },
    { value: 'team', label: 'Team' },
    { value: 'enterprise', label: 'Enterprise' },
    { value: 'free', label: 'Free' }
  ] as const
}

export function formatPlanLabel(plan?: string | null): string {
  const norm = (plan ?? '').trim().toLowerCase()
  if (!norm) return t('common.unknown')
  if (PLAN_LABELS[norm]) return PLAN_LABELS[norm]
  return titleCase(norm)
}

export function planTagType(plan?: string | null): TagType {
  const norm = (plan ?? '').trim().toLowerCase()
  if (norm === 'promax' || norm === 'pro_max' || norm === 'prolite' || norm === 'pro') return 'danger'
  if (norm === 'team' || norm === 'enterprise' || norm === 'ent26' || norm === 'business') return 'warning'
  if (norm === 'plus' || norm === 'go' || norm.startsWith('edu')) return 'primary'
  return 'info'
}

/** The plan tag of the shared AccountKeyResultBox; without a plan there is none. */
export function planTagProps(plan?: string | null): { planLabel: string; planTag: TagType } {
  return { planLabel: plan ? formatPlanLabel(plan) : '', planTag: planTagType(plan) }
}

export function formatAuthType(authType?: string | null): { label: string; type: TagType } {
  const norm = (authType ?? '').trim().toLowerCase()
  if (norm.includes('device')) return { label: t('authType.device'), type: 'warning' }
  if (norm.includes('import')) return { label: t('authType.import'), type: 'info' }
  return { label: t('authType.oauth'), type: 'primary' }
}

export function formatAccountLabel(
  acc: Pick<GptAccount, 'email' | 'name' | 'chatgpt_account_id'>
): string {
  return acc.email || acc.name || acc.chatgpt_account_id || t('common.unnamedAccount')
}

export const ACCOUNT_STATUSES = ['active', 'rate_limited', 'auth_expired', 'error'] as const

export function formatStatusMeta(status?: string | null): { label: string; type: TagType } {
  const norm = (status ?? '').trim().toLowerCase()
  switch (norm) {
    case 'active':
      return { label: t('status.active'), type: 'success' }
    case 'rate_limited':
      return { label: t('status.rateLimited'), type: 'warning' }
    case 'auth_expired':
      return { label: t('status.authExpired'), type: 'danger' }
    case 'error':
      return { label: t('status.error'), type: 'danger' }
    default:
      return { label: status || t('common.unknown'), type: 'info' }
  }
}

export function formatSubscriptionExpiry(until?: string | null): {
  text: string
  tone: 'ok' | 'soon' | 'expired' | 'none'
} {
  const ms = parseTimestampMs(until)
  if (!ms) return { text: '', tone: 'none' }
  const diff = ms - Date.now()
  const dateStr = formatDateShort(ms)
  if (diff <= 0) {
    return { text: t('plan.expiryPendingVerify', { date: dateStr }), tone: 'soon' }
  }
  const days = Math.ceil(diff / 86_400_000)
  if (days <= 7) {
    return { text: t('plan.expiryDaysLeft', { date: dateStr, days }), tone: 'soon' }
  }
  return { text: t('plan.expiryUntil', { date: dateStr }), tone: 'ok' }
}

export interface ParsedImportedTokens {
  access_token: string
  refresh_token: string
  id_token: string
}

export function parseAuthJsonInput(raw: string): ParsedImportedTokens | null {
  const trimmed = raw.trim()
  if (!trimmed.startsWith('{')) return null
  try {
    const obj = JSON.parse(trimmed) as Record<string, unknown>
    const src =
      obj.tokens && typeof obj.tokens === 'object' ? (obj.tokens as Record<string, unknown>) : obj
    const at = typeof src.access_token === 'string' ? src.access_token.trim() : ''
    const rt = typeof src.refresh_token === 'string' ? src.refresh_token.trim() : ''
    const it = typeof src.id_token === 'string' ? src.id_token.trim() : ''
    if (!at && !rt && !it) return null
    return { access_token: at, refresh_token: rt, id_token: it }
  } catch {
    return null
  }
}

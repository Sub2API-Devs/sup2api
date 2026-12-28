import { ElMessage } from 'element-plus'
import type { GptAccount } from '@/api/types'
import { t } from '@/composables/usePreferences'

export type ElTagType = 'primary' | 'success' | 'warning' | 'danger' | 'info'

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
    { value: 'all', label: t('plan.all') },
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
  return norm
    .split(/[_-\s]+/)
    .filter(Boolean)
    .map((s) => s.charAt(0).toUpperCase() + s.slice(1))
    .join(' ')
}

export function planTagType(plan?: string | null): ElTagType {
  const norm = (plan ?? '').trim().toLowerCase()
  if (norm === 'promax' || norm === 'pro_max' || norm === 'prolite' || norm === 'pro') return 'danger'
  if (norm === 'team' || norm === 'enterprise' || norm === 'ent26' || norm === 'business') return 'warning'
  if (norm === 'plus' || norm === 'go' || norm.startsWith('edu')) return 'primary'
  return 'info'
}

export function formatAuthType(authType?: string | null): { label: string; type: ElTagType } {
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

export const ACCOUNT_STATUSES = ['active', 'rate_limited', 'auth_expired', 'error', 'disabled'] as const

export function formatStatusMeta(status?: string | null): { label: string; type: ElTagType } {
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
    case 'disabled':
      return { label: t('status.disabled'), type: 'info' }
    default:
      return { label: status || t('common.unknown'), type: 'info' }
  }
}

export function parseTimestampMs(raw?: string | number | null): number | null {
  if (raw === null || raw === undefined || raw === '') return null
  if (typeof raw === 'number') {
    if (!Number.isFinite(raw) || raw <= 0) return null
    return raw > 1e12 ? raw : raw * 1000
  }
  const trimmed = raw.trim()
  if (!trimmed) return null
  if (/^\d+$/.test(trimmed)) {
    const n = Number(trimmed)
    return n > 1e12 ? n : n * 1000
  }
  const ms = Date.parse(trimmed)
  return Number.isFinite(ms) ? ms : null
}

export function formatDateTime(raw?: string | number | null): string {
  const ms = parseTimestampMs(raw)
  if (!ms) return '—'
  const d = new Date(ms)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

export function formatDateShort(raw?: string | number | null): string {
  const ms = parseTimestampMs(raw)
  if (!ms) return ''
  const d = new Date(ms)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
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

export function formatResetCountdown(raw?: string | number | null): string {
  const ms = parseTimestampMs(raw)
  if (!ms) return '—'
  const diffSec = Math.floor((ms - Date.now()) / 1000)
  if (diffSec <= 0) return t('plan.resetSoon')
  const days = Math.floor(diffSec / 86400)
  const hours = Math.floor((diffSec % 86400) / 3600)
  const mins = Math.floor((diffSec % 3600) / 60)
  if (days > 0) return `${days}d ${hours}h`
  if (hours > 0) return `${hours}h ${mins}m`
  return `${Math.max(1, mins)}m`
}

export function formatSecondsClock(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds))
  const m = Math.floor(s / 60)
  const rem = String(s % 60).padStart(2, '0')
  return `${m}:${rem}`
}

export function quotaColor(percent: number | null | undefined): string {
  const p = Number(percent ?? 0)
  if (p >= 95) return 'var(--cxh-quota-danger)'
  if (p >= 80) return 'var(--cxh-quota-warn)'
  return 'var(--cxh-quota-ok)'
}

export function maskApiKey(fullKey?: string | null, prefix?: string | null): string {
  const p = (prefix ?? '').trim()
  const k = (fullKey ?? '').trim()
  if (k) {
    if (k.length <= 18) return k
    return `${k.slice(0, 13)}••••${k.slice(-4)}`
  }
  if (p) {
    return p.endsWith('...') || p.includes('•') ? p : `${p}••••`
  }
  return t('common.unissued')
}

export async function copyToClipboard(
  text: string,
  label = t('common.defaultContentLabel')
): Promise<boolean> {
  const val = text.trim()
  if (!val) {
    ElMessage.warning(t('common.copyEmpty', { label }))
    return false
  }
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(val)
      ElMessage.success(t('common.copied', { label }))
      return true
    }
  } catch {
    // Fall back to execCommand below
  }

  try {
    const ta = document.createElement('textarea')
    ta.value = val
    ta.style.position = 'fixed'
    ta.style.top = '-9999px'
    ta.style.opacity = '0'
    document.body.appendChild(ta)
    ta.focus()
    ta.select()
    const ok = document.execCommand('copy')
    document.body.removeChild(ta)
    if (ok) {
      ElMessage.success(t('common.copied', { label }))
      return true
    }
  } catch {
    // Fall through
  }
  ElMessage.error(t('common.copyFailed', { label }))
  return false
}

export type CallbackValidation = 'empty' | 'invalid' | 'denied' | 'no_code' | 'ok'

export function validateOAuthCallbackUrl(raw: string): CallbackValidation {
  let text = raw.trim().replace(/^["'<>`\s]+|["'<>`\s]+$/g, '').replace(/&amp;/g, '&')
  if (!text) return 'empty'
  let fragment = ''
  const hashIdx = text.indexOf('#')
  if (hashIdx >= 0) {
    fragment = text.slice(hashIdx + 1)
    text = text.slice(0, hashIdx)
  }
  const qIdx = text.indexOf('?')
  const query = qIdx >= 0 ? text.slice(qIdx + 1) : text.includes('://') ? '' : text
  if (query.includes(';') || /%(?![0-9a-fA-F]{2})/.test(query)) return 'invalid'
  let params = new URLSearchParams(query)
  if (!params.get('code') && !params.get('error') && fragment && !fragment.includes(';')) {
    params = new URLSearchParams(fragment)
  }
  if (params.get('error')?.trim()) return 'denied'
  return params.get('code')?.trim() ? 'ok' : 'no_code'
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

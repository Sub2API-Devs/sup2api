import type { GrokCredentials, IdentityOverrides } from './host'
import { BASE_URL_PATTERN, HEADER_VALUE, UUID_V4 } from './settings'

export const GROK_CREDENTIAL_FIELDS = [
  'access_token',
  'refresh_token',
  'id_token',
  'expires_at',
  'email',
  'user_id',
  'principal_type',
  'principal_id',
  'team_id',
] as const

export const GROK_CLAIMED_FIELDS = [
  'base_url',
  'client_version',
  'client_identifier',
  'user_agent',
  'agent_id',
] as const

export const GROK_IDENTITY_FIELDS = [
  'client_version',
  'client_identifier',
  'user_agent',
] as const

export type GrokIdentityField = (typeof GROK_IDENTITY_FIELDS)[number]

/** Generates a cryptographically random RFC 9562 UUID v4 (with non-secure context fallback). */
export function generateUUIDv4(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') {
    const u = globalThis.crypto.randomUUID()
    if (UUID_V4.test(u)) return u.toLowerCase()
  }
  const bytes = new Uint8Array(16)
  if (typeof globalThis.crypto?.getRandomValues === 'function') {
    globalThis.crypto.getRandomValues(bytes)
  } else {
    for (let i = 0; i < 16; i++) bytes[i] = Math.floor(Math.random() * 256)
  }
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

export function strOf(obj: Record<string, unknown> | null | undefined, key: string): string {
  const v = obj?.[key]
  return typeof v === 'string' ? v : ''
}

export function hasAccountToken(model: Record<string, unknown> | null | undefined): boolean {
  return strOf(model, 'access_token').trim().length > 0
}

export function applyFormSettings(
  target: Record<string, unknown>,
  baseUrl: string,
  overrides: IdentityOverrides,
  agentId: string
): Record<string, unknown> {
  const next: Record<string, unknown> = { ...target }
  const setOrDel = (k: string, raw: string | undefined) => {
    const v = (raw ?? '').trim()
    if (v) next[k] = v
    else delete next[k]
  }
  setOrDel('base_url', baseUrl)
  setOrDel('client_version', overrides.client_version)
  setOrDel('client_identifier', overrides.client_identifier)
  setOrDel('user_agent', overrides.user_agent)
  setOrDel('agent_id', agentId)
  delete next.sso_token
  return next
}

export function mergeAuthorizedCredentials(
  current: Record<string, unknown> | null | undefined,
  fresh: GrokCredentials,
  baseUrl: string,
  overrides: IdentityOverrides,
  agentId: string
): Record<string, unknown> {
  const next: Record<string, unknown> = { ...(current || {}) }
  for (const k of GROK_CREDENTIAL_FIELDS) delete next[k]
  for (const [k, v] of Object.entries(fresh)) {
    if (v !== undefined && v !== null) next[k] = v
  }
  const effectiveAgentId = agentId.trim() || strOf(fresh as Record<string, unknown>, 'agent_id')
  return applyFormSettings(next, baseUrl, overrides, effectiveAgentId)
}

/**
 * Restores `original` credentials when cancelling or undoing re-authorization,
 * while preserving any edits made to per-account settings fields (`base_url`,
 * `agent_id`, and client identity overrides).
 */
export function revertAuthorizedCredentials(
  original: Record<string, unknown>,
  baseUrl: string,
  overrides: IdentityOverrides,
  agentId: string
): Record<string, unknown> {
  return applyFormSettings({ ...original }, baseUrl, overrides, agentId)
}

export function unclaimedServerErrors(
  errors: Record<string, string> | null | undefined
): Array<[string, string]> {
  if (!errors) return []
  const claimed = new Set<string>(GROK_CLAIMED_FIELDS)
  return Object.entries(errors).filter(([k, msg]) => Boolean(msg) && !claimed.has(k))
}

export function isValidBaseUrl(raw: string): boolean {
  return BASE_URL_PATTERN.test(raw)
}

export function isValidHeaderField(raw: string): boolean {
  return HEADER_VALUE.test(raw)
}

export function isValidAgentId(raw: string): boolean {
  const s = raw.trim()
  if (!s) return true
  return HEADER_VALUE.test(raw) && UUID_V4.test(s)
}

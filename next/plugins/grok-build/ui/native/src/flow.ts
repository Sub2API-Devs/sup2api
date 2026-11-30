import type { GrokCredentials, IdentityOverrides } from './host'
import { BASE_URL_PATTERN, HEADER_VALUE } from './settings'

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

export const GROK_SETTING_FIELDS = [
  'base_url',
  'client_version',
  'client_identifier',
  'user_agent',
] as const

export const GROK_IDENTITY_FIELDS = [
  'client_version',
  'client_identifier',
  'user_agent',
] as const

export type GrokIdentityField = (typeof GROK_IDENTITY_FIELDS)[number]

export function strOf(obj: Record<string, unknown> | null | undefined, key: string): string {
  const v = obj?.[key]
  return typeof v === 'string' ? v : ''
}

export function extractOverrides(model: Record<string, unknown> | null | undefined): IdentityOverrides {
  return {
    client_version: strOf(model, 'client_version'),
    client_identifier: strOf(model, 'client_identifier'),
    user_agent: strOf(model, 'user_agent'),
  }
}

export function hasAccountToken(model: Record<string, unknown> | null | undefined, isApiKey: boolean): boolean {
  const key = isApiKey ? 'api_key' : 'access_token'
  return strOf(model, key).trim().length > 0
}

export function applyFormSettings(
  target: Record<string, unknown>,
  baseUrl: string,
  overrides: IdentityOverrides,
  isApiKey: boolean
): Record<string, unknown> {
  const next: Record<string, unknown> = { ...target }
  const setOrDel = (k: string, raw: string | undefined) => {
    const v = (raw ?? '').trim()
    if (v) next[k] = v
    else delete next[k]
  }
  setOrDel('base_url', baseUrl)
  if (!isApiKey) {
    setOrDel('client_version', overrides.client_version)
    setOrDel('client_identifier', overrides.client_identifier)
    setOrDel('user_agent', overrides.user_agent)
  } else {
    for (const k of GROK_IDENTITY_FIELDS) delete next[k]
  }
  delete next.sso_token
  return next
}

export function mergeAuthorizedCredentials(
  current: Record<string, unknown> | null | undefined,
  fresh: GrokCredentials,
  baseUrl: string,
  overrides: IdentityOverrides
): Record<string, unknown> {
  const next: Record<string, unknown> = { ...(current || {}) }
  for (const k of GROK_CREDENTIAL_FIELDS) delete next[k]
  for (const [k, v] of Object.entries(fresh)) {
    if (v !== undefined && v !== null) next[k] = v
  }
  return applyFormSettings(next, baseUrl, overrides, false)
}

/**
 * Restores `original` credentials when cancelling or undoing re-authorization,
 * while preserving any edits made to per-account settings fields (`base_url`
 * and client identity overrides).
 */
export function revertAuthorizedCredentials(
  original: Record<string, unknown>,
  baseUrl: string,
  overrides: IdentityOverrides,
  isApiKey: boolean
): Record<string, unknown> {
  return applyFormSettings({ ...original }, baseUrl, overrides, isApiKey)
}

export function unclaimedServerErrors(
  errors: Record<string, string> | null | undefined,
  isApiKey: boolean
): Array<[string, string]> {
  if (!errors) return []
  const claimed = isApiKey
    ? new Set<string>(['api_key', 'base_url'])
    : new Set<string>(GROK_SETTING_FIELDS)
  return Object.entries(errors).filter(([k, msg]) => Boolean(msg) && !claimed.has(k))
}

export function isValidBaseUrl(raw: string): boolean {
  return BASE_URL_PATTERN.test(raw)
}

export function isValidHeaderField(raw: string): boolean {
  return HEADER_VALUE.test(raw)
}

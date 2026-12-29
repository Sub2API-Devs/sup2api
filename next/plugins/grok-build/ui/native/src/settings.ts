import { SECRET_MASK, type Rules } from '@sub2api/ui'
import type { HubRemoteSettings } from './host'

/** The settings form: the connection Sup2API stores and the settings Grok Hub owns. */
export interface GrokBuildSettingsValue extends Record<string, unknown>, HubRemoteSettings {
  hub_base_url: string
  hub_api_key: string
}

export const REMOTE_DEFAULTS: HubRemoteSettings = {
  default_base_url: '',
  client_version: '',
  client_identifier: '',
  user_agent: '',
  session_pool_size: 4,
  session_ttl_minutes: 240,
  proactive_refresh_enabled: true,
}

export const SETTINGS_DEFAULTS: GrokBuildSettingsValue = { hub_base_url: '', hub_api_key: '', ...REMOTE_DEFAULTS }

/** The settings Grok Hub owns among `values`, with the defaults for those missing or of another type. */
export function pickRemoteSettings(values: object | null | undefined): HubRemoteSettings {
  const from = (values ?? {}) as Record<string, unknown>
  return Object.fromEntries(
    Object.entries(REMOTE_DEFAULTS).map(([k, fallback]) => [k, typeof from[k] === typeof fallback ? from[k] : fallback])
  ) as unknown as HubRemoteSettings
}

/** Valid HTTP header value: no control characters other than tab (Go: paramoverride.ValidHeaderValue). */
export const HEADER_VALUE = /^[^\x00-\x08\x0A-\x1F\x7F]*$/

/** Valid optional Base URL matching Go apikey.NormalizeBaseURL. */
export const BASE_URL_PATTERN = /^\s*(https?:\/\/[^\s/?#@]+(\/[^\s?#]*)?)?\s*$/i

/** Canonical RFC 9562 UUID string of any version (Go: grokbuild.isUUID). */
export const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i

/** An empty address, host:port or http(s) URL without credentials, query or fragment. */
export function isValidHubUrl(raw: unknown): boolean {
  const s = String(raw ?? '').trim()
  if (!s) return true
  if (/\s/.test(s) || !HEADER_VALUE.test(s)) return false
  try {
    const u = new URL(s.includes('://') ? s : `http://${s}`)
    return /^https?:$/.test(u.protocol) && !!u.hostname && !u.username && !u.password && !u.search && !u.hash
  } catch {
    return false
  }
}

/** A key (or the mask of a stored one) without spaces, and not of the kind that starts with `other`. */
export function isValidHubKey(raw: unknown, other: string): boolean {
  const s = String(raw ?? '').trim()
  return !s || s === SECRET_MASK || (HEADER_VALUE.test(s) && !/\s/.test(s) && !s.startsWith(other))
}

export const settingsRules = (t: (key: string) => string): Rules<GrokBuildSettingsValue> => {
  const header = { type: 'string', pattern: HEADER_VALUE, message: () => t('auth.headerInvalid') } as const
  return {
    hub_base_url: { type: 'string', max: 512, validator: (v) => isValidHubUrl(v) || t('settings.hubBaseUrlInvalid') },
    hub_api_key: { type: 'string', max: 512, validator: (v) => isValidHubKey(v, 'gkh_ak_') || t('settings.hubApiKeyInvalid') },
    default_base_url: { type: 'string', pattern: BASE_URL_PATTERN, message: () => t('auth.baseUrlInvalid') },
    client_version: header,
    client_identifier: header,
    user_agent: header,
    session_pool_size: { type: 'integer', min: 0, max: 64 },
    session_ttl_minutes: { type: 'integer', min: 5, max: 1440 },
    proactive_refresh_enabled: { type: 'boolean' },
  }
}

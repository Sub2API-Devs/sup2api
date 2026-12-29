import type { Rules } from '@sub2api/ui'
import { HEADER_VALUE, hubRules, type HubConnection } from '@subhub/plugin-ui'
import type { HubRemoteSettings } from './host'

export type AntigravitySettingsValue = HubConnection & HubRemoteSettings & Record<string, unknown>

/** Checks of the connection to antigravity-hub and of its keys. */
export const ANTIGRAVITY_HUB = hubRules({ adminPrefix: 'agh_adm_', accountPrefix: 'agh_ak_' })

export const UPSTREAM_ENGINES = ['auto', 'utls', 'acp'] as const
export const CLIENT_PERSONAS = ['cli', 'hub'] as const
export const UTLS_PROFILES = ['golang', 'chrome', 'randomized'] as const

export const MIN_SESSION_IDLE_TIMEOUT_SEC = 60
export const MAX_SESSION_IDLE_TIMEOUT_SEC = 86400
export const MAX_ACTIVE_SESSIONS_LIMIT = 10000
export const MIN_SESSION_RECYCLE_TURNS = 20
export const MAX_SESSION_RECYCLE_TURNS = 100000
export const MAX_GZIP_REQUEST_MIN_BYTES = 134217728

export const REMOTE_SETTINGS_DEFAULTS: HubRemoteSettings = {
  upstream_engine: 'auto',
  agy_bin: '/usr/local/bin/agy',
  upstream_base_url: 'https://daily-cloudcode-pa.googleapis.com',
  fallback_project_id: 'bamboo-precept-lgxtn',
  client_persona: 'cli',
  client_version: '1.6.0',
  utls_profile: 'golang',
  utls_http2: false,
  session_idle_timeout_sec: 900,
  max_active_sessions: 0,
  session_recycle_turns: 250,
  require_proxy: false,
  verify_egress_on_login: false,
  block_datacenter_asn: false,
  block_same_subnet24: false,
  block_tainted_ip: false,
  block_shared_egress: false,
  high_risk_proxy_hosts: ['isp.decodo.com', 'accel.ipflygates.com'],
  egress_check_url: 'https://ipinfo.io/json',
  quota_gate_enabled: true,
  min_remaining_fraction: 0,
  block_banned_family_group: true,
  normalize_requests: true,
  strip_billing_headers: true,
  gzip_request_min_bytes: 0
}

export function isValidProxyHostsList(raw: unknown): boolean {
  if (!Array.isArray(raw)) return false
  return raw.every((item) => typeof item === 'string' && HEADER_VALUE.test(item) && !/\s/.test(item.trim()))
}

function normalizeProxyHostsList(list: readonly unknown[]): string[] {
  const hosts = list.map((item) => (typeof item === 'string' ? item.trim().toLowerCase() : ''))
  return [...new Set(hosts.filter(Boolean))]
}

export function isValidSessionIdleTimeoutSec(raw: unknown): boolean {
  return (
    typeof raw === 'number' &&
    Number.isInteger(raw) &&
    (raw === 0 || (raw >= MIN_SESSION_IDLE_TIMEOUT_SEC && raw <= MAX_SESSION_IDLE_TIMEOUT_SEC))
  )
}

export function isValidSessionRecycleTurns(raw: unknown): boolean {
  return (
    typeof raw === 'number' &&
    Number.isInteger(raw) &&
    (raw === 0 || (raw >= MIN_SESSION_RECYCLE_TURNS && raw <= MAX_SESSION_RECYCLE_TURNS))
  )
}

const ENGINE_ALIASES: Record<string, string> = { http: 'utls', v1internal: 'utls' }
const PROFILE_ALIASES: Record<string, string> = { chrome_auto: 'chrome', random: 'randomized' }

/** An enum value as the hub stores it: older names replaced, the default for none. */
function normalizeEnum(raw: string, fallback: string, aliases: Record<string, string> = {}): string {
  const v = raw.trim().toLowerCase()
  return aliases[v] ?? (v || fallback)
}

/** The settings as the hub stores them: trimmed, with the current names of the enum values. */
export function normalizeRemoteSettings(values: HubRemoteSettings): HubRemoteSettings {
  const d = REMOTE_SETTINGS_DEFAULTS
  const trimmed = Object.fromEntries(Object.entries(values).map(([k, v]) => [k, typeof v === 'string' ? v.trim() : v]))
  return {
    ...(trimmed as unknown as HubRemoteSettings),
    upstream_engine: normalizeEnum(values.upstream_engine, d.upstream_engine, ENGINE_ALIASES),
    client_persona: normalizeEnum(values.client_persona, d.client_persona),
    utls_profile: normalizeEnum(values.utls_profile, d.utls_profile, PROFILE_ALIASES),
    high_risk_proxy_hosts: normalizeProxyHostsList(values.high_risk_proxy_hosts)
  }
}

export function settingsRules(t: (key: string) => string): Rules<AntigravitySettingsValue> {
  const header = { type: 'string', pattern: HEADER_VALUE, message: () => t('settings.controlCharsInvalid') } as const
  return {
    ...ANTIGRAVITY_HUB.connection(t),
    upstream_engine: { type: 'string', enum: UPSTREAM_ENGINES },
    upstream_base_url: header,
    fallback_project_id: header,
    client_persona: { type: 'string', enum: CLIENT_PERSONAS },
    client_version: header,
    utls_profile: { type: 'string', enum: UTLS_PROFILES },
    utls_http2: { type: 'boolean' },
    session_idle_timeout_sec: {
      type: 'integer',
      min: 0,
      max: MAX_SESSION_IDLE_TIMEOUT_SEC,
      validator: (v) => isValidSessionIdleTimeoutSec(v) || t('settings.sessionIdleTimeoutInvalid')
    },
    max_active_sessions: { type: 'integer', min: 0, max: MAX_ACTIVE_SESSIONS_LIMIT },
    session_recycle_turns: {
      type: 'integer',
      min: 0,
      max: MAX_SESSION_RECYCLE_TURNS,
      validator: (v) => isValidSessionRecycleTurns(v) || t('settings.sessionRecycleTurnsInvalid')
    },
    require_proxy: { type: 'boolean' },
    verify_egress_on_login: { type: 'boolean' },
    block_datacenter_asn: { type: 'boolean' },
    block_same_subnet24: { type: 'boolean' },
    block_tainted_ip: { type: 'boolean' },
    block_shared_egress: { type: 'boolean' },
    high_risk_proxy_hosts: { validator: (v) => isValidProxyHostsList(v) || t('settings.highRiskProxyHostsInvalid') },
    egress_check_url: header,
    quota_gate_enabled: { type: 'boolean' },
    min_remaining_fraction: { type: 'number', min: 0, max: 1 },
    block_banned_family_group: { type: 'boolean' },
    normalize_requests: { type: 'boolean' },
    strip_billing_headers: { type: 'boolean' },
    gzip_request_min_bytes: { type: 'integer', min: 0, max: MAX_GZIP_REQUEST_MIN_BYTES }
  }
}

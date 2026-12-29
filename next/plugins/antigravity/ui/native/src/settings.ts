import { SECRET_MASK, type Rules } from '@sub2api/ui'
import type { HubRemoteSettings } from './host'

export interface AntigravitySettingsValue extends Record<string, unknown>, HubRemoteSettings {
  hub_base_url: string
  hub_api_key: string
}

export const HEADER_SAFE_PATTERN = /^[^\r\n\x00-\x08\x0b-\x1f\x7f]*$/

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

export const SETTINGS_DEFAULTS: AntigravitySettingsValue = {
  hub_base_url: '',
  hub_api_key: '',
  ...REMOTE_SETTINGS_DEFAULTS,
  high_risk_proxy_hosts: [...REMOTE_SETTINGS_DEFAULTS.high_risk_proxy_hosts]
}

export function isValidHubBaseUrl(raw: unknown): boolean {
  if (raw === undefined || raw === null) return true
  if (typeof raw !== 'string') return false
  const s = raw.trim()
  if (!s) return true
  if (s.length > 512 || !HEADER_SAFE_PATTERN.test(s) || /\s/.test(s)) return false
  const withScheme = s.includes('://') ? s : `http://${s}`
  try {
    const u = new URL(withScheme)
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return false
    if (!u.hostname || u.username || u.password || u.search || u.hash) return false
    if (u.pathname.split('/').includes('..')) return false
    if (u.port) {
      const p = Number(u.port)
      if (!Number.isInteger(p) || p < 1 || p > 65535) return false
    }
    return true
  } catch {
    return false
  }
}

export function isValidSecretKey(raw: unknown): boolean {
  if (raw === undefined || raw === null) return true
  if (typeof raw !== 'string') return false
  const s = raw.trim()
  if (!s || s === SECRET_MASK) return true
  return s.length <= 512 && HEADER_SAFE_PATTERN.test(s) && !/\s/.test(s)
}

export function isValidProxyHostsList(raw: unknown): boolean {
  if (!Array.isArray(raw)) return false
  return raw.every((item) => typeof item === 'string' && HEADER_SAFE_PATTERN.test(item) && !/\s/.test(item.trim()))
}

export function normalizeProxyHostsList(raw: unknown): string[] {
  const list = Array.isArray(raw)
    ? raw
    : typeof raw === 'string'
      ? raw.split(/[\n,]+/)
      : []
  const seen = new Set<string>()
  const out: string[] = []
  for (const item of list) {
    const h = typeof item === 'string' ? item.trim().toLowerCase() : ''
    if (h && !seen.has(h)) {
      seen.add(h)
      out.push(h)
    }
  }
  return out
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

function normalizeUpstreamEngine(raw: unknown, fallback: string): string {
  if (typeof raw !== 'string' || !raw.trim()) return fallback
  const v = raw.trim().toLowerCase()
  return v === 'http' || v === 'v1internal' ? 'utls' : v
}

function normalizeUtlsProfile(raw: unknown, fallback: string): string {
  if (typeof raw !== 'string' || !raw.trim()) return fallback
  const v = raw.trim().toLowerCase()
  if (v === 'chrome_auto') return 'chrome'
  if (v === 'random') return 'randomized'
  return v
}

export function pickRemoteSettings(
  src: Partial<Record<keyof HubRemoteSettings, unknown>> | null | undefined
): HubRemoteSettings {
  const s = src ?? {}
  const d = REMOTE_SETTINGS_DEFAULTS
  return {
    upstream_engine: normalizeUpstreamEngine(s.upstream_engine, d.upstream_engine),
    agy_bin: typeof s.agy_bin === 'string' ? s.agy_bin.trim() : d.agy_bin,
    upstream_base_url: typeof s.upstream_base_url === 'string' ? s.upstream_base_url.trim() : d.upstream_base_url,
    fallback_project_id:
      typeof s.fallback_project_id === 'string' ? s.fallback_project_id.trim() : d.fallback_project_id,
    client_persona:
      typeof s.client_persona === 'string' && s.client_persona.trim()
        ? s.client_persona.trim().toLowerCase()
        : d.client_persona,
    client_version: typeof s.client_version === 'string' ? s.client_version.trim() : d.client_version,
    utls_profile: normalizeUtlsProfile(s.utls_profile, d.utls_profile),
    utls_http2: typeof s.utls_http2 === 'boolean' ? s.utls_http2 : d.utls_http2,
    session_idle_timeout_sec:
      typeof s.session_idle_timeout_sec === 'number' && Number.isFinite(s.session_idle_timeout_sec)
        ? s.session_idle_timeout_sec
        : d.session_idle_timeout_sec,
    max_active_sessions:
      typeof s.max_active_sessions === 'number' && Number.isFinite(s.max_active_sessions)
        ? s.max_active_sessions
        : d.max_active_sessions,
    session_recycle_turns:
      typeof s.session_recycle_turns === 'number' && Number.isFinite(s.session_recycle_turns)
        ? s.session_recycle_turns
        : d.session_recycle_turns,
    require_proxy: typeof s.require_proxy === 'boolean' ? s.require_proxy : d.require_proxy,
    verify_egress_on_login:
      typeof s.verify_egress_on_login === 'boolean' ? s.verify_egress_on_login : d.verify_egress_on_login,
    block_datacenter_asn: typeof s.block_datacenter_asn === 'boolean' ? s.block_datacenter_asn : d.block_datacenter_asn,
    block_same_subnet24: typeof s.block_same_subnet24 === 'boolean' ? s.block_same_subnet24 : d.block_same_subnet24,
    block_tainted_ip: typeof s.block_tainted_ip === 'boolean' ? s.block_tainted_ip : d.block_tainted_ip,
    block_shared_egress: typeof s.block_shared_egress === 'boolean' ? s.block_shared_egress : d.block_shared_egress,
    high_risk_proxy_hosts:
      s.high_risk_proxy_hosts !== undefined
        ? normalizeProxyHostsList(s.high_risk_proxy_hosts)
        : [...d.high_risk_proxy_hosts],
    egress_check_url: typeof s.egress_check_url === 'string' ? s.egress_check_url.trim() : d.egress_check_url,
    quota_gate_enabled: typeof s.quota_gate_enabled === 'boolean' ? s.quota_gate_enabled : d.quota_gate_enabled,
    min_remaining_fraction:
      typeof s.min_remaining_fraction === 'number' && Number.isFinite(s.min_remaining_fraction)
        ? s.min_remaining_fraction
        : d.min_remaining_fraction,
    block_banned_family_group:
      typeof s.block_banned_family_group === 'boolean' ? s.block_banned_family_group : d.block_banned_family_group,
    normalize_requests: typeof s.normalize_requests === 'boolean' ? s.normalize_requests : d.normalize_requests,
    strip_billing_headers:
      typeof s.strip_billing_headers === 'boolean' ? s.strip_billing_headers : d.strip_billing_headers,
    gzip_request_min_bytes:
      typeof s.gzip_request_min_bytes === 'number' && Number.isFinite(s.gzip_request_min_bytes)
        ? s.gzip_request_min_bytes
        : d.gzip_request_min_bytes
  }
}

/**
 * The settings of `next` that differ from `base`. Saving only these keeps what another console changed meanwhile, and
 * what the hub did not report and the form shows a default for. agy_bin is never one: the hub's environment sets it.
 */
export function changedRemoteSettings(base: HubRemoteSettings, next: HubRemoteSettings): Partial<HubRemoteSettings> {
  return Object.fromEntries(
    Object.entries(next).filter(
      ([key, v]) => key !== 'agy_bin' && JSON.stringify(v) !== JSON.stringify(base[key as keyof HubRemoteSettings])
    )
  )
}

export const SETTINGS_RULES: Rules<AntigravitySettingsValue> = {
  upstream_engine: { type: 'string', enum: UPSTREAM_ENGINES },
  upstream_base_url: { type: 'string', pattern: HEADER_SAFE_PATTERN },
  fallback_project_id: { type: 'string', pattern: HEADER_SAFE_PATTERN },
  client_persona: { type: 'string', enum: CLIENT_PERSONAS },
  client_version: { type: 'string', pattern: HEADER_SAFE_PATTERN },
  utls_profile: { type: 'string', enum: UTLS_PROFILES },
  utls_http2: { type: 'boolean' },
  session_idle_timeout_sec: {
    type: 'integer',
    min: 0,
    max: MAX_SESSION_IDLE_TIMEOUT_SEC,
    validator: (v) =>
      isValidSessionIdleTimeoutSec(v) ||
      'session_idle_timeout_sec must be 0 or between 60 and 86400 / 会话空闲超时必须为 0 或在 60 到 86400 秒之间'
  },
  max_active_sessions: { type: 'integer', min: 0, max: MAX_ACTIVE_SESSIONS_LIMIT },
  session_recycle_turns: {
    type: 'integer',
    min: 0,
    max: MAX_SESSION_RECYCLE_TURNS,
    validator: (v) =>
      isValidSessionRecycleTurns(v) ||
      'session_recycle_turns must be 0 or between 20 and 100000 / 会话轮换轮次必须为 0 或在 20 到 100000 之间'
  },
  require_proxy: { type: 'boolean' },
  verify_egress_on_login: { type: 'boolean' },
  block_datacenter_asn: { type: 'boolean' },
  block_same_subnet24: { type: 'boolean' },
  block_tainted_ip: { type: 'boolean' },
  block_shared_egress: { type: 'boolean' },
  egress_check_url: { type: 'string', pattern: HEADER_SAFE_PATTERN },
  quota_gate_enabled: { type: 'boolean' },
  min_remaining_fraction: { type: 'number', min: 0, max: 1 },
  block_banned_family_group: { type: 'boolean' },
  normalize_requests: { type: 'boolean' },
  strip_billing_headers: { type: 'boolean' },
  gzip_request_min_bytes: { type: 'integer', min: 0, max: MAX_GZIP_REQUEST_MIN_BYTES }
}

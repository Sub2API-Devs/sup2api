import type { Rules } from '@sub2api/ui'
import { HEADER_VALUE, hubRules, type HubConnection } from '@subhub/plugin-ui'
import type { HubRemoteSettings } from './host'

export type AntigravitySettingsValue = HubConnection & HubRemoteSettings & Record<string, unknown>

/** Checks of the connection to antigravity-hub and of its keys. */
export const ANTIGRAVITY_HUB = hubRules({ adminPrefix: 'agh_adm_', accountPrefix: 'agh_ak_' })

export const MIN_SESSION_IDLE_TIMEOUT_SEC = 60
export const MAX_SESSION_IDLE_TIMEOUT_SEC = 86400
export const MAX_ACTIVE_SESSIONS_LIMIT = 10000
export const MIN_SESSION_RECYCLE_TURNS = 20
export const MAX_SESSION_RECYCLE_TURNS = 100000

export const REMOTE_SETTINGS_DEFAULTS: HubRemoteSettings = {
  agy_bin: '/usr/local/bin/agy',
  session_idle_timeout_sec: 900,
  max_active_sessions: 0,
  session_recycle_turns: 250,
  require_proxy: false,
  block_datacenter_asn: false,
  block_same_subnet24: false,
  block_tainted_ip: false,
  block_shared_egress: false,
  high_risk_proxy_hosts: ['isp.decodo.com', 'accel.ipflygates.com'],
  quota_gate_enabled: true,
  min_remaining_fraction: 0,
  block_banned_family_group: true,
  normalize_requests: true,
  strip_billing_headers: true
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

/** The settings as the hub stores them: each proxy host once and in lower case. */
export function normalizeRemoteSettings(values: HubRemoteSettings): HubRemoteSettings {
  return { ...values, high_risk_proxy_hosts: normalizeProxyHostsList(values.high_risk_proxy_hosts) }
}

export function settingsRules(t: (key: string) => string): Rules<AntigravitySettingsValue> {
  return {
    ...ANTIGRAVITY_HUB.connection(t),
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
    block_datacenter_asn: { type: 'boolean' },
    block_same_subnet24: { type: 'boolean' },
    block_tainted_ip: { type: 'boolean' },
    block_shared_egress: { type: 'boolean' },
    high_risk_proxy_hosts: { validator: (v) => isValidProxyHostsList(v) || t('settings.highRiskProxyHostsInvalid') },
    quota_gate_enabled: { type: 'boolean' },
    min_remaining_fraction: { type: 'number', min: 0, max: 1 },
    block_banned_family_group: { type: 'boolean' },
    normalize_requests: { type: 'boolean' },
    strip_billing_headers: { type: 'boolean' }
  }
}

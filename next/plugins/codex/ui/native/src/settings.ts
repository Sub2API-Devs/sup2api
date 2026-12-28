import { SECRET_MASK, type Rules } from '@sub2api/ui'
import type { AutomationDefaults, HubRemoteSettings, ThresholdDir } from './host'

// Codex plugin settings (Go: persona.Settings, validated by
// persona.ParseAndValidateSettings and synced to Codex Hub PUT /api/v1/settings):
// external Codex Hub connection (`hub_base_url` + secret `hub_api_key`), default
// upstream client identity (`user_agent`, `originator`), session and root-turn
// pools, native Responses WebSocket and per-account connection cap, client
// online session, encrypted content rectification, and global quota/credits automation.
export interface CodexSettingsValue extends Record<string, unknown> {
  hub_base_url?: string
  hub_api_key?: string
  user_agent?: string
  originator?: string
  session_pool_size?: number
  session_ttl_minutes?: number
  turn_pool_size?: number
  turn_ttl_minutes?: number
  native_websocket_enabled?: boolean
  ws_max_connections?: number
  telemetry_enabled?: boolean
  encrypted_rectify_enabled?: boolean
  auto_reset_enabled?: boolean
  auto_reset_threshold_dir?: ThresholdDir
  auto_reset_days?: number
  auto_credits_enabled?: boolean
}

export const THRESHOLD_DIRS = ['gte', 'lte'] as const

export const DEFAULT_AUTOMATION: AutomationDefaults = {
  auto_reset_enabled: false,
  auto_reset_threshold_dir: 'gte',
  auto_reset_days: 3,
  auto_credits_enabled: false
}

export const SETTINGS_DEFAULTS: CodexSettingsValue = {
  hub_base_url: '',
  hub_api_key: '',
  user_agent: '',
  originator: '',
  session_pool_size: 4,
  session_ttl_minutes: 240,
  turn_pool_size: 5,
  turn_ttl_minutes: 10,
  native_websocket_enabled: true,
  ws_max_connections: 8,
  telemetry_enabled: true,
  encrypted_rectify_enabled: true,
  ...DEFAULT_AUTOMATION
}

export const REMOTE_SETTINGS_KEYS = [
  'user_agent',
  'originator',
  'session_pool_size',
  'session_ttl_minutes',
  'turn_pool_size',
  'turn_ttl_minutes',
  'native_websocket_enabled',
  'ws_max_connections',
  'telemetry_enabled',
  'encrypted_rectify_enabled',
  'auto_reset_enabled',
  'auto_reset_threshold_dir',
  'auto_reset_days',
  'auto_credits_enabled'
] as const satisfies readonly (keyof HubRemoteSettings)[]

/** Extracts the 14 remote-owned Codex Hub settings with defaults filled in. */
export function pickRemoteSettings(
  values: Partial<HubRemoteSettings> | CodexSettingsValue | null | undefined = {}
): HubRemoteSettings {
  const v = values ?? {}
  const num = (raw: unknown, fallback: number) => (typeof raw === 'number' && Number.isFinite(raw) ? raw : fallback)
  const bool = (raw: unknown, fallback: boolean) => (typeof raw === 'boolean' ? raw : fallback)
  return {
    user_agent: typeof v.user_agent === 'string' ? v.user_agent : '',
    originator: typeof v.originator === 'string' ? v.originator : '',
    session_pool_size: num(v.session_pool_size, SETTINGS_DEFAULTS.session_pool_size as number),
    session_ttl_minutes: num(v.session_ttl_minutes, SETTINGS_DEFAULTS.session_ttl_minutes as number),
    turn_pool_size: num(v.turn_pool_size, SETTINGS_DEFAULTS.turn_pool_size as number),
    turn_ttl_minutes: num(v.turn_ttl_minutes, SETTINGS_DEFAULTS.turn_ttl_minutes as number),
    native_websocket_enabled: bool(v.native_websocket_enabled, SETTINGS_DEFAULTS.native_websocket_enabled as boolean),
    ws_max_connections: num(v.ws_max_connections, SETTINGS_DEFAULTS.ws_max_connections as number),
    telemetry_enabled: bool(v.telemetry_enabled, SETTINGS_DEFAULTS.telemetry_enabled as boolean),
    encrypted_rectify_enabled: bool(v.encrypted_rectify_enabled, SETTINGS_DEFAULTS.encrypted_rectify_enabled as boolean),
    auto_reset_enabled: bool(v.auto_reset_enabled, DEFAULT_AUTOMATION.auto_reset_enabled),
    auto_reset_threshold_dir: v.auto_reset_threshold_dir === 'lte' ? 'lte' : 'gte',
    auto_reset_days: num(v.auto_reset_days, DEFAULT_AUTOMATION.auto_reset_days),
    auto_credits_enabled: bool(v.auto_credits_enabled, DEFAULT_AUTOMATION.auto_credits_enabled)
  }
}

/** A header value: no control character other than tab (Go: codexprim.IsValidHeaderValue). */
export const HEADER_VALUE = /^[^\x00-\x08\x0A-\x1F\x7F]*$/

/** Canonical RFC 9562 UUID v4 string (Go: codexprim.IsUUIDv4). */
export const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i

/**
 * Checks whether a Codex Hub base URL (empty, bare host:port, or http(s)://...)
 * matches Go persona.NormalizeBaseURL rules.
 */
export function isValidHubBaseUrl(raw: unknown): boolean {
  if (raw === undefined || raw === null) return true
  if (typeof raw !== 'string') return false
  const s = raw.trim()
  if (!s) return true
  if (s.length > 512 || !HEADER_VALUE.test(s) || /\s/.test(s)) return false
  const withScheme = s.includes('://') ? s : `http://${s}`
  try {
    const u = new URL(withScheme)
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return false
    if (!u.hostname || u.username !== '' || u.password !== '' || u.search !== '' || u.hash !== '') {
      return false
    }
    if (u.port !== '') {
      const p = Number(u.port)
      if (!Number.isInteger(p) || p < 1 || p > 65535) return false
    }
    return true
  } catch {
    return false
  }
}

/**
 * Checks whether a Codex Hub API key (or SECRET_MASK placeholder) is free of
 * spaces and control characters.
 */
export function isValidHubApiKey(raw: unknown): boolean {
  if (raw === undefined || raw === null) return true
  if (typeof raw !== 'string') return false
  const s = raw.trim()
  if (!s || s === SECRET_MASK) return true
  return s.length <= 512 && HEADER_VALUE.test(s) && !/\s/.test(s)
}

export const SETTINGS_RULES: Rules<CodexSettingsValue> = {
  hub_base_url: { type: 'string', max: 512, validator: (v) => isValidHubBaseUrl(v) || 'invalid hub_base_url' },
  hub_api_key: { type: 'string', max: 512, validator: (v) => isValidHubApiKey(v) || 'invalid hub_api_key' },
  user_agent: { type: 'string', pattern: HEADER_VALUE },
  originator: { type: 'string', pattern: HEADER_VALUE },
  session_pool_size: { type: 'integer', min: 0, max: 64 },
  session_ttl_minutes: { type: 'integer', min: 5, max: 1440 },
  turn_pool_size: { type: 'integer', min: 0, max: 128 },
  turn_ttl_minutes: { type: 'integer', min: 1, max: 1440 },
  native_websocket_enabled: { type: 'boolean' },
  ws_max_connections: { type: 'integer', min: 1, max: 1024 },
  telemetry_enabled: { type: 'boolean' },
  encrypted_rectify_enabled: { type: 'boolean' },
  auto_reset_enabled: { type: 'boolean' },
  auto_reset_threshold_dir: { type: 'string', enum: THRESHOLD_DIRS },
  auto_reset_days: { type: 'number', min: 0, max: 7 },
  auto_credits_enabled: { type: 'boolean' }
}

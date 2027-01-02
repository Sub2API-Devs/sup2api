import type { Rules } from '@sub2api/ui'
import { HEADER_VALUE, hubRules, type HubConnection } from '@subhub/plugin-ui'
import type { AutomationDefaults, HubRemoteSettings } from './host'
import { defaultPresetIdentity } from './presets/selector'
import { IANA_TIMEZONES } from './timezones'

// Codex plugin settings (Go: persona.Settings, validated by
// persona.ParseAndValidateSettings and synced to Codex Hub PUT /api/v1/settings):
// external Codex Hub connection (`hub_base_url` + secret `hub_api_key`), default
// upstream client identity (`user_agent`, `originator`), session and root-turn
// pools, native Responses WebSocket and per-account connection cap, client
// online session, encrypted content rectification, and global quota/credits automation.
export type CodexSettingsValue = HubConnection & HubRemoteSettings & Record<string, unknown>

export const THRESHOLD_DIRS = ['gte', 'lte'] as const

export const DEFAULT_AUTOMATION: AutomationDefaults = {
  auto_reset_enabled: false,
  auto_reset_threshold_dir: 'gte',
  auto_reset_days: 3,
  auto_credits_enabled: false
}

const DEFAULT_IDENTITY = defaultPresetIdentity()

/** What the form shows for the settings of Codex Hub while they are unknown. */
export const REMOTE_DEFAULTS: HubRemoteSettings = {
  user_agent: DEFAULT_IDENTITY.userAgent,
  originator: DEFAULT_IDENTITY.originator,
  session_pool_size: 4,
  session_ttl_minutes: 240,
  turn_pool_size: 5,
  turn_ttl_minutes: 10,
  native_websocket_enabled: true,
  ws_max_connections: 8,
  telemetry_enabled: false,
  encrypted_rectify_enabled: true,
  require_proxy: false,
  timezone: 'server',
  ...DEFAULT_AUTOMATION
}

/** Checks of the connection to Codex Hub and of its keys. */
export const CODEX_HUB = hubRules({ adminPrefix: 'cxh_adm_', accountPrefix: 'cxh_ak_' })

/** Canonical RFC 9562 UUID v4 string (Go: codexprim.IsUUIDv4). */
export const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i

export const TIMEZONE_OPTIONS = IANA_TIMEZONES.map((name) => ({ value: name, label: name }))

/** Whether `name` is a time zone Codex Hub takes: an area and a city, or UTC (Go: codexprim.validTimezoneName). */
export function isTimezone(name: unknown): boolean {
  if (typeof name !== 'string' || (name !== 'UTC' && !name.includes('/'))) return false
  try {
    return Boolean(new Intl.DateTimeFormat('en', { timeZone: name }))
  } catch {
    return false
  }
}

/** The rules of the settings Codex Hub owns; those of the connection are CODEX_HUB's. */
export const REMOTE_SETTINGS_RULES: Rules<CodexSettingsValue> = {
  user_agent: { type: 'string', required: true, pattern: HEADER_VALUE },
  originator: { type: 'string', pattern: HEADER_VALUE },
  session_pool_size: { type: 'integer', min: 0, max: 64 },
  session_ttl_minutes: { type: 'integer', min: 5, max: 1440 },
  turn_pool_size: { type: 'integer', min: 0, max: 128 },
  turn_ttl_minutes: { type: 'integer', min: 1, max: 1440 },
  native_websocket_enabled: { type: 'boolean' },
  ws_max_connections: { type: 'integer', min: 1, max: 1024 },
  telemetry_enabled: { type: 'boolean' },
  encrypted_rectify_enabled: { type: 'boolean' },
  require_proxy: { type: 'boolean' },
  timezone: { type: 'string' },
  auto_reset_enabled: { type: 'boolean' },
  auto_reset_threshold_dir: { type: 'string', enum: THRESHOLD_DIRS },
  auto_reset_days: { type: 'number', min: 0, max: 7 },
  auto_credits_enabled: { type: 'boolean' }
}

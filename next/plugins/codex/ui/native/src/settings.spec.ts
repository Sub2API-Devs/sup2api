import { SECRET_MASK } from '@sub2api/ui'
import { HEADER_VALUE } from '@subhub/plugin-ui'
import { describe, expect, it } from 'vitest'
import { CODEX_HUB, DEFAULT_AUTOMATION, REMOTE_DEFAULTS, REMOTE_SETTINGS_RULES, THRESHOLD_DIRS } from './settings'

describe('settings schema, hub validators & restored 0.8.15 defaults', () => {
  it('defines Hub connection, client session/pool defaults, and safe off-by-default automation defaults', () => {
    expect(DEFAULT_AUTOMATION).toEqual({
      auto_reset_enabled: false,
      auto_reset_threshold_dir: 'gte',
      auto_reset_days: 3,
      auto_credits_enabled: false
    })
    expect(REMOTE_DEFAULTS).toEqual({
      user_agent: 'Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)',
      originator: 'Codex Desktop',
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
    })
    expect(THRESHOLD_DIRS).toEqual(['gte', 'lte'])
  })

  it('validates hub_base_url (IP:Port and http(s) URLs) matching Go persona.NormalizeBaseURL', () => {
    expect(CODEX_HUB.isBaseUrl('')).toBe(true)
    expect(CODEX_HUB.isBaseUrl('   ')).toBe(true)
    expect(CODEX_HUB.isBaseUrl('203.0.113.10:18900')).toBe(true)
    expect(CODEX_HUB.isBaseUrl('127.0.0.1:18900')).toBe(true)
    expect(CODEX_HUB.isBaseUrl('http://203.0.113.10:18900')).toBe(true)
    expect(CODEX_HUB.isBaseUrl('https://codex-hub.example.com/subpath/')).toBe(true)

    expect(CODEX_HUB.isBaseUrl('ftp://codex-hub.example.com')).toBe(false)
    expect(CODEX_HUB.isBaseUrl('http://user:pass@127.0.0.1:18900')).toBe(false)
    expect(CODEX_HUB.isBaseUrl('http://127.0.0.1:18900?x=1')).toBe(false)
    expect(CODEX_HUB.isBaseUrl('http://127.0.0.1:18900#frag')).toBe(false)
    expect(CODEX_HUB.isBaseUrl('203.0.113.10:70000')).toBe(false)
    expect(CODEX_HUB.isBaseUrl('203.0.113.10 :18900')).toBe(false)
  })

  it('validates hub_api_key and accepts core SECRET_MASK', () => {
    expect(CODEX_HUB.isAdminKey('')).toBe(true)
    expect(CODEX_HUB.isAdminKey(SECRET_MASK)).toBe(true)
    expect(CODEX_HUB.isAdminKey('cxh_adm_1234567890abcdef')).toBe(true)
    expect(CODEX_HUB.isAdminKey('cxh_adm_bad space')).toBe(false)
    expect(CODEX_HUB.isAdminKey('cxh_adm_bad\nline')).toBe(false)
  })

  it('declares validation rules for connection, client identity, pools, websocket, online session, rectify, and automation', () => {
    expect(REMOTE_SETTINGS_RULES.user_agent).toEqual({ type: 'string', required: true, pattern: HEADER_VALUE })
    expect(REMOTE_SETTINGS_RULES.originator).toEqual({ type: 'string', pattern: HEADER_VALUE })
    expect(REMOTE_SETTINGS_RULES.session_pool_size).toEqual({ type: 'integer', min: 0, max: 64 })
    expect(REMOTE_SETTINGS_RULES.session_ttl_minutes).toEqual({ type: 'integer', min: 5, max: 1440 })
    expect(REMOTE_SETTINGS_RULES.turn_pool_size).toEqual({ type: 'integer', min: 0, max: 128 })
    expect(REMOTE_SETTINGS_RULES.turn_ttl_minutes).toEqual({ type: 'integer', min: 1, max: 1440 })
    expect(REMOTE_SETTINGS_RULES.native_websocket_enabled).toEqual({ type: 'boolean' })
    expect(REMOTE_SETTINGS_RULES.ws_max_connections).toEqual({ type: 'integer', min: 1, max: 1024 })
    expect(REMOTE_SETTINGS_RULES.telemetry_enabled).toEqual({ type: 'boolean' })
    expect(REMOTE_SETTINGS_RULES.encrypted_rectify_enabled).toEqual({ type: 'boolean' })
    expect(REMOTE_SETTINGS_RULES.auto_reset_enabled).toEqual({ type: 'boolean' })
    expect(REMOTE_SETTINGS_RULES.auto_reset_threshold_dir).toEqual({ type: 'string', enum: THRESHOLD_DIRS })
    expect(REMOTE_SETTINGS_RULES.auto_reset_days).toEqual({ type: 'number', min: 0, max: 7 })
    expect(REMOTE_SETTINGS_RULES.auto_credits_enabled).toEqual({ type: 'boolean' })
  })

  it('has a default and a rule for each of the 16 settings of Codex Hub', () => {
    expect(Object.keys(REMOTE_DEFAULTS)).toHaveLength(16)
    expect(Object.keys(REMOTE_SETTINGS_RULES).sort()).toEqual(Object.keys(REMOTE_DEFAULTS).sort())
  })
})

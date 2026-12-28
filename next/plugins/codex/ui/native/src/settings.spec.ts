import { SECRET_MASK } from '@sub2api/ui'
import { describe, expect, it } from 'vitest'
import {
  DEFAULT_AUTOMATION,
  HEADER_VALUE,
  isValidHubApiKey,
  isValidHubBaseUrl,
  pickRemoteSettings,
  REMOTE_SETTINGS_KEYS,
  SETTINGS_DEFAULTS,
  SETTINGS_RULES,
  THRESHOLD_DIRS
} from './settings'

describe('settings schema, hub validators & restored 0.8.15 defaults', () => {
  it('defines Hub connection, client session/pool defaults, and safe off-by-default automation defaults', () => {
    expect(DEFAULT_AUTOMATION).toEqual({
      auto_reset_enabled: false,
      auto_reset_threshold_dir: 'gte',
      auto_reset_days: 3,
      auto_credits_enabled: false
    })
    expect(SETTINGS_DEFAULTS).toEqual({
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
    })
    expect(THRESHOLD_DIRS).toEqual(['gte', 'lte'])
  })

  it('validates hub_base_url (IP:Port and http(s) URLs) matching Go persona.NormalizeBaseURL', () => {
    expect(isValidHubBaseUrl('')).toBe(true)
    expect(isValidHubBaseUrl('   ')).toBe(true)
    expect(isValidHubBaseUrl('51.81.184.226:18900')).toBe(true)
    expect(isValidHubBaseUrl('127.0.0.1:18900')).toBe(true)
    expect(isValidHubBaseUrl('http://51.81.184.226:18900')).toBe(true)
    expect(isValidHubBaseUrl('https://codex-hub.example.com/subpath/')).toBe(true)

    expect(isValidHubBaseUrl('ftp://codex-hub.example.com')).toBe(false)
    expect(isValidHubBaseUrl('http://user:pass@127.0.0.1:18900')).toBe(false)
    expect(isValidHubBaseUrl('http://127.0.0.1:18900?x=1')).toBe(false)
    expect(isValidHubBaseUrl('http://127.0.0.1:18900#frag')).toBe(false)
    expect(isValidHubBaseUrl('51.81.184.226:70000')).toBe(false)
    expect(isValidHubBaseUrl('51.81.184.226 :18900')).toBe(false)
  })

  it('validates hub_api_key and accepts core SECRET_MASK', () => {
    expect(isValidHubApiKey('')).toBe(true)
    expect(isValidHubApiKey(SECRET_MASK)).toBe(true)
    expect(isValidHubApiKey('cxh_adm_1234567890abcdef')).toBe(true)
    expect(isValidHubApiKey('cxh_adm_bad space')).toBe(false)
    expect(isValidHubApiKey('cxh_adm_bad\nline')).toBe(false)
  })

  it('declares validation rules for connection, client identity, pools, websocket, online session, rectify, and automation', () => {
    expect(SETTINGS_RULES.user_agent).toEqual({ type: 'string', pattern: HEADER_VALUE })
    expect(SETTINGS_RULES.originator).toEqual({ type: 'string', pattern: HEADER_VALUE })
    expect(SETTINGS_RULES.session_pool_size).toEqual({ type: 'integer', min: 0, max: 64 })
    expect(SETTINGS_RULES.session_ttl_minutes).toEqual({ type: 'integer', min: 5, max: 1440 })
    expect(SETTINGS_RULES.turn_pool_size).toEqual({ type: 'integer', min: 0, max: 128 })
    expect(SETTINGS_RULES.turn_ttl_minutes).toEqual({ type: 'integer', min: 1, max: 1440 })
    expect(SETTINGS_RULES.native_websocket_enabled).toEqual({ type: 'boolean' })
    expect(SETTINGS_RULES.ws_max_connections).toEqual({ type: 'integer', min: 1, max: 1024 })
    expect(SETTINGS_RULES.telemetry_enabled).toEqual({ type: 'boolean' })
    expect(SETTINGS_RULES.encrypted_rectify_enabled).toEqual({ type: 'boolean' })
    expect(SETTINGS_RULES.auto_reset_enabled).toEqual({ type: 'boolean' })
    expect(SETTINGS_RULES.auto_reset_threshold_dir).toEqual({ type: 'string', enum: THRESHOLD_DIRS })
    expect(SETTINGS_RULES.auto_reset_days).toEqual({ type: 'number', min: 0, max: 7 })
    expect(SETTINGS_RULES.auto_credits_enabled).toEqual({ type: 'boolean' })
  })

  it('extracts all 14 remote Codex Hub settings via REMOTE_SETTINGS_KEYS and pickRemoteSettings', () => {
    expect(REMOTE_SETTINGS_KEYS).toHaveLength(14)
    expect(REMOTE_SETTINGS_KEYS).not.toContain('hub_base_url')
    expect(REMOTE_SETTINGS_KEYS).not.toContain('hub_api_key')

    expect(pickRemoteSettings({})).toEqual({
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
      auto_reset_enabled: false,
      auto_reset_threshold_dir: 'gte',
      auto_reset_days: 3,
      auto_credits_enabled: false
    })

    expect(
      pickRemoteSettings({
        hub_base_url: 'http://127.0.0.1:18900',
        hub_api_key: SECRET_MASK,
        user_agent: 'codex-tui/0.180.0',
        originator: 'codex-tui',
        session_pool_size: 0,
        session_ttl_minutes: 60,
        turn_pool_size: 0,
        turn_ttl_minutes: 5,
        native_websocket_enabled: false,
        ws_max_connections: 16,
        telemetry_enabled: false,
        encrypted_rectify_enabled: false,
        auto_reset_enabled: true,
        auto_reset_threshold_dir: 'lte',
        auto_reset_days: 0,
        auto_credits_enabled: true
      })
    ).toEqual({
      user_agent: 'codex-tui/0.180.0',
      originator: 'codex-tui',
      session_pool_size: 0,
      session_ttl_minutes: 60,
      turn_pool_size: 0,
      turn_ttl_minutes: 5,
      native_websocket_enabled: false,
      ws_max_connections: 16,
      telemetry_enabled: false,
      encrypted_rectify_enabled: false,
      auto_reset_enabled: true,
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 0,
      auto_credits_enabled: true
    })
  })
})

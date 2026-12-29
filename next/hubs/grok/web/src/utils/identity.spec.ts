import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  IDENTITY_PRESETS,
  OFFICIAL_BASE_URLS,
  agentIdError,
  baseUrlError,
  detectIdentityPreset,
  emptyIdentity,
  randomUuidV4,
  summarizeIdentity
} from './identity'

describe('utils/identity', () => {
  afterEach(() => vi.unstubAllGlobals())

  it('offers the four platforms of the current version', () => {
    expect(IDENTITY_PRESETS.map((p) => p.identity.user_agent)).toEqual([
      'grok-shell/1.0.45 (linux; x86_64)',
      'grok-shell/1.0.45 (linux; aarch64)',
      'grok-shell/1.0.45 (macos; aarch64)',
      'grok-shell/1.0.45 (windows; x86_64)'
    ])
    for (const { key, identity } of IDENTITY_PRESETS) expect(detectIdentityPreset(identity)).toBe(key)
  })

  it('tells following, preset and own identities apart', () => {
    expect(detectIdentityPreset(emptyIdentity())).toBe('inherit')
    const own = { ...emptyIdentity(), client_version: '2.0.0' }
    expect(detectIdentityPreset(own)).toBe('custom')
    expect(summarizeIdentity(own).badge).toBe('2.0.0')
    expect(summarizeIdentity(emptyIdentity()).badge).toBe('跟随全局')
    expect(summarizeIdentity({ ...emptyIdentity(), user_agent: 'x/1 (a; b)' })).toEqual({ badge: 'x/1', detail: 'x/1 (a; b)' })
  })

  it('makes valid UUIDs without crypto.randomUUID, which plain HTTP pages lack', () => {
    const getRandomValues = crypto.getRandomValues.bind(crypto)
    vi.stubGlobal('crypto', { getRandomValues })
    const ids = Array.from({ length: 50 }, randomUuidV4)
    expect(new Set(ids).size).toBe(50)
    expect(ids.filter((id) => agentIdError(id))).toEqual([])
  })

  it('refuses other agent ids and addresses, but keeps what an account already has', () => {
    expect(agentIdError('not-a-uuid')).not.toBe('')
    expect(agentIdError('550e8400-e29b-11d4-a716-446655440000')).not.toBe('')
    expect(agentIdError('legacy', 'legacy')).toBe('')
    for (const url of [...OFFICIAL_BASE_URLS, 'https://api.x.ai', 'https://api.x.ai/v1/', '']) expect(baseUrlError(url), url).toBe('')
    for (const url of ['http://api.x.ai/v1', 'https://api.x.ai.evil.test/v1', 'https://api.x.ai/v2', 'https://u@api.x.ai/v1']) {
      expect(baseUrlError(url), url).not.toBe('')
    }
    expect(baseUrlError('https://old.test/v1', 'https://old.test/v1')).toBe('')
  })
})

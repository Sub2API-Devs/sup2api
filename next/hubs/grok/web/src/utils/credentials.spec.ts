import { describe, expect, it } from 'vitest'
import { parseCredentialsJson, validateCallbackUrl } from './credentials'

const SCOPE = 'https://auth.x.ai::b1a00492-073a-47ea-816f-4c329264a828'
const parse = (value: unknown) => parseCredentialsJson(JSON.stringify(value))

describe('parseCredentialsJson', () => {
  it('reads the regular sign-in of ~/.grok/auth.json among other scopes', () => {
    const parsed = parse({
      'xai::api_key': { key: 'xai-secret', auth_mode: 'api_key' },
      'https://sso.example.com::x': { key: 'other' },
      [SCOPE]: { key: 'at', refresh_token: 'rt', auth_mode: 'oidc', expires_at: '2027-01-01T00:00:00Z' }
    })
    expect(parsed?.tokens).toEqual({ access_token: 'at', refresh_token: 'rt', id_token: '', expires_at: 1_798_761_600 })
  })

  it('takes another sign-in when the regular one is missing, but never an API key', () => {
    expect(parse({ 'https://sso.example.com::x': { key: 'other' } })?.tokens.access_token).toBe('other')
    expect(parse({ 'xai::api_key': { key: 'xai-secret', auth_mode: 'api_key' } })).toBeNull()
  })

  it.each([
    ['flat', (c: object) => c],
    ['under credentials', (c: object) => ({ name: 'a', credentials: c })],
    ['under tokens', (c: object) => ({ tokens: c })]
  ])('reads an exported account (%s) with its identity', (_name, wrap) => {
    const parsed = parse(wrap({ access_token: ' at ', refresh_token: 'rt', id_token: 'it', expires_at: 1_800_000_000_000, agent_id: 'aid', client_version: '1.0.40' }))
    expect(parsed?.tokens).toEqual({ access_token: 'at', refresh_token: 'rt', id_token: 'it', expires_at: 1_800_000_000 })
    expect(parsed?.profile).toMatchObject({ agent_id: 'aid', client_version: '1.0.40', base_url: '' })
  })

  it.each(['', '{', '[]', 'null', '"x"', '{}', '{"a":{"b":1}}'])('returns null for %s', (text) => {
    expect(parseCredentialsJson(text)).toBeNull()
  })
})

describe('validateCallbackUrl', () => {
  it.each([
    ['', 'empty'],
    ['http://127.0.0.1:56121/callback?code=c&state=s', 'ok'],
    [' "http://127.0.0.1:56121/callback?code=c&amp;state=s" ', 'ok'],
    ['code=c&state=s', 'ok'],
    ['http://127.0.0.1:56121/callback#code=c', 'ok'],
    ['http://127.0.0.1:56121/callback?error=access_denied', 'denied'],
    ['http://127.0.0.1:56121/callback', 'no_code'],
    ['http://127.0.0.1:56121/callback?code=%zz', 'invalid']
  ])('%s is %s', (url, expected) => {
    expect(validateCallbackUrl(url)).toBe(expected)
  })
})

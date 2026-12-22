import { describe, expect, it } from 'vitest'
import { agentOf, AUTOMATION_FIELDS, callbackShape, CODEX_FIELDS, DEFAULT_POLL_MS, formatCountdown, formatUnknownPlanLabel, generateUUIDv4, hasAccessToken, KNOWN_PLANS, mergeCredentials, MIN_POLL_SECONDS, normalizePlanType, pollDelay, revertAuthorizedCredentials, summarize, withAgent } from './flow'
import { UUID_V4 } from './settings'

describe('withAgent', () => {
  it('takes the client headers the source has and keeps the rest of the base', () => {
    const base = { access_token: '******', user_agent: 'old-ua', originator: 'old-or' }
    expect(withAgent(base, { access_token: 'x', user_agent: 'new-ua' })).toEqual({ access_token: '******', user_agent: 'new-ua', originator: 'old-or' })
    expect(withAgent(base, null)).toEqual(base)
  })

  it('a re-authorization keeps them', () => {
    expect(mergeCredentials({ access_token: '******', user_agent: 'ua', originator: 'or' }, { access_token: 'at' })).toEqual({ access_token: 'at', user_agent: 'ua', originator: 'or' })
  })

  it('preserves all 4 automation override fields across re-authorization and undo', () => {
    expect(AUTOMATION_FIELDS).toEqual(['auto_reset_mode', 'auto_reset_threshold_dir', 'auto_reset_days', 'auto_credits_mode'])
    const auto = {
      auto_reset_mode: 'on',
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 2.5,
      auto_credits_mode: 'off'
    }
    expect(withAgent({ access_token: '******' }, auto)).toEqual({ access_token: '******', ...auto })
    expect(mergeCredentials({ access_token: '******', ...auto }, { access_token: 'at', email: 'me@x.com' })).toEqual({
      access_token: 'at',
      email: 'me@x.com',
      ...auto
    })
    // Reverting after operator cleared overrides back to inherit does not revive stale overrides from original
    const original = { access_token: '******', ...auto }
    expect(revertAuthorizedCredentials(original, { access_token: 'at', auto_credits_mode: 'on' }, { access_token: 'at' })).toEqual({
      access_token: '******',
      auto_credits_mode: 'on'
    })
  })
})

describe('agentOf & generateUUIDv4', () => {
  it('reads the client headers, "" where there is none or not a string, and includes valid UUIDv4 installation_id', () => {
    const id = generateUUIDv4()
    expect(UUID_V4.test(id)).toBe(true)
    expect(generateUUIDv4()).not.toBe(id)
    expect(agentOf({ access_token: 'x', user_agent: 'ua', originator: 7 })).toEqual({ user_agent: 'ua', originator: '' })
    expect(agentOf({ user_agent: 'ua', originator: 'or', installation_id: id })).toEqual({ user_agent: 'ua', originator: 'or', installation_id: id })
    expect(agentOf({ user_agent: 'ua', installation_id: 'not-a-uuid' })).toEqual({ user_agent: 'ua', originator: '' })
    expect(agentOf(null)).toEqual({ user_agent: '', originator: '' })
  })
})

describe('mergeCredentials', () => {
  it('replaces every flow field and keeps the others', () => {
    const current = { access_token: '******', refresh_token: '******', id_token: '******', plan_type: 'plus', chatgpt_account_id: 'acc', note: 'kept' }
    const out = mergeCredentials(current, { access_token: 'at', refresh_token: 'rt', expires_at: 100, email: 'a@b.c', chatgpt_account_id: 'acc-2' })
    expect(out).toEqual({ note: 'kept', access_token: 'at', refresh_token: 'rt', expires_at: 100, email: 'a@b.c', chatgpt_account_id: 'acc-2' })
    // A masked id_token must not survive a login that did not return one.
    expect(out).not.toHaveProperty('id_token')
    expect(current.access_token).toBe('******')
  })

  it('starts from nothing when creating and keeps existing installation_id on re-auth', () => {
    expect(mergeCredentials(undefined, { access_token: 'a', refresh_token: 'r', installation_id: 'inst-fresh' })).toEqual({
      access_token: 'a',
      refresh_token: 'r',
      installation_id: 'inst-fresh'
    })
    expect(
      mergeCredentials({ access_token: '******', installation_id: 'inst-existing', user_agent: '' }, { access_token: 'a2', installation_id: 'inst-new', user_agent: 'server-ua' })
    ).toEqual({
      access_token: 'a2',
      installation_id: 'inst-existing',
      user_agent: ''
    })
  })

  it('drops auto-generated fresh installation_id when reverting in create mode while keeping custom edits', () => {
    const fresh = { access_token: 'a', installation_id: 'inst-auto' }
    expect(revertAuthorizedCredentials({}, { access_token: 'a', installation_id: 'inst-auto', originator: 'ops' }, fresh)).toEqual({
      originator: 'ops'
    })
    expect(revertAuthorizedCredentials({}, { access_token: 'a', installation_id: 'inst-custom' }, fresh)).toEqual({
      installation_id: 'inst-custom'
    })
  })

  it('covers the documented credential fields', () => {
    expect([...CODEX_FIELDS].sort()).toEqual(['access_token', 'chatgpt_account_id', 'email', 'expires_at', 'id_token', 'plan_type', 'refresh_token'])
  })
})

describe('hasAccessToken', () => {
  it('counts a real or masked token', () => {
    expect(hasAccessToken({ access_token: 'x' })).toBe(true)
    expect(hasAccessToken({ access_token: '******' })).toBe(true)
    expect(hasAccessToken({ access_token: '  ' })).toBe(false)
    expect(hasAccessToken({})).toBe(false)
    expect(hasAccessToken(null)).toBe(false)
  })
})

describe('summarize', () => {
  it('reads email, plan, expiry (seconds → ms) and ids', () => {
    expect(summarize({ email: ' a@b.c ', plan_type: 'pro', expires_at: 1700000000, chatgpt_account_id: 'acc', subscription_active_until: '2026-12-02T10:30:52Z' })).toEqual({
      email: 'a@b.c',
      plan: 'pro',
      expiresAt: 1700000000000,
      accountId: 'acc',
      activeUntil: '2026-12-02T10:30:52Z'
    })
    expect(summarize({ expires_at: 'soon' }).expiresAt).toBeNull()
    expect(summarize(undefined)).toEqual({ email: '', plan: '', expiresAt: null, accountId: '', activeUntil: '' })
  })
})

describe('formatCountdown', () => {
  it('formats m:ss and h:mm:ss', () => {
    expect(formatCountdown(0)).toBe('0:00')
    expect(formatCountdown(-5)).toBe('0:00')
    expect(formatCountdown(65)).toBe('1:05')
    expect(formatCountdown(900)).toBe('15:00')
    expect(formatCountdown(3725)).toBe('1:02:05')
  })
})

describe('callbackShape', () => {
  it('classifies the pasted callback address', () => {
    expect(callbackShape('')).toBe('empty')
    expect(callbackShape('  ')).toBe('empty')
    expect(callbackShape(' "" ')).toBe('empty')
    expect(callbackShape('http://127.0.0.1:1455/auth/callback?error=access_denied&state=s')).toBe('denied')
    expect(callbackShape('http://127.0.0.1:1455/auth/callback?state=s')).toBe('no_code')
    expect(callbackShape('http://127.0.0.1:1455/auth/callback')).toBe('no_code')
    expect(callbackShape('hello world')).toBe('no_code')
    expect(callbackShape(' http://127.0.0.1:1455/auth/callback?code=abc&state=s ')).toBe('ok')
  })

  it('accepts what the plugin parseCallback accepts', () => {
    expect(callbackShape('code=abc&state=s')).toBe('ok')
    expect(callbackShape('?code=abc&state=s')).toBe('ok')
    expect(callbackShape('127.0.0.1:1455/auth/callback?state=s&code=a%2Fb')).toBe('ok')
    expect(callbackShape('  "http://127.0.0.1:1455/auth/callback?code=abc&amp;state=s"\n')).toBe('ok')
    expect(callbackShape('<http://127.0.0.1:1455/auth/callback?error=access_denied&state=s>')).toBe('denied')
    expect(callbackShape('http://127.0.0.1:1455/auth/callback#code=abc&state=s')).toBe('ok')
    expect(callbackShape('http://127.0.0.1:1455/auth/callback?code=abc#frag')).toBe('ok')
    expect(callbackShape('ftp://127.0.0.1/x?code=1')).toBe('ok')
  })

  it('flags what the plugin cannot read', () => {
    expect(callbackShape('%zz=1')).toBe('invalid')
    expect(callbackShape('http://127.0.0.1:1455/auth/callback?code=a%2&state=s')).toBe('invalid')
    expect(callbackShape('code=abc;state=s')).toBe('invalid')
  })
})

describe('pollDelay', () => {
  it('uses the interval with a floor and a default', () => {
    expect(pollDelay(5)).toBe(5000)
    expect(pollDelay('8')).toBe(8000)
    expect(pollDelay(1)).toBe(MIN_POLL_SECONDS * 1000)
    expect(pollDelay(0)).toBe(DEFAULT_POLL_MS)
    expect(pollDelay('x')).toBe(DEFAULT_POLL_MS)
    expect(pollDelay(undefined)).toBe(DEFAULT_POLL_MS)
  })
})

describe('KNOWN_PLANS, normalizePlanType & formatUnknownPlanLabel', () => {
  it('includes all 22 official codex-rs KnownPlan SKUs plus wham/usage SKUs and normalizes aliases', () => {
    const official22 = [
      'free',
      'go',
      'plus',
      'pro',
      'prolite',
      'promax',
      'team',
      'self_serve_business_prolite',
      'self_serve_business_usage_based',
      'business',
      'ent26',
      'hc_consumption',
      'law',
      'finserv',
      'enterprise_cbp_automation',
      'enterprise_cbp_usage_based',
      'enterprise',
      'edu',
      'edu_plus',
      'edu_pro',
      'sci',
      'sci_plus'
    ]
    for (const sku of [...official22, 'guest', 'free_workspace', 'quorum', 'k12']) {
      expect(KNOWN_PLANS).toContain(sku)
    }
    expect(normalizePlanType(' HC ')).toBe('enterprise')
    expect(normalizePlanType('Education')).toBe('edu')
    expect(normalizePlanType('sci_plus')).toBe('sci_plus')
    expect(formatUnknownPlanLabel('future_custom_tier')).toBe('Future Custom Tier')
    expect(formatUnknownPlanLabel('enterprise-v3')).toBe('Enterprise V3')
    expect(formatUnknownPlanLabel('   ')).toBe('')
  })
})

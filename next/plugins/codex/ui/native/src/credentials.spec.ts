import { describe, expect, it } from 'vitest'
import {
  ACCOUNT_SETTINGS_FIELDS,
  accountKeyOf,
  AGENT_FIELDS,
  agentOf,
  AUTOMATION_FIELDS,
  buildHubAuthPayload,
  CLIENT_FIELDS,
  CODEX_FIELDS,
  generateUUIDv4,
  hasAccountKey,
  normalizeLegacyCredentials
} from './credentials'
import { mergeCredentials, revertAuthorizedCredentials, withAccountSettings } from './mergeCredentials'
import { formatUnknownPlanLabel, KNOWN_PLANS, normalizePlanType } from './plans'
import { mergeLiveSubscription, mergeRemoteAccountSummary, summarize } from './summary'
import { callbackShape, DEFAULT_POLL_MS, formatCountdown, MIN_POLL_SECONDS, pollDelay } from '@subhub/plugin-ui'
import { UUID_V4 } from './settings'

describe('withAccountSettings, mergeCredentials & revertAuthorizedCredentials', () => {
  it('preserves client identity, pin_user_agent_version, installation_id, and automation overrides across re-auth and undo', () => {
    expect(AGENT_FIELDS).toEqual(['user_agent', 'originator'])
    expect(CLIENT_FIELDS).toEqual(['user_agent', 'originator', 'pin_user_agent_version', 'installation_id'])
    expect(AUTOMATION_FIELDS).toEqual(['auto_reset_mode', 'auto_reset_threshold_dir', 'auto_reset_days', 'auto_credits_mode'])
    expect(ACCOUNT_SETTINGS_FIELDS).toEqual([...CLIENT_FIELDS, ...AUTOMATION_FIELDS])

    const instId = generateUUIDv4()
    const overrides = {
      user_agent: 'Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)',
      originator: 'Codex Desktop',
      pin_user_agent_version: true,
      installation_id: instId,
      auto_reset_mode: 'on',
      auto_reset_threshold_dir: 'lte',
      auto_reset_days: 2.5,
      auto_credits_mode: 'off'
    }
    expect(withAccountSettings({ account_api_key: '******', email: 'old@x.com' }, overrides)).toEqual({
      account_api_key: '******',
      email: 'old@x.com',
      ...overrides
    })

    expect(
      mergeCredentials(
        { account_api_key: '******', legacy_junk: 'dropped', ...overrides },
        { account_api_key: 'cxh_ak_fresh', remote_account_id: 12, email: 'me@x.com', plan_type: 'pro', expires_at: 1800000000 }
      )
    ).toEqual({
      account_api_key: 'cxh_ak_fresh',
      remote_account_id: 12,
      email: 'me@x.com',
      plan_type: 'pro',
      expires_at: 1800000000,
      ...overrides
    })

    // Reverting after operator cleared overrides back to global/inherit does not revive stale overrides from original
    const original = { account_api_key: '******', email: 'old@x.com', ...overrides }
    expect(
      revertAuthorizedCredentials(original, {
        account_api_key: 'cxh_ak_fresh',
        user_agent: '',
        originator: '',
        pin_user_agent_version: false,
        installation_id: instId,
        auto_credits_mode: 'on'
      })
    ).toEqual({
      account_api_key: '******',
      email: 'old@x.com',
      user_agent: '',
      originator: '',
      pin_user_agent_version: false,
      installation_id: instId,
      auto_credits_mode: 'on'
    })
  })

  it('normalizes legacy hub_api_key alias into account_api_key cleanly', () => {
    expect(hasAccountKey({ account_api_key: 'cxh_ak_123' })).toBe(true)
    expect(hasAccountKey({ account_api_key: '******' })).toBe(true)
    expect(hasAccountKey({ hub_api_key: '******' })).toBe(true)
    expect(hasAccountKey({ hub_api_key: 'cxh_ak_legacy' })).toBe(true)
    expect(hasAccountKey({ account_api_key: '  ', hub_api_key: '  ' })).toBe(false)
    expect(hasAccountKey({})).toBe(false)
    expect(hasAccountKey(null)).toBe(false)

    expect(accountKeyOf({ hub_api_key: ' cxh_ak_legacy ' })).toBe('cxh_ak_legacy')
    expect(normalizeLegacyCredentials({ hub_api_key: '******', email: 'legacy@x.com' })).toEqual({
      account_api_key: '******',
      email: 'legacy@x.com'
    })
  })

  it('covers all credential fields including expires_at', () => {
    expect([...CODEX_FIELDS].sort()).toEqual([
      'account_api_key',
      'chatgpt_account_id',
      'email',
      'expires_at',
      'plan_type',
      'remote_account_id',
      'subscription_active_until',
      'subscription_verified_at'
    ])
  })
})

describe('agentOf, buildHubAuthPayload & generateUUIDv4', () => {
  it('omits empty values and masked secrets while forwarding client identity, pin flag, clear_client_identity, and target account', () => {
    const id = generateUUIDv4()
    expect(UUID_V4.test(id)).toBe(true)
    expect(generateUUIDv4()).not.toBe(id)

    expect(agentOf({ user_agent: 'ua', originator: 'orig', pin_user_agent_version: true, installation_id: id })).toEqual({
      user_agent: 'ua',
      originator: 'orig',
      pin_user_agent_version: true,
      installation_id: id
    })

    expect(
      buildHubAuthPayload({
        userAgent: 'Codex Desktop/0.180.0',
        originator: 'Codex Desktop',
        pinUserAgentVersion: true,
        installationId: id,
        accountId: 7,
        accountApiKey: '******'
      })
    ).toEqual({
      user_agent: 'Codex Desktop/0.180.0',
      originator: 'Codex Desktop',
      pin_user_agent_version: true,
      installation_id: id,
      account_id: 7
    })

    expect(
      buildHubAuthPayload({
        installationId: 'not-a-uuid',
        clearClientIdentity: true,
        accountId: 22,
        accountApiKey: 'cxh_ak_live'
      })
    ).toEqual({
      clear_client_identity: true,
      account_id: 22,
      account_api_key: 'cxh_ak_live'
    })
  })
})

describe('summarize & mergeLiveSubscription', () => {
  it('reads email, plan, expiresAt, remoteAccountId, chatgpt_account_id, subscription_active_until, and verifiedAt', () => {
    const base = summarize({
      email: ' a@b.c ',
      plan_type: 'plus',
      expires_at: 1800000000,
      remote_account_id: 42,
      chatgpt_account_id: 'acc',
      subscription_active_until: '2026-12-02T10:30:52Z',
      subscription_verified_at: 1700000000
    })
    expect(base).toEqual({
      email: 'a@b.c',
      plan: 'plus',
      expiresAt: 1800000000 * 1000,
      accountId: 'acc',
      remoteAccountId: 42,
      activeUntil: '2026-12-02T10:30:52Z',
      verifiedAt: 1700000000
    })

    // Upgrade in live cache overrides plan, active_until, verified_at, and expires_at
    expect(
      mergeLiveSubscription(base, {
        plan: 'pro',
        active_until: '2027-03-01T00:00:00Z',
        verified_at: 1800000500,
        expires_at: 1800086400
      })
    ).toEqual({
      ...base,
      plan: 'pro',
      activeUntil: '2027-03-01T00:00:00Z',
      verifiedAt: 1800000500,
      expiresAt: 1800086400 * 1000
    })

    // Downgrade to free with cleared/omitted active_until clears stale activeUntil
    expect(mergeLiveSubscription(base, { plan: 'free', verified_at: 1800000900 })).toEqual({
      ...base,
      plan: 'free',
      activeUntil: '',
      verifiedAt: 1800000900
    })
    expect(mergeLiveSubscription(base, { plan: 'free', active_until: '' })).toEqual({
      ...base,
      plan: 'free',
      activeUntil: ''
    })
  })

  it('merges live RemoteAccountView over minimal 0.9.4+ credentials and handles downgrade to free', () => {
    const minimal = summarize({ account_api_key: '******', remote_account_id: 24 })
    expect(
      mergeRemoteAccountSummary(minimal, {
        remote_account_id: 24,
        email: 'live@example.com',
        plan_type: 'pro',
        chatgpt_account_id: 'acc-live',
        expires_at: 1800001000,
        subscription_active_until: '2027-06-01T00:00:00Z',
        subscription_verified_at: 1800000900,
        user_agent: '',
        originator: '',
        pin_user_agent_version: false,
        auto_reset_mode: 'inherit',
        auto_reset_days: null,
        auto_credits_mode: 'inherit'
      })
    ).toEqual({
      email: 'live@example.com',
      plan: 'pro',
      expiresAt: 1800001000 * 1000,
      accountId: 'acc-live',
      remoteAccountId: 24,
      activeUntil: '2027-06-01T00:00:00Z',
      verifiedAt: 1800000900
    })

    const legacyPaid = summarize({
      account_api_key: '******',
      remote_account_id: 24,
      email: 'old@example.com',
      plan_type: 'plus',
      subscription_active_until: '2027-01-20T00:00:00Z'
    })
    expect(
      mergeRemoteAccountSummary(legacyPaid, {
        remote_account_id: 24,
        email: 'old@example.com',
        plan_type: 'free',
        user_agent: '',
        originator: '',
        pin_user_agent_version: false,
        auto_reset_mode: 'inherit',
        auto_reset_days: null,
        auto_credits_mode: 'inherit'
      })
    ).toMatchObject({
      plan: 'free',
      activeUntil: ''
    })
  })
})

describe('formatCountdown, callbackShape, pollDelay & plan helpers', () => {
  it('formats countdowns and classifies callbacks', () => {
    expect(formatCountdown(0)).toBe('0:00')
    expect(formatCountdown(65)).toBe('1:05')
    expect(formatCountdown(3725)).toBe('1:02:05')

    expect(callbackShape('')).toBe('empty')
    expect(callbackShape('http://127.0.0.1:1455/auth/callback?error=access_denied&state=s')).toBe('denied')
    expect(callbackShape('http://127.0.0.1:1455/auth/callback?state=s')).toBe('no_code')
    expect(callbackShape(' http://127.0.0.1:1455/auth/callback?code=abc&state=s ')).toBe('ok')
    expect(callbackShape('%zz=1')).toBe('invalid')
  })

  it('computes pollDelay and normalizes all official KnownPlan SKUs', () => {
    expect(pollDelay(5)).toBe(5000)
    expect(pollDelay(1)).toBe(MIN_POLL_SECONDS * 1000)
    expect(pollDelay(0)).toBe(DEFAULT_POLL_MS)

    expect(KNOWN_PLANS).toContain('prolite')
    expect(KNOWN_PLANS).toContain('promax')
    expect(normalizePlanType(' HC ')).toBe('enterprise')
    expect(normalizePlanType('Education')).toBe('edu')
    expect(formatUnknownPlanLabel('future_custom_tier')).toBe('Future Custom Tier')
  })
})

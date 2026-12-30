import { beforeEach, describe, expect, it, vi } from 'vitest'
import { apiRequest } from '@/kit'
import {
  DEFAULT_HUB_SETTINGS,
  exchangeOAuth,
  fetchAccounts,
  fetchHubSettings,
  fetchOverview,
  normalizeAccount,
  pollDeviceOAuth,
  revealAccountKey,
  rotateAccountKey,
  saveHubSettings,
  startDeviceOAuth,
  testAccount
} from './hub'

vi.mock('@/kit', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/kit')>()),
  apiRequest: vi.fn()
}))

const request = vi.mocked(apiRequest)
const serverSettings = {
  client_version: '1.0.45',
  configured_client_version: '',
  default_client_version: '1.0.46',
  client_identifier: 'grok-pager',
  configured_client_identifier: 'grok-pager',
  user_agent: 'effective',
  configured_user_agent: '',
  fallback_user_agent: 'grok-shell/1.0.46 (linux; x86_64)',
  default_base_url: 'https://api.x.ai/v1',
  session_pool_size: 0,
  session_ttl_minutes: 30,
  proactive_refresh_enabled: false,
  request_compression_enabled: false,
  require_proxy: true,
  web_sso_enabled: true
}

describe('api/hub', () => {
  beforeEach(() => request.mockReset())

  it('reads every account field and tells unknown amounts from zero', () => {
    const account = normalizeAccount({
      id: 5,
      auth_type: 'grok_sso',
      plan_type: 'SuperGrok Heavy',
      team_id: 'team-1',
      quota_used_percent: 0,
      quota_reset_at: 1_800_000_000,
      monthly_limit_cents: '5000',
      monthly_used_cents: null,
      active_sessions: 3,
      last_used_at: '2026-12-29T10:00:00Z'
    })
    expect(account).toMatchObject({
      id: 5,
      auth_type: 'grok_sso',
      plan_type: 'SuperGrok Heavy',
      team_id: 'team-1',
      quota_used_percent: 0,
      quota_reset_at: 1_800_000_000,
      monthly_limit_cents: 5000,
      monthly_used_cents: null,
      prepaid_balance_cents: null,
      active_sessions: 3,
      last_used_at: '2026-12-29T10:00:00Z',
      agent_id: ''
    })
    expect(normalizeAccount(null)).toMatchObject({ id: 0, status: '', quota_used_percent: null })
  })

  it('asks for one page of the filtered list', async () => {
    request.mockResolvedValue({ items: [{ id: 1 }], total: 41, page: 3, page_size: 20 })
    const page = await fetchAccounts({ page: 3, page_size: 20, search: 'a@b', status: '', plan_type: 'SuperGrok' }, true)
    expect(request).toHaveBeenCalledWith('/api/v1/accounts', {
      query: { page: 3, page_size: 20, search: 'a@b', status: '', plan_type: 'SuperGrok' },
      silent: true
    })
    expect([page.total, page.items[0].id]).toEqual([41, 1])
  })

  it('reads the overview counters', async () => {
    const counters = { total_accounts: 9, active: 5, active_sessions: 7, rate_limited: 2, auth_expired: 1, error: 1 }
    request.mockResolvedValue({ ...counters, extra: 1 })
    expect(await fetchOverview()).toEqual(counters)
  })

  it.each([
    [{ verification_uri_complete: 'c', verification_url: 'u', verification_uri: 'i' }, 'c'],
    [{ verification_url: 'u', verification_uri: 'i' }, 'u'],
    [{ verification_uri: 'i' }, 'i']
  ])('takes the most complete verification address of %j', async (answer, expected) => {
    request.mockResolvedValue({ session_id: 's', ...answer })
    expect((await startDeviceOAuth({ team: true })).verification_url).toBe(expected)
  })

  it.each([
    ['done', 'done'],
    ['complete', 'done'],
    ['pending', 'pending'],
    ['slow_down', 'pending'],
    ['expired', 'expired'],
    ['error', 'error']
  ])('reads the poll status %s as %s', async (raw, expected) => {
    request.mockResolvedValue({ status: raw, account: { id: 2 }, account_api_key: 'gkh_ak_x' })
    expect(await pollDeviceOAuth({ session_id: 's' })).toMatchObject({
      status: expected,
      account: { id: 2 },
      account_api_key: 'gkh_ak_x'
    })
  })

  it('returns the new account together with its key', async () => {
    request.mockResolvedValue({ account: { id: 8, email: 'a@b' }, account_api_key: 'gkh_ak_new' })
    const res = await exchangeOAuth({ session_id: 's', callback_url: 'u' })
    expect([res.account?.id, res.account_api_key]).toEqual([8, 'gkh_ak_new'])
  })

  it('reveals and rotates keys by POST', async () => {
    request.mockResolvedValue({ account_api_key: 'gkh_ak_full', key_prefix: 'gkh_ak_' })
    expect(await revealAccountKey(3)).toBe('gkh_ak_full')
    expect(await rotateAccountKey(3)).toBe('gkh_ak_full')
    expect(request.mock.calls.map(([path, options]) => [path, options?.method])).toEqual([
      ['/api/v1/accounts/3/reveal-key', 'POST'],
      ['/api/v1/accounts/3/rotate-key', 'POST']
    ])
  })

  it('takes a test for passed only when the Hub says so', async () => {
    request.mockResolvedValueOnce({})
    expect((await testAccount(1)).ok).toBe(false)
    request.mockResolvedValueOnce({ ok: true, status_code: 200, latency_ms: 0 })
    expect(await testAccount(1)).toMatchObject({ ok: true, status_code: 200, latency_ms: 0 })
  })

  it('edits the configured identity and shows the one in effect separately', async () => {
    request.mockResolvedValue(serverSettings)
    expect(await fetchHubSettings()).toEqual({
      settings: {
        client_version: '',
        client_identifier: 'grok-pager',
        user_agent: '',
        default_base_url: 'https://api.x.ai/v1',
        session_pool_size: 0,
        session_ttl_minutes: 30,
        proactive_refresh_enabled: false,
        request_compression_enabled: false,
        require_proxy: true,
        web_sso_enabled: true
      },
      fallback: {
        client_version: '1.0.46',
        client_identifier: 'grok-shell',
        user_agent: 'grok-shell/1.0.46 (linux; x86_64)'
      }
    })
  })

  it.each([null, {}, { session_pool_size: 4 }, { ...serverSettings, proactive_refresh_enabled: 'yes' }])(
    'refuses the settings answer %j instead of filling in defaults',
    async (answer) => {
      request.mockResolvedValue(answer)
      await expect(fetchHubSettings()).rejects.toThrow('unexpected settings response')
    }
  )

  it('saves exactly the settings and reads them again when the answer lacks them', async () => {
    request.mockResolvedValueOnce({}).mockResolvedValueOnce(serverSettings)
    const saved = await saveHubSettings({ ...DEFAULT_HUB_SETTINGS, user_agent: ' ua ' })
    expect(request.mock.calls[0]).toEqual([
      '/api/v1/settings',
      { method: 'PUT', body: { ...DEFAULT_HUB_SETTINGS, user_agent: 'ua' } }
    ])
    expect(request).toHaveBeenCalledTimes(2)
    expect(saved.settings.session_ttl_minutes).toBe(30)
  })
})

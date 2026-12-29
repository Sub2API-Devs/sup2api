import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ElMessage } from 'element-plus'
import { clearAuthSession, setAuthSession } from '@/api/client'
import type { GptAccount } from '@/api/types'
import { createHubStore } from './hub'

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' }
  })
}

const sampleRawAccount = {
  id: 42,
  name: 'us-pro-42',
  auth_type: 'codex_device',
  email: 'pro42@example.com',
  chatgpt_account_id: 'acct_42',
  plan_type: 'promax',
  status: 'active',
  telemetry_online: true,
  telemetry_sessions: 2,
  quota_5h_percent: 35,
  quota_7d_percent: 60,
  reset_credits_available: 2,
  account_api_key_prefix: 'cxh_ak_old12'
}

describe('stores/hub', () => {
  beforeEach(() => {
    localStorage.clear()
    setAuthSession('s2h_store_test_token', { id: 1, username: 'admin', role: 'admin' })
    vi.spyOn(ElMessage, 'error').mockImplementation(
      () => ({ close: () => {} }) as ReturnType<typeof ElMessage.error>
    )
  })

  afterEach(() => {
    clearAuthSession()
    localStorage.clear()
    vi.restoreAllMocks()
  })

  it('loads overview stats and normalized accounts page while managing loading flags', async () => {
    let resolveOverview: ((res: Response) => void) | undefined
    const overviewPromise = new Promise<Response>((resolve) => {
      resolveOverview = resolve
    })

    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = String(input)
      if (url.startsWith('/api/v1/overview')) {
        return overviewPromise
      }
      return Promise.resolve(
        jsonResponse({
          data: {
            items: [sampleRawAccount],
            total: 1,
            page: 1,
            page_size: 20
          }
        })
      )
    })

    const store = createHubStore()
    const loadTask = store.loadDashboard(false)
    expect(store.loading.value).toBe(true)
    expect(store.overviewLoading.value).toBe(true)

    resolveOverview?.(
      jsonResponse({
        data: {
          total_accounts: 5,
          active: 3,
          telemetry_online: 2,
          rate_limited: 1,
          auth_expired: 0,
          error: 1,
          disabled: 0
        }
      })
    )
    await loadTask

    expect(store.loading.value).toBe(false)
    expect(store.overviewLoading.value).toBe(false)
    expect(fetchSpy).toHaveBeenCalledTimes(2)
    expect(store.stats.value).toEqual({
      total_accounts: 5,
      active: 3,
      telemetry_online: 2,
      rate_limited: 1,
      auth_expired: 0,
      error: 1,
      disabled: 0
    })
    expect(store.total.value).toBe(1)
    expect(store.accounts.value).toHaveLength(1)
    expect(store.accounts.value[0]).toMatchObject({
      id: 42,
      name: 'us-pro-42',
      plan_type: 'promax',
      telemetry_online: true,
      telemetry_sessions: 2,
      account_api_key_prefix: 'cxh_ak_old12'
    })
  })

  it('tracks pagination and resets page to 1 when filter criteria or page size change', async () => {
    const requestedUrls: string[] = []
    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = String(input)
      requestedUrls.push(url)
      if (url.startsWith('/api/v1/overview')) {
        return Promise.resolve(jsonResponse({ data: { total_accounts: 30, active: 30 } }))
      }
      return Promise.resolve(
        jsonResponse({
          data: { items: [], total: 60, page: 3, page_size: 20 }
        })
      )
    })

    const store = createHubStore()
    await store.setPage(3)
    expect(store.filters.page).toBe(3)
    expect(requestedUrls).toContain('/api/v1/accounts?page=3&page_size=20')

    requestedUrls.length = 0
    store.filters.search = '  pro42@example.com  '
    store.filters.status = 'rate_limited'
    store.filters.plan_type = 'promax'
    await store.applyFilterChange()

    expect(store.filters.page).toBe(1)
    expect(requestedUrls).toContain(
      '/api/v1/accounts?page=1&page_size=20&search=pro42%40example.com&status=rate_limited&plan_type=promax'
    )

    requestedUrls.length = 0
    await store.setPage(2)
    await store.setPageSize(50)
    expect(store.filters.page).toBe(1)
    expect(store.filters.page_size).toBe(50)
    expect(requestedUrls.at(-1)).toContain('page=1&page_size=50')
  })

  it('handles per-account API key rotation, one-time key reveal, and dialog scrubbing', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
      const url = String(input)
      if (url === '/api/v1/accounts/42/rotate-key' && init?.method === 'POST') {
        return Promise.resolve(
          jsonResponse({
            data: {
              account_api_key: 'cxh_ak_rotated_9988776655443322',
              key_prefix: 'cxh_ak_rotat'
            }
          })
        )
      }
      if (url.startsWith('/api/v1/overview')) {
        return Promise.resolve(jsonResponse({ data: { total_accounts: 1, active: 1 } }))
      }
      return Promise.resolve(
        jsonResponse({
          data: {
            items: [{ ...sampleRawAccount, account_api_key_prefix: 'cxh_ak_rotat' }],
            total: 1,
            page: 1,
            page_size: 20
          }
        })
      )
    })

    const store = createHubStore()
    const targetAccount: GptAccount = {
      id: 42,
      name: 'us-pro-42',
      auth_type: 'codex_device',
      email: 'pro42@example.com',
      chatgpt_account_id: 'acct_42',
      plan_type: 'promax',
      subscription_active_until: null,
      subscription_verified_at: null,
      installation_id: 'inst_42',
      originator: '',
      user_agent: '',
      proxy_display: '',
      token_expires_at: null,
      status: 'active',
      status_reason: '',
      telemetry_online: true,
      telemetry_sessions: 1,
      quota_5h_percent: 20,
      quota_5h_reset_at: null,
      quota_7d_percent: 40,
      quota_7d_reset_at: null,
      reset_credits_available: 1,
      reset_credits_updated_at: null,
      credits_has_credits: false,
      credits_unlimited: false,
      credits_balance: '',
      auto_reset_mode: 'inherit',
      auto_reset_threshold_dir: '',
      auto_reset_days: null,
      auto_credits_mode: 'inherit',
      account_api_key: '',
      account_api_key_prefix: 'cxh_ak_old12',
      total_requests: 10,
      last_used_at: null,
      last_error: '',
      last_error_at: null,
      created_at: '',
      updated_at: ''
    }

    const rotateTask = store.rotateKey(targetAccount)
    expect(store.busyMap['rotate:42']).toBe(true)

    const issued = await rotateTask
    expect(issued).toBe('cxh_ak_rotated_9988776655443322')
    expect(store.busyMap['rotate:42']).toBe(false)
    expect(store.rotatedKeyDialog.visible).toBe(true)
    expect(store.rotatedKeyDialog.account?.id).toBe(42)
    expect(store.rotatedKeyDialog.apiKey).toBe('cxh_ak_rotated_9988776655443322')
    expect(store.accounts.value[0]?.account_api_key_prefix).toBe('cxh_ak_rotat')

    store.closeRotatedKeyDialog()
    expect(store.rotatedKeyDialog.visible).toBe(false)
    expect(store.rotatedKeyDialog.apiKey).toBe('')
    expect(store.rotatedKeyDialog.account).toBeNull()
  })

  it('marks rows as filtered only once the search or filter was applied', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(() =>
      Promise.resolve(jsonResponse({ data: { items: [], total: 0 } }))
    )
    const store = createHubStore()
    await store.loadDashboard(false)
    expect(store.filtered.value).toBe(false)

    store.filters.search = 'nobody'
    expect(store.filtered.value).toBe(false)
    await store.applyFilterChange()
    expect(store.filtered.value).toBe(true)
  })

  it('drops a slow response superseded by a newer query', async () => {
    let answerSlow!: (res: Response) => void
    const slow = new Promise<Response>((resolve) => (answerSlow = resolve))
    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const url = String(input)
      if (url.startsWith('/api/v1/overview')) return Promise.resolve(jsonResponse({ data: {} }))
      if (!url.includes('status=error')) return slow
      return Promise.resolve(jsonResponse({ data: { items: [], total: 0 } }))
    })
    const store = createHubStore()
    const autoRefresh = store.loadDashboard(true)
    store.filters.status = 'error'
    await store.applyFilterChange()
    answerSlow(jsonResponse({ data: { items: [sampleRawAccount], total: 1 } }))
    await autoRefresh

    expect(store.accounts.value).toEqual([])
    expect(store.total.value).toBe(0)
    expect(store.filtered.value).toBe(true)
    expect(store.loading.value).toBe(false)
  })

  it('falls back to the last page when the current one became empty', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation((input) => {
      const items = String(input).includes('page=1&') ? [sampleRawAccount] : []
      return Promise.resolve(jsonResponse({ data: { items, total: 20 } }))
    })
    const store = createHubStore()
    await store.setPage(3)
    expect(store.filters.page).toBe(1)
    expect(store.accounts.value).toHaveLength(1)
    expect(store.loading.value).toBe(false)
  })
})

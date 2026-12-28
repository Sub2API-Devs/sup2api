import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ElMessage } from 'element-plus'
import { setLocale } from '@/composables/usePreferences'
import {
  HubApiError,
  TOKEN_STORAGE_KEY,
  USER_STORAGE_KEY,
  apiRequest,
  clearAuthSession,
  describeError,
  getAuthToken,
  getStoredUser,
  setAuthSession,
  setUnauthorizedHandler,
  useCurrentUser
} from './client'
import { testAccountLiveness } from './hub'

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' }
  })
}

describe('api/client', () => {
  beforeEach(() => {
    localStorage.clear()
    clearAuthSession()
    setUnauthorizedHandler(() => {})
    vi.spyOn(ElMessage, 'error').mockImplementation(
      () => ({ close: () => {} }) as ReturnType<typeof ElMessage.error>
    )
  })

  afterEach(() => {
    clearAuthSession()
    localStorage.clear()
    vi.restoreAllMocks()
  })

  it('injects s2h_ Bearer Authorization header when authenticated and omits it after logout', async () => {
    const fetchSpy = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(jsonResponse({ data: { ok: true } }))
      .mockResolvedValueOnce(jsonResponse({ data: { ok: true } }))

    setAuthSession('s2h_live_session_token_abc123', {
      id: 1,
      username: 'root',
      role: 'admin'
    })
    expect(getAuthToken()).toBe('s2h_live_session_token_abc123')

    await apiRequest<{ ok: boolean }>('/api/v1/overview')
    const [firstUrl, firstInit] = fetchSpy.mock.calls[0]
    expect(firstUrl).toBe('/api/v1/overview')
    const firstHeaders = firstInit?.headers as Record<string, string>
    expect(firstHeaders.Authorization).toBe('Bearer s2h_live_session_token_abc123')
    expect(firstHeaders.Accept).toBe('application/json')

    clearAuthSession()
    await apiRequest<{ ok: boolean }>('/api/v1/overview')
    const [, secondInit] = fetchSpy.mock.calls[1]
    const secondHeaders = secondInit?.headers as Record<string, string>
    expect(secondHeaders.Authorization).toBeUndefined()
  })

  it('serializes non-empty query parameters and JSON request bodies', async () => {
    const fetchSpy = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(jsonResponse({ data: { id: 7 } }))

    const res = await apiRequest<{ id: number }>('/api/v1/accounts', {
      method: 'POST',
      query: { page: 2, status: 'active', search: '', skipped: undefined, nilVal: null },
      body: { name: 'us-pro-01' }
    })

    expect(res).toEqual({ id: 7 })
    const [url, init] = fetchSpy.mock.calls[0]
    expect(url).toBe('/api/v1/accounts?page=2&status=active')
    expect(init?.method).toBe('POST')
    expect((init?.headers as Record<string, string>)['Content-Type']).toBe('application/json')
    expect(init?.body).toBe(JSON.stringify({ name: 'us-pro-01' }))
  })

  it('unwraps { data } envelope on 2xx responses and supports plain JSON payloads', async () => {
    vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(
        jsonResponse({
          data: { total_accounts: 8, active: 6 }
        })
      )
      .mockResolvedValueOnce(jsonResponse({ data: [] }))
      .mockResolvedValueOnce(jsonResponse({ direct: 'value' }))

    const overview = await apiRequest<{ total_accounts: number; active: number }>('/api/v1/overview')
    expect(overview).toEqual({ total_accounts: 8, active: 6 })

    const list = await apiRequest<unknown[]>('/api/v1/api-keys')
    expect(list).toEqual([])

    const raw = await apiRequest<{ direct: string }>('/api/v1/plain')
    expect(raw).toEqual({ direct: 'value' })
  })

  it('extracts { error: { code, message } } into HubApiError on non-2xx responses', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      jsonResponse(
        {
          error: {
            code: 'invalid_proxy',
            message: '住宅代理地址格式不合法'
          }
        },
        400
      )
    )

    await expect(apiRequest('/api/v1/accounts/import', { method: 'POST', body: {} })).rejects.toMatchObject({
      name: 'HubApiError',
      code: 'invalid_proxy',
      message: '住宅代理地址格式不合法',
      status: 400
    })
    expect(ElMessage.error).toHaveBeenCalledWith('住宅代理地址格式不合法')
  })

  it('clears auth session, resets reactive currentUser, and triggers unauthorizedHandler on 401', async () => {
    const onUnauthorized = vi.fn()
    setUnauthorizedHandler(onUnauthorized)
    setAuthSession('s2h_expired_token_999', { id: 3, username: 'ops', role: 'admin' })

    const { currentUser } = useCurrentUser()
    expect(currentUser.value?.username).toBe('ops')

    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      jsonResponse({ error: { code: 'session_expired', message: '会话已过期，请重新登录' } }, 401)
    )

    let caught: unknown = null
    try {
      await apiRequest('/api/v1/accounts')
    } catch (err) {
      caught = err
    }

    expect(caught).toBeInstanceOf(HubApiError)
    expect((caught as HubApiError).status).toBe(401)
    expect((caught as HubApiError).code).toBe('session_expired')
    expect(getAuthToken()).toBe('')
    expect(localStorage.getItem(TOKEN_STORAGE_KEY)).toBeNull()
    expect(localStorage.getItem(USER_STORAGE_KEY)).toBeNull()
    expect(getStoredUser()).toBeNull()
    expect(currentUser.value).toBeNull()
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
  })

  it('does not clear existing session on 401 when skipAuthRedirect is true', async () => {
    const onUnauthorized = vi.fn()
    setUnauthorizedHandler(onUnauthorized)
    setAuthSession('s2h_keep_token', { id: 1, username: 'admin', role: 'admin' })

    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      jsonResponse({ error: { code: 'bad_credentials', message: '密码错误' } }, 401)
    )

    await expect(
      apiRequest('/api/v1/admin/login', { method: 'POST', skipAuthRedirect: true, silent: true })
    ).rejects.toMatchObject({
      code: 'bad_credentials',
      status: 401
    })

    expect(getAuthToken()).toBe('s2h_keep_token')
    expect(onUnauthorized).not.toHaveBeenCalled()
  })

  it('tracks reactive currentUser and isViewer across user role updates', () => {
    const { currentUser, isViewer } = useCurrentUser()
    expect(currentUser.value).toBeNull()
    expect(isViewer.value).toBe(false)

    setAuthSession('s2h_viewer_tok', { id: 9, username: 'auditor', role: 'Viewer' })
    expect(currentUser.value).toEqual({ id: 9, username: 'auditor', role: 'Viewer' })
    expect(isViewer.value).toBe(true)

    // Updating user profile with current token preserves token and updates reactive user
    setAuthSession(getAuthToken(), { id: 9, username: 'auditor-pro', role: 'admin' })
    expect(getAuthToken()).toBe('s2h_viewer_tok')
    expect(currentUser.value?.username).toBe('auditor-pro')
    expect(isViewer.value).toBe(false)
  })

  it('sends payload and normalizes full native model test fields in testAccountLiveness', async () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      jsonResponse({
        data: {
          ok: true,
          status: 'active',
          status_code: 200,
          transport: 'ws',
          model: 'gpt-6.3-astra',
          response_model: 'gpt-6.2-sol',
          latency_ms: 840,
          output_text: 'OK',
          input_tokens: 128,
          output_tokens: 6,
          reasoning_tokens: 0
        }
      })
    )

    const res = await testAccountLiveness(
      17,
      { model: 'gpt-6.3-astra', transport: 'ws', prompt: 'Reply with OK only.' },
      true
    )

    const [url, init] = fetchSpy.mock.calls[0]
    expect(url).toBe('/api/v1/accounts/17/test')
    expect(init?.method).toBe('POST')
    expect(JSON.parse(String(init?.body))).toEqual({
      model: 'gpt-6.3-astra',
      transport: 'ws',
      prompt: 'Reply with OK only.'
    })
    expect(res).toEqual({
      ok: true,
      status: 'active',
      status_code: 200,
      transport: 'ws',
      model: 'gpt-6.3-astra',
      response_model: 'gpt-6.2-sol',
      latency_ms: 840,
      output_text: 'OK',
      input_tokens: 128,
      output_tokens: 6,
      reasoning_tokens: 0,
      error_code: '',
      message: ''
    })
  })

  it('suppresses global ElMessage.error toast when testAccountLiveness is called with silent=true', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      jsonResponse(
        {
          error: {
            code: 'model_not_available',
            message: '该订阅套餐不支持所选模型'
          }
        },
        403
      )
    )

    await expect(
      testAccountLiveness(17, { model: 'gpt-6.3-astra', transport: 'http' }, true)
    ).rejects.toMatchObject({
      code: 'model_not_available',
      status: 403
    })
    expect(ElMessage.error).not.toHaveBeenCalled()
  })

  it('shows bilingual errors in the active locale and re-localizes them after a switch', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      jsonResponse({ error: { code: 'not_found', message: 'Account not found / 账号不存在' } }, 404)
    )
    const err = await apiRequest('/api/v1/accounts/9').catch((e: unknown) => e)
    expect(ElMessage.error).toHaveBeenCalledWith('账号不存在')
    expect((err as HubApiError).message).toBe('账号不存在')

    setLocale('en')
    expect(describeError(err, 'common.networkError')).toBe('Account not found')
    expect(describeError('unexpected', 'common.networkError')).toBe('Network connection error')
  })

  it('keeps the console session when an account token is rejected upstream', async () => {
    const onUnauthorized = vi.fn()
    setUnauthorizedHandler(onUnauthorized)
    setAuthSession('s2h_live', { id: 1, username: 'root', role: 'admin' })
    vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(
        jsonResponse({ error: { code: 'upstream_auth_rejected', message: 'token refused / 令牌被拒绝' } }, 401)
      )
      .mockResolvedValueOnce(
        jsonResponse({ error: { code: 'unauthorized', message: 'Invalid or expired session / 会话无效或已过期' } }, 401)
      )

    await expect(apiRequest('/api/v1/accounts/7/refresh-usage', { method: 'POST' })).rejects.toMatchObject({
      code: 'upstream_auth_rejected'
    })
    expect(ElMessage.error).toHaveBeenCalledWith('令牌被拒绝')
    expect(getAuthToken()).toBe('s2h_live')
    expect(onUnauthorized).not.toHaveBeenCalled()

    await expect(apiRequest('/api/v1/accounts')).rejects.toMatchObject({ code: 'unauthorized' })
    expect(getAuthToken()).toBe('')
    expect(onUnauthorized).toHaveBeenCalledTimes(1)
  })
})

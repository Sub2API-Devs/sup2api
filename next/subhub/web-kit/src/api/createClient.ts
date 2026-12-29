import { computed, readonly, ref, type ComputedRef, type DeepReadonly, type Ref } from 'vue'
import { ElMessage } from 'element-plus'
import type { MessageKey, Preferences } from '../composables/createPreferences'
import type { BaseMessages } from '../i18n/messages'
import type { AdminUser } from './types'

/** 401 code for an account whose upstream token was rejected; the console session is fine. */
const UPSTREAM_AUTH_REJECTED = 'upstream_auth_rejected'

export class HubApiError extends Error {
  readonly code: string
  readonly status: number

  /** Re-evaluates the message in the active locale, for errors that stay on screen. */
  readonly localize: () => string

  constructor(code: string, message: string | (() => string), status: number) {
    const localize = typeof message === 'function' ? message : () => message
    super(localize())
    this.name = 'HubApiError'
    this.code = code
    this.status = status
    this.localize = localize
  }
}

export interface RequestOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'
  query?: Record<string, string | number | boolean | undefined | null>
  body?: unknown
  silent?: boolean
  skipAuthRedirect?: boolean
}

function buildUrl(path: string, query?: RequestOptions['query']): string {
  if (!query) return path
  const params = new URLSearchParams()
  for (const [k, v] of Object.entries(query)) {
    if (v !== undefined && v !== null && v !== '') {
      params.set(k, String(v))
    }
  }
  const qs = params.toString()
  return qs ? `${path}?${qs}` : path
}

export interface ClientOptions<S> {
  tokenStorageKey: string
  userStorageKey: string
  preferences: Pick<Preferences<S>, 't' | 'translate' | 'localizeBilingualMessage'>
}

export interface HubClient<S = BaseMessages> {
  apiRequest: <T>(path: string, options?: RequestOptions) => Promise<T>
  /** Describes a caught error in the active locale; call it from a computed or template. */
  describeError: (err: unknown, fallbackKey: MessageKey<S>) => string
  /** Replaces the full page load of /login after the session was lost. */
  setUnauthorizedHandler: (fn: () => void) => void
  getAuthToken: () => string
  getStoredUser: () => AdminUser | null
  /** Stores a session. An omitted user is left as it is, null forgets it. */
  setAuthSession: (token: string, user?: AdminUser | null) => void
  clearAuthSession: () => void
  useCurrentUser: () => { currentUser: DeepReadonly<Ref<AdminUser | null>>; isViewer: ComputedRef<boolean> }
}

/** Creates the API client and session state of one console. Create it once, at module level. */
export function createClient<S = BaseMessages>(options: ClientOptions<S>): HubClient<S> {
  const { tokenStorageKey, userStorageKey } = options
  const { t, translate, localizeBilingualMessage } = options.preferences

  function describeError(err: unknown, fallbackKey: MessageKey<S>): string {
    if (err instanceof HubApiError) return err.localize()
    return (err instanceof Error && err.message) || t(fallbackKey)
  }

  let unauthorizedHandler: (() => void) | null = null

  function setUnauthorizedHandler(fn: () => void): void {
    unauthorizedHandler = fn
  }

  function getAuthToken(): string {
    try {
      return localStorage.getItem(tokenStorageKey)?.trim() ?? ''
    } catch {
      return ''
    }
  }

  function getStoredUser(): AdminUser | null {
    try {
      const raw = localStorage.getItem(userStorageKey)
      if (!raw) return null
      const parsed = JSON.parse(raw) as Partial<AdminUser>
      if (typeof parsed?.username === 'string' && parsed.username) {
        return {
          id: Number(parsed.id) || 0,
          username: parsed.username,
          role: typeof parsed.role === 'string' ? parsed.role : 'admin'
        }
      }
      return null
    } catch {
      return null
    }
  }

  const currentUserState = ref<AdminUser | null>(getStoredUser())

  const isViewer = computed(
    () => (currentUserState.value?.role ?? '').trim().toLowerCase() === 'viewer'
  )

  function useCurrentUser() {
    return {
      currentUser: readonly(currentUserState),
      isViewer
    }
  }

  function setAuthSession(token: string, user?: AdminUser | null): void {
    if (user !== undefined) {
      currentUserState.value = user ?? null
    }
    try {
      if (token) {
        localStorage.setItem(tokenStorageKey, token)
      }
      if (user) {
        localStorage.setItem(userStorageKey, JSON.stringify(user))
      } else if (user === null) {
        localStorage.removeItem(userStorageKey)
      }
    } catch {
      // Ignore storage quota / private mode failures
    }
  }

  function clearAuthSession(): void {
    currentUserState.value = null
    try {
      localStorage.removeItem(tokenStorageKey)
      localStorage.removeItem(userStorageKey)
    } catch {
      // Ignore storage failures
    }
  }

  function buildApiError(payload: unknown, status: number): HubApiError {
    const rec = (payload && typeof payload === 'object' ? payload : {}) as Record<string, unknown>
    const source = (rec.error && typeof rec.error === 'object' ? rec.error : rec) as Record<string, unknown>
    const code = typeof source.code === 'string' ? source.code : `http_${status}`
    const raw = typeof source.message === 'string' ? source.message.trim() : ''
    if (raw) return new HubApiError(code, () => localizeBilingualMessage(raw), status)
    const fallback = () =>
      status === 401 ? translate('common.sessionExpired') : translate('common.requestFailedHttp', { status })
    return new HubApiError(code, fallback, status)
  }

  function redirectToLogin(): void {
    if (unauthorizedHandler) {
      unauthorizedHandler()
    } else if (window.location.pathname !== '/login') {
      window.location.assign('/login')
    }
  }

  async function apiRequest<T>(path: string, options: RequestOptions = {}): Promise<T> {
    const { method = 'GET', query, body, silent = false, skipAuthRedirect = false } = options
    const headers: Record<string, string> = {
      Accept: 'application/json'
    }
    const token = getAuthToken()
    if (token) {
      headers.Authorization = `Bearer ${token}`
    }
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json'
    }

    let res: Response
    try {
      res = await fetch(buildUrl(path, query), {
        method,
        headers,
        body: body !== undefined ? JSON.stringify(body) : undefined
      })
    } catch (err) {
      const detail = err instanceof Error ? err.message : ''
      const networkError = new HubApiError(
        'network_error',
        () => (detail ? translate('common.networkErrorWithDetail', { detail }) : translate('common.networkError')),
        0
      )
      if (!silent) ElMessage.error(networkError.message)
      throw networkError
    }

    const text = await res.text()
    let parsed: unknown = null
    if (text.trim()) {
      try {
        parsed = JSON.parse(text)
      } catch {
        parsed = null
      }
    }

    if (!res.ok) {
      const apiError = buildApiError(parsed, res.status)
      if (!silent) ElMessage.error(apiError.message)
      const sessionLost =
        (res.status === 401 && apiError.code !== UPSTREAM_AUTH_REJECTED) ||
        (res.status === 403 && apiError.code === 'user_disabled')
      if (sessionLost && !skipAuthRedirect) {
        clearAuthSession()
        redirectToLogin()
      }
      throw apiError
    }

    if (parsed && typeof parsed === 'object' && 'data' in (parsed as Record<string, unknown>)) {
      return (parsed as { data: T }).data
    }
    return (parsed ?? ({} as unknown)) as T
  }

  return {
    apiRequest,
    describeError,
    setUnauthorizedHandler,
    getAuthToken,
    getStoredUser,
    setAuthSession,
    clearAuthSession,
    useCurrentUser
  }
}

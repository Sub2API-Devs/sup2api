import { computed, readonly, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { localizeBilingualMessage, t, type MessageKey } from '@/composables/usePreferences'
import type { AdminUser } from './types'

export const TOKEN_STORAGE_KEY = 'codex_hub_token'
export const USER_STORAGE_KEY = 'codex_hub_user'

/** 401 code for a GPT account whose upstream token was rejected; the console session is fine. */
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

/** Describes a caught error in the active locale; call it from a computed or template. */
export function describeError(err: unknown, fallbackKey: MessageKey): string {
  if (err instanceof HubApiError) return err.localize()
  return (err instanceof Error && err.message) || t(fallbackKey)
}

let unauthorizedHandler: (() => void) | null = null

export function setUnauthorizedHandler(fn: () => void): void {
  unauthorizedHandler = fn
}

export function getAuthToken(): string {
  try {
    return localStorage.getItem(TOKEN_STORAGE_KEY)?.trim() ?? ''
  } catch {
    return ''
  }
}

export function getStoredUser(): AdminUser | null {
  try {
    const raw = localStorage.getItem(USER_STORAGE_KEY)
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

export const isViewerRole = computed(
  () => (currentUserState.value?.role ?? '').trim().toLowerCase() === 'viewer'
)

export function useCurrentUser() {
  return {
    currentUser: readonly(currentUserState),
    isViewer: isViewerRole
  }
}

export function setAuthSession(token: string, user?: AdminUser | null): void {
  if (user !== undefined) {
    currentUserState.value = user ?? null
  }
  try {
    if (token) {
      localStorage.setItem(TOKEN_STORAGE_KEY, token)
    }
    if (user) {
      localStorage.setItem(USER_STORAGE_KEY, JSON.stringify(user))
    } else if (user === null) {
      localStorage.removeItem(USER_STORAGE_KEY)
    }
  } catch {
    // Ignore storage quota / private mode failures
  }
}

export function clearAuthSession(): void {
  currentUserState.value = null
  try {
    localStorage.removeItem(TOKEN_STORAGE_KEY)
    localStorage.removeItem(USER_STORAGE_KEY)
  } catch {
    // Ignore storage failures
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

function buildApiError(payload: unknown, status: number): HubApiError {
  const rec = (payload && typeof payload === 'object' ? payload : {}) as Record<string, unknown>
  const source = (rec.error && typeof rec.error === 'object' ? rec.error : rec) as Record<string, unknown>
  const code = typeof source.code === 'string' ? source.code : `http_${status}`
  const raw = typeof source.message === 'string' ? source.message.trim() : ''
  if (raw) return new HubApiError(code, () => localizeBilingualMessage(raw), status)
  const fallback = () =>
    status === 401 ? t('common.sessionExpired') : t('common.requestFailedHttp', { status })
  return new HubApiError(code, fallback, status)
}

function redirectToLogin(): void {
  if (unauthorizedHandler) {
    unauthorizedHandler()
  } else if (window.location.pathname !== '/login') {
    window.location.assign('/login')
  }
}

export async function apiRequest<T>(path: string, options: RequestOptions = {}): Promise<T> {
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
      () => (detail ? t('common.networkErrorWithDetail', { detail }) : t('common.networkError')),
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

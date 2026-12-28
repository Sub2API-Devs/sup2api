import { computed, readonly, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { localizeBilingualMessage, t } from '@/composables/usePreferences'
import type { AdminUser } from './types'

export const TOKEN_STORAGE_KEY = 'codex_hub_token'
export const USER_STORAGE_KEY = 'codex_hub_user'

export class HubApiError extends Error {
  readonly code: string
  readonly status: number

  constructor(code: string, message: string, status: number) {
    super(message)
    this.name = 'HubApiError'
    this.code = code
    this.status = status
  }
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

function extractError(payload: unknown, status: number): { code: string; message: string } {
  if (payload && typeof payload === 'object') {
    const rec = payload as Record<string, unknown>
    if (rec.error && typeof rec.error === 'object') {
      const errObj = rec.error as Record<string, unknown>
      const code = typeof errObj.code === 'string' ? errObj.code : `http_${status}`
      const msg =
        typeof errObj.message === 'string' && errObj.message.trim()
          ? localizeBilingualMessage(errObj.message.trim())
          : t('common.requestFailedHttp', { status })
      return { code, message: msg }
    }
    if (typeof rec.message === 'string' && rec.message.trim()) {
      const code = typeof rec.code === 'string' ? rec.code : `http_${status}`
      return { code, message: localizeBilingualMessage(rec.message.trim()) }
    }
  }
  return {
    code: `http_${status}`,
    message:
      status === 401
        ? t('common.sessionExpired')
        : t('common.requestFailedHttp', { status })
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
    const msg =
      err instanceof Error && err.message
        ? t('common.networkErrorWithDetail', { detail: err.message })
        : t('common.networkError')
    if (!silent) ElMessage.error(msg)
    throw new HubApiError('network_error', msg, 0)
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
    const { code, message } = extractError(parsed, res.status)
    if ((res.status === 401 || (res.status === 403 && code === 'user_disabled')) && !skipAuthRedirect) {
      clearAuthSession()
      if (!silent) ElMessage.error(message)
      if (unauthorizedHandler) {
        unauthorizedHandler()
      } else if (window.location.pathname !== '/login') {
        window.location.assign('/login')
      }
      throw new HubApiError(code, message, res.status)
    }
    if (!silent) ElMessage.error(message)
    throw new HubApiError(code, message, res.status)
  }

  if (parsed && typeof parsed === 'object' && 'data' in (parsed as Record<string, unknown>)) {
    return (parsed as { data: T }).data
  }
  return (parsed ?? ({} as unknown)) as T
}

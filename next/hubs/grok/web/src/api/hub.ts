import { apiRequest } from '@/kit'
import { BUILT_IN_IDENTITY, DEFAULT_BASE_URL } from '@/utils/identity'
import type {
  AccountsPage,
  AccountsQuery,
  AuthCompleteResult,
  ClientIdentity,
  DevicePollPayload,
  DevicePollResponse,
  DeviceStartPayload,
  DeviceStartResponse,
  GrokAccount,
  HubSettings,
  ImportAccountPayload,
  LoadedHubSettings,
  OAuthExchangePayload,
  OAuthStartPayload,
  OAuthStartResponse,
  OverviewStats,
  SsoConvertPayload,
  TestAccountPayload,
  TestAccountResult,
  Timestamp,
  UpdateAccountPayload
} from './types'

type Raw = Record<string, unknown>

const asRecord = (v: unknown): Raw => (v && typeof v === 'object' ? (v as Raw) : {})
const str = (v: unknown, fallback = ''): string => (typeof v === 'string' ? v : fallback)
const nullableNum = (v: unknown): number | null => {
  if (typeof v !== 'number' && (typeof v !== 'string' || !v.trim())) return null
  const n = Number(v)
  return Number.isFinite(n) ? n : null
}
const num = (v: unknown, fallback = 0): number => nullableNum(v) ?? fallback
const optionalNum = (v: unknown): number | undefined => nullableNum(v) ?? undefined
const timestamp = (v: unknown): Timestamp => {
  if (typeof v === 'string' && v.trim()) return v.trim()
  return typeof v === 'number' && Number.isFinite(v) && v > 0 ? v : null
}

export function normalizeAccount(raw: unknown): GrokAccount {
  const r = asRecord(raw)
  return {
    id: num(r.id),
    name: str(r.name),
    auth_type: str(r.auth_type),
    email: str(r.email),
    user_id: str(r.user_id),
    team_id: str(r.team_id),
    plan_type: str(r.plan_type),
    agent_id: str(r.agent_id),
    base_url: str(r.base_url),
    client_version: str(r.client_version),
    client_identifier: str(r.client_identifier),
    user_agent: str(r.user_agent),
    proxy_display: str(r.proxy_display),
    token_expires_at: timestamp(r.token_expires_at),
    status: str(r.status),
    status_reason: str(r.status_reason),
    active_sessions: num(r.active_sessions),
    quota_window_key: str(r.quota_window_key),
    quota_used_percent: nullableNum(r.quota_used_percent),
    quota_reset_at: timestamp(r.quota_reset_at),
    monthly_limit_cents: nullableNum(r.monthly_limit_cents),
    monthly_used_cents: nullableNum(r.monthly_used_cents),
    prepaid_balance_cents: nullableNum(r.prepaid_balance_cents),
    period_start: timestamp(r.period_start),
    period_end: timestamp(r.period_end),
    account_api_key: str(r.account_api_key),
    account_api_key_prefix: str(r.account_api_key_prefix),
    total_requests: num(r.total_requests),
    last_used_at: timestamp(r.last_used_at),
    last_error: str(r.last_error),
    last_error_at: timestamp(r.last_error_at),
    created_at: timestamp(r.created_at),
    updated_at: timestamp(r.updated_at)
  }
}

export async function fetchOverview(silent = false): Promise<OverviewStats> {
  const r = asRecord(await apiRequest<unknown>('/api/v1/overview', { silent }))
  return {
    total_accounts: num(r.total_accounts),
    active: num(r.active),
    active_sessions: num(r.active_sessions),
    rate_limited: num(r.rate_limited),
    auth_expired: num(r.auth_expired),
    error: num(r.error)
  }
}

const filterValue = (v?: string): string | undefined => (v && v !== 'all' ? v : undefined)

export async function fetchAccounts(params: AccountsQuery, silent = false): Promise<AccountsPage> {
  const r = asRecord(
    await apiRequest<unknown>('/api/v1/accounts', {
      query: {
        page: params.page,
        page_size: params.page_size,
        search: params.search?.trim() || undefined,
        status: filterValue(params.status),
        plan_type: filterValue(params.plan_type)
      },
      silent
    })
  )
  const items = (Array.isArray(r.items) ? r.items : []).map(normalizeAccount)
  return {
    items,
    total: num(r.total, items.length),
    page: num(r.page, params.page),
    page_size: num(r.page_size, params.page_size)
  }
}

function normalizeAuthResult(raw: unknown): AuthCompleteResult {
  const r = asRecord(raw)
  const account = r.account ? normalizeAccount(r.account) : null
  return { account, account_api_key: str(r.account_api_key) || (account?.account_api_key ?? '') }
}

const post = (path: string, body?: unknown, silent = false): Promise<unknown> =>
  apiRequest<unknown>(path, { method: 'POST', body, silent })

export async function startOAuth(payload: OAuthStartPayload): Promise<OAuthStartResponse> {
  const r = asRecord(await post('/api/v1/oauth/grok/start', payload))
  return {
    session_id: str(r.session_id),
    authorize_url: str(r.authorize_url),
    redirect_uri: str(r.redirect_uri)
  }
}

export async function exchangeOAuth(payload: OAuthExchangePayload): Promise<AuthCompleteResult> {
  return normalizeAuthResult(await post('/api/v1/oauth/grok/exchange', payload))
}

export async function startDeviceOAuth(payload: DeviceStartPayload): Promise<DeviceStartResponse> {
  const r = asRecord(await post('/api/v1/oauth/device/start', payload))
  return {
    session_id: str(r.session_id),
    // The complete address already carries the code, so the browser asks only for a confirmation.
    verification_url: str(r.verification_uri_complete) || str(r.verification_url) || str(r.verification_uri),
    user_code: str(r.user_code),
    interval: num(r.interval),
    expires_in: num(r.expires_in)
  }
}

const POLL_STATUS: Record<string, DevicePollResponse['status']> = {
  done: 'done',
  complete: 'done',
  expired: 'expired',
  error: 'error'
}

export async function pollDeviceOAuth(payload: DevicePollPayload): Promise<DevicePollResponse> {
  const raw = await post('/api/v1/oauth/device/poll', payload, true)
  const r = asRecord(raw)
  return {
    ...normalizeAuthResult(raw),
    status: POLL_STATUS[str(r.status)] ?? 'pending',
    interval: optionalNum(r.interval),
    message: str(r.message)
  }
}

export async function convertSso(payload: SsoConvertPayload): Promise<AuthCompleteResult> {
  return normalizeAuthResult(await post('/api/v1/oauth/sso/convert', payload))
}

export async function importAccountTokens(payload: ImportAccountPayload): Promise<AuthCompleteResult> {
  // Without a type the Hub files the account under browser authorization.
  return normalizeAuthResult(await post('/api/v1/accounts/import', { ...payload, auth_type: 'import' }))
}

export async function updateAccount(id: number, payload: UpdateAccountPayload): Promise<void> {
  await apiRequest(`/api/v1/accounts/${id}`, { method: 'PATCH', body: payload })
}

export async function deleteAccount(id: number): Promise<void> {
  await apiRequest(`/api/v1/accounts/${id}`, { method: 'DELETE' })
}

export async function revealAccountKey(id: number): Promise<string> {
  return str(asRecord(await post(`/api/v1/accounts/${id}/reveal-key`)).account_api_key)
}

export async function rotateAccountKey(id: number): Promise<string> {
  return str(asRecord(await post(`/api/v1/accounts/${id}/rotate-key`)).account_api_key)
}

export async function refreshAccountUsage(id: number, silent = false): Promise<void> {
  await post(`/api/v1/accounts/${id}/refresh-usage`, undefined, silent)
}

export async function testAccount(
  id: number,
  payload: TestAccountPayload = {},
  silent = false
): Promise<TestAccountResult> {
  const r = asRecord(await post(`/api/v1/accounts/${id}/test`, payload, silent))
  return {
    // Only an explicit success counts: an unexpected answer must not show an account as working.
    ok: r.ok === true,
    status_code: optionalNum(r.status_code),
    latency_ms: optionalNum(r.latency_ms),
    model: str(r.model),
    response_model: str(r.response_model),
    protocol: str(r.protocol),
    output_text: str(r.output_text),
    input_tokens: optionalNum(r.input_tokens),
    output_tokens: optionalNum(r.output_tokens),
    error_code: str(r.error_code),
    message: str(r.message)
  }
}

export const DEFAULT_HUB_SETTINGS: Readonly<HubSettings> = {
  client_version: '',
  client_identifier: '',
  user_agent: '',
  default_base_url: DEFAULT_BASE_URL,
  session_pool_size: 4,
  session_ttl_minutes: 240,
  proactive_refresh_enabled: true,
  request_compression_enabled: true
}

/**
 * GET returns the identity in effect in the plain fields and the saved one in `configured_*`.
 * Editing the saved value keeps an untouched identity following the built-in default.
 */
function readConfigured(r: Raw, key: keyof ClientIdentity): string {
  return str(r[`configured_${key}`] ?? r[key])
}

type RawSettings = Raw &
  Pick<HubSettings, 'session_pool_size' | 'session_ttl_minutes' | 'proactive_refresh_enabled' | 'request_compression_enabled'>

const isSettings = (r: Raw): r is RawSettings =>
  typeof r.session_pool_size === 'number' &&
  typeof r.session_ttl_minutes === 'number' &&
  typeof r.proactive_refresh_enabled === 'boolean' &&
  typeof r.request_compression_enabled === 'boolean'

export function normalizeHubSettings(raw: unknown): LoadedHubSettings {
  const r = asRecord(raw)
  // Defaults must never stand in for a malformed answer: saving replaces every setting.
  if (!isSettings(r)) throw new Error('unexpected settings response')
  return {
    settings: {
      client_version: readConfigured(r, 'client_version'),
      client_identifier: readConfigured(r, 'client_identifier'),
      user_agent: readConfigured(r, 'user_agent'),
      default_base_url: str(r.default_base_url) || DEFAULT_BASE_URL,
      session_pool_size: r.session_pool_size,
      session_ttl_minutes: r.session_ttl_minutes,
      proactive_refresh_enabled: r.proactive_refresh_enabled,
      request_compression_enabled: r.request_compression_enabled
    },
    fallback: {
      client_version: str(r.default_client_version) || BUILT_IN_IDENTITY.client_version,
      client_identifier: str(r.default_client_identifier) || BUILT_IN_IDENTITY.client_identifier,
      user_agent: str(r.fallback_user_agent) || str(r.default_user_agent) || BUILT_IN_IDENTITY.user_agent
    }
  }
}

export async function fetchHubSettings(): Promise<LoadedHubSettings> {
  return normalizeHubSettings(await apiRequest<unknown>('/api/v1/settings'))
}

/** Saves every setting and returns what the Hub keeps: its answer, or a fresh read when it answers without them. */
export async function saveHubSettings(settings: HubSettings): Promise<LoadedHubSettings> {
  const body: HubSettings = {
    client_version: settings.client_version.trim(),
    client_identifier: settings.client_identifier.trim(),
    user_agent: settings.user_agent.trim(),
    default_base_url: settings.default_base_url.trim(),
    session_pool_size: settings.session_pool_size,
    session_ttl_minutes: settings.session_ttl_minutes,
    proactive_refresh_enabled: settings.proactive_refresh_enabled,
    request_compression_enabled: settings.request_compression_enabled
  }
  const saved = await apiRequest<unknown>('/api/v1/settings', { method: 'PUT', body })
  return isSettings(asRecord(saved)) ? normalizeHubSettings(saved) : fetchHubSettings()
}

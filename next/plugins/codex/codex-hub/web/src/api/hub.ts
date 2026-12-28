import { apiRequest } from './client'
import type {
  AccountsPage,
  AccountsQuery,
  AdminUser,
  AuthCommonFields,
  AuthCompleteResult,
  AutoMode,
  ConsumeResetResult,
  CreateApiKeyResult,
  DevicePollPayload,
  DevicePollResponse,
  DeviceStartResponse,
  GptAccount,
  HubSettings,
  ImportAccountPayload,
  LoginResponse,
  ManagementApiKey,
  OAuthExchangePayload,
  OAuthStartResponse,
  OverviewStats,
  RotateKeyResult,
  TestAccountPayload,
  TestAccountResult,
  ThresholdDir,
  UpdateAccountPayload
} from './types'

const str = (v: unknown, fallback = ''): string => (typeof v === 'string' ? v : fallback)
const num = (v: unknown, fallback = 0): number =>
  typeof v === 'number' && Number.isFinite(v) ? v : Number.isFinite(Number(v)) && v !== null && v !== '' ? Number(v) : fallback
const nullableNum = (v: unknown): number | null => {
  if (v === null || v === undefined || v === '') return null
  const n = Number(v)
  return Number.isFinite(n) ? n : null
}
const nullableTime = (v: unknown): string | number | null => {
  if (typeof v === 'string' && v.trim()) return v.trim()
  if (typeof v === 'number' && Number.isFinite(v) && v > 0) return v
  return null
}

function normalizeAutoMode(v: unknown): AutoMode {
  return v === 'on' || v === 'off' ? v : 'inherit'
}

function normalizeDir(v: unknown): ThresholdDir | '' {
  return v === 'gte' || v === 'lte' ? v : ''
}

export function normalizeAccount(raw: unknown): GptAccount {
  const r = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  const fullKey = str(r.account_api_key || r.api_key)
  const prefix = str(r.account_api_key_prefix || r.key_prefix)
  const sessions = num(r.telemetry_sessions ?? r.active_sessions ?? r.session_count, 0)
  const telemetryOnline =
    typeof r.telemetry_online === 'boolean' ? r.telemetry_online : Boolean(r.resident_online) || sessions > 0

  return {
    id: num(r.id),
    name: str(r.name),
    auth_type: str(r.auth_type, 'oauth'),
    email: str(r.email),
    chatgpt_account_id: str(r.chatgpt_account_id),
    plan_type: str(r.plan_type),
    subscription_active_until: typeof r.subscription_active_until === 'string' ? r.subscription_active_until : null,
    subscription_verified_at: nullableTime(r.subscription_verified_at),
    installation_id: str(r.installation_id),
    originator: str(r.originator),
    user_agent: str(r.user_agent),
    proxy_display: str(r.proxy_display),
    token_expires_at: nullableTime(r.token_expires_at),
    status: str(r.status, 'active'),
    status_reason: str(r.status_reason),
    telemetry_online: telemetryOnline,
    telemetry_sessions: sessions,
    quota_5h_percent: nullableNum(r.quota_5h_percent),
    quota_5h_reset_at: nullableTime(r.quota_5h_reset_at),
    quota_7d_percent: nullableNum(r.quota_7d_percent),
    quota_7d_reset_at: nullableTime(r.quota_7d_reset_at),
    reset_credits_available: num(r.reset_credits_available, 0),
    reset_credits_updated_at: nullableTime(r.reset_credits_updated_at),
    credits_has_credits: Boolean(r.credits_has_credits),
    credits_unlimited: Boolean(r.credits_unlimited),
    credits_balance: str(r.credits_balance),
    auto_reset_mode: normalizeAutoMode(r.auto_reset_mode),
    auto_reset_threshold_dir: normalizeDir(r.auto_reset_threshold_dir),
    auto_reset_days: nullableNum(r.auto_reset_days),
    auto_credits_mode: normalizeAutoMode(r.auto_credits_mode),
    account_api_key: fullKey,
    account_api_key_prefix: prefix,
    total_requests: num(r.total_requests, 0),
    last_used_at: typeof r.last_used_at === 'string' ? r.last_used_at : null,
    last_error: str(r.last_error),
    last_error_at: typeof r.last_error_at === 'string' ? r.last_error_at : null,
    created_at: str(r.created_at),
    updated_at: str(r.updated_at)
  }
}

export async function adminLogin(username: string, password: string): Promise<LoginResponse> {
  return apiRequest<LoginResponse>('/api/v1/admin/login', {
    method: 'POST',
    body: { username, password },
    skipAuthRedirect: true
  })
}

export async function adminLogout(): Promise<void> {
  await apiRequest('/api/v1/admin/logout', { method: 'POST', silent: true, skipAuthRedirect: true })
}

export async function fetchAdminMe(): Promise<AdminUser> {
  const raw = await apiRequest< Record<string, unknown> >('/api/v1/admin/me', { silent: true })
  const u = (raw?.user && typeof raw.user === 'object' ? raw.user : raw) as Record<string, unknown>
  return {
    id: num(u?.id),
    username: str(u?.username, 'admin'),
    role: str(u?.role, 'admin')
  }
}

export async function fetchOverview(silent = false): Promise<OverviewStats> {
  const r = await apiRequest<Record<string, unknown>>('/api/v1/overview', { silent })
  return {
    total_accounts: num(r?.total_accounts ?? r?.total),
    active: num(r?.active ?? r?.active_accounts),
    telemetry_online: num(r?.telemetry_online ?? r?.telemetry_online_accounts ?? r?.resident_online),
    rate_limited: num(r?.rate_limited ?? r?.rate_limited_accounts),
    auth_expired: num(r?.auth_expired ?? r?.auth_expired_accounts),
    error: num(r?.error ?? r?.error_accounts),
    disabled: num(r?.disabled ?? r?.disabled_accounts)
  }
}

export async function fetchAccounts(params: AccountsQuery, silent = false): Promise<AccountsPage> {
  const raw = await apiRequest<unknown>('/api/v1/accounts', {
    query: {
      page: params.page,
      page_size: params.page_size,
      search: params.search?.trim() || undefined,
      status: params.status && params.status !== 'all' ? params.status : undefined,
      plan_type: params.plan_type && params.plan_type !== 'all' ? params.plan_type : undefined
    },
    silent
  })
  if (Array.isArray(raw)) {
    const items = raw.map(normalizeAccount)
    return { items, total: items.length, page: params.page, page_size: params.page_size }
  }
  const obj = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  const arr = Array.isArray(obj.items) ? obj.items : Array.isArray(obj.accounts) ? obj.accounts : []
  const items = arr.map(normalizeAccount)
  return {
    items,
    total: num(obj.total, items.length),
    page: num(obj.page, params.page),
    page_size: num(obj.page_size, params.page_size)
  }
}

function normalizeAuthResult(raw: unknown): AuthCompleteResult {
  const r = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  const acc = r.account ? normalizeAccount(r.account) : r.id ? normalizeAccount(r) : null
  const key = str(r.account_api_key || r.api_key || acc?.account_api_key)
  return { account: acc, account_api_key: key }
}

export async function startCodexOAuth(payload: AuthCommonFields): Promise<OAuthStartResponse> {
  return apiRequest<OAuthStartResponse>('/api/v1/oauth/codex/start', { method: 'POST', body: payload })
}

export async function exchangeCodexOAuth(payload: OAuthExchangePayload): Promise<AuthCompleteResult> {
  const raw = await apiRequest<unknown>('/api/v1/oauth/codex/exchange', { method: 'POST', body: payload })
  return normalizeAuthResult(raw)
}

export async function startDeviceOAuth(payload: AuthCommonFields): Promise<DeviceStartResponse> {
  return apiRequest<DeviceStartResponse>('/api/v1/oauth/device/start', { method: 'POST', body: payload })
}

export async function pollDeviceOAuth(payload: DevicePollPayload): Promise<DevicePollResponse> {
  const r = await apiRequest<Record<string, unknown>>('/api/v1/oauth/device/poll', {
    method: 'POST',
    body: payload,
    silent: true
  })
  const acc = r.account ? normalizeAccount(r.account) : null
  return {
    status: (str(r.status, 'pending') as DevicePollResponse['status']),
    interval: typeof r.interval === 'number' ? r.interval : undefined,
    message: typeof r.message === 'string' ? r.message : undefined,
    account: acc,
    account_api_key: str(r.account_api_key || r.api_key || acc?.account_api_key)
  }
}

export async function importAccountTokens(payload: ImportAccountPayload): Promise<AuthCompleteResult> {
  const raw = await apiRequest<unknown>('/api/v1/accounts/import', { method: 'POST', body: payload })
  return normalizeAuthResult(raw)
}

export async function updateAccount(id: number, payload: UpdateAccountPayload): Promise<GptAccount> {
  const raw = await apiRequest<unknown>(`/api/v1/accounts/${id}`, { method: 'PATCH', body: payload })
  const obj = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  return normalizeAccount(obj.account ?? obj)
}

export async function deleteAccount(id: number): Promise<void> {
  await apiRequest(`/api/v1/accounts/${id}`, { method: 'DELETE' })
}

export async function rotateAccountKey(id: number): Promise<RotateKeyResult> {
  const r = await apiRequest<Record<string, unknown>>(`/api/v1/accounts/${id}/rotate-key`, { method: 'POST' })
  return {
    account_api_key: str(r.account_api_key || r.api_key || r.key),
    key_prefix: str(r.key_prefix || r.account_api_key_prefix)
  }
}

export async function testAccountLiveness(
  id: number,
  payload?: TestAccountPayload,
  silent = false
): Promise<TestAccountResult> {
  const r = await apiRequest<Record<string, unknown>>(`/api/v1/accounts/${id}/test`, {
    method: 'POST',
    body: payload ?? {},
    silent
  })
  const optNum = (v: unknown): number | undefined => nullableNum(v) ?? undefined
  const statusStr = str(r.status)
  const errCode = str(r.error_code)
  return {
    ok:
      typeof r.ok === 'boolean'
        ? r.ok
        : statusStr === 'ok' ||
          statusStr === 'active' ||
          (!errCode && statusStr !== 'error' && statusStr !== 'failed' && num(r.status_code, 200) < 400),
    status: statusStr,
    status_code: optNum(r.status_code),
    transport: str(r.transport),
    model: str(r.model),
    response_model: str(r.response_model),
    latency_ms: optNum(r.latency_ms) ?? optNum(r.latency),
    output_text: str(r.output_text),
    input_tokens: optNum(r.input_tokens),
    output_tokens: optNum(r.output_tokens),
    reasoning_tokens: optNum(r.reasoning_tokens),
    error_code: errCode,
    message: str(r.message)
  }
}

export async function refreshAccountUsage(id: number, silent = false): Promise<void> {
  await apiRequest(`/api/v1/accounts/${id}/refresh-usage`, { method: 'POST', silent })
}

export async function consumeAccountResetCredit(id: number): Promise<ConsumeResetResult> {
  const r = await apiRequest<Record<string, unknown>>(`/api/v1/accounts/${id}/reset-credits/consume`, {
    method: 'POST'
  })
  return {
    outcome: str(r.outcome, 'reset'),
    windows_reset: num(r.windows_reset, 2),
    reset_credits_available: typeof r.reset_credits_available === 'number' ? r.reset_credits_available : undefined,
    message: str(r.message)
  }
}

export async function fetchManagementApiKeys(): Promise<ManagementApiKey[]> {
  const raw = await apiRequest<unknown>('/api/v1/api-keys')
  const obj = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  const list = Array.isArray(raw)
    ? raw
    : Array.isArray(obj.items)
      ? obj.items
      : Array.isArray(obj.api_keys)
        ? obj.api_keys
        : []
  return list.map((item) => {
    const r = (item && typeof item === 'object' ? item : {}) as Record<string, unknown>
    return {
      id: num(r.id),
      name: str(r.name).trim(),
      kind: str(r.kind, 'admin'),
      key_prefix: str(r.key_prefix),
      api_key: str(r.api_key || r.key),
      status: str(r.status, 'active'),
      last_used_at: typeof r.last_used_at === 'string' ? r.last_used_at : null,
      created_at: str(r.created_at)
    }
  })
}

export async function createManagementApiKey(name: string): Promise<CreateApiKeyResult> {
  const r = await apiRequest<Record<string, unknown>>('/api/v1/api-keys', {
    method: 'POST',
    body: { name }
  })
  const inner = (r.api_key_record && typeof r.api_key_record === 'object' ? r.api_key_record : r) as Record<
    string,
    unknown
  >
  return {
    id: num(inner.id ?? r.id),
    name: str(inner.name ?? r.name, name),
    key_prefix: str(inner.key_prefix ?? r.key_prefix),
    api_key: str(r.api_key ?? r.key ?? r.secret ?? inner.api_key),
    created_at: str(inner.created_at ?? r.created_at)
  }
}

export async function deleteManagementApiKey(id: number): Promise<void> {
  await apiRequest(`/api/v1/api-keys/${id}`, { method: 'DELETE' })
}

export const DEFAULT_HUB_SETTINGS: HubSettings = {
  originator: '',
  user_agent: '',
  telemetry_enabled: true,
  native_websocket_enabled: true,
  ws_max_connections: 8,
  encrypted_rectify_enabled: true,
  auto_reset_enabled: false,
  auto_reset_threshold_dir: 'gte',
  auto_reset_days: 3,
  auto_credits_enabled: false
}

const POOL_SETTING_KEYS = [
  'session_pool_size',
  'session_ttl_minutes',
  'turn_pool_size',
  'turn_ttl_minutes'
] as const

/**
 * GET returns the effective identity in `originator` / `user_agent` and the saved one in
 * `configured_*`. Editing the saved value keeps an untouched identity following the default.
 */
function readIdentityField(r: Record<string, unknown>, key: 'originator' | 'user_agent') {
  const effective = str(r[key])
  const configured = r[`configured_${key}`]
  if (typeof configured !== 'string') return { value: effective, fallback: '' }
  return { value: configured, fallback: configured ? '' : effective }
}

export function normalizeHubSettings(raw: unknown): HubSettings {
  const r = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>
  const wsEnabled =
    typeof r.native_websocket_enabled === 'boolean'
      ? r.native_websocket_enabled
      : typeof r.native_websocket === 'boolean'
        ? r.native_websocket
        : DEFAULT_HUB_SETTINGS.native_websocket_enabled

  const originator = readIdentityField(r, 'originator')
  const userAgent = readIdentityField(r, 'user_agent')

  const out: HubSettings = {
    originator: originator.value,
    user_agent: userAgent.value,
    telemetry_enabled:
      typeof r.telemetry_enabled === 'boolean' ? r.telemetry_enabled : DEFAULT_HUB_SETTINGS.telemetry_enabled,
    native_websocket_enabled: wsEnabled,
    ws_max_connections: Math.max(1, num(r.ws_max_connections, DEFAULT_HUB_SETTINGS.ws_max_connections)),
    encrypted_rectify_enabled:
      typeof r.encrypted_rectify_enabled === 'boolean'
        ? r.encrypted_rectify_enabled
        : DEFAULT_HUB_SETTINGS.encrypted_rectify_enabled,
    auto_reset_enabled: Boolean(r.auto_reset_enabled),
    auto_reset_threshold_dir: r.auto_reset_threshold_dir === 'lte' ? 'lte' : 'gte',
    auto_reset_days: Math.min(7, Math.max(0, num(r.auto_reset_days, DEFAULT_HUB_SETTINGS.auto_reset_days))),
    auto_credits_enabled: Boolean(r.auto_credits_enabled)
  }

  if (originator.fallback) out.fallback_originator = originator.fallback
  if (userAgent.fallback) out.fallback_user_agent = userAgent.fallback

  for (const key of POOL_SETTING_KEYS) {
    const val = r[key]
    if (typeof val === 'number' && Number.isFinite(val)) {
      out[key] = val
    }
  }

  return out
}

export async function fetchHubSettings(): Promise<HubSettings> {
  const raw = await apiRequest<Record<string, unknown> | null>('/api/v1/settings')
  // Defaults must never stand in for a malformed answer: saving replaces every setting.
  if (typeof raw?.telemetry_enabled !== 'boolean') throw new Error('unexpected settings response')
  return normalizeHubSettings(raw)
}

export async function saveHubSettings(settings: HubSettings): Promise<HubSettings> {
  const payload: Record<string, unknown> = {
    originator: settings.originator,
    user_agent: settings.user_agent,
    telemetry_enabled: settings.telemetry_enabled,
    native_websocket: settings.native_websocket_enabled,
    ws_max_connections: settings.ws_max_connections,
    encrypted_rectify_enabled: settings.encrypted_rectify_enabled,
    auto_reset_enabled: settings.auto_reset_enabled,
    auto_reset_threshold_dir: settings.auto_reset_threshold_dir,
    auto_reset_days: settings.auto_reset_days,
    auto_credits_enabled: settings.auto_credits_enabled
  }
  for (const key of POOL_SETTING_KEYS) {
    const val = settings[key]
    if (typeof val === 'number' && Number.isFinite(val)) {
      payload[key] = val
    }
  }
  const raw = await apiRequest<unknown>('/api/v1/settings', {
    method: 'PUT',
    body: payload
  })
  return raw && typeof raw === 'object' && Object.keys(raw as object).length > 0
    ? normalizeHubSettings(raw)
    : normalizeHubSettings(payload)
}

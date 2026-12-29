import { apiRequest } from '@/kit'
import type {
  AccountQuota,
  AccountsPage,
  AccountsQuery,
  AuthCommonFields,
  AuthCompleteResult,
  EgressReport,
  FamilyGroup,
  HubAccount,
  HubSettings,
  ImportAccountPayload,
  ModelQuota,
  OAuthExchangePayload,
  OAuthStartResponse,
  OverviewStats,
  QuotaWindow,
  TestAccountPayload,
  TestAccountResult,
  UpdateAccountPayload
} from './types'

type Rec = Record<string, unknown>

const rec = (v: unknown): Rec => (v && typeof v === 'object' ? (v as Rec) : {})
const list = (v: unknown): unknown[] => (Array.isArray(v) ? v : [])
const str = (v: unknown): string => (typeof v === 'string' ? v.trim() : '')
const optNum = (v: unknown): number | null => (typeof v === 'number' && Number.isFinite(v) ? v : null)
const num = (v: unknown): number => optNum(v) ?? 0
const time = (v: unknown): string | null => str(v) || null
const ids = (v: unknown): number[] => list(v).map(num).filter((id) => id > 0)
const texts = (v: unknown): string[] => list(v).map(str).filter(Boolean)

function normalizeUsage(raw: Rec) {
  return { used_percent: optNum(raw.used_percent), resets_at: time(raw.resets_at) }
}

function normalizeQuota(raw: unknown): AccountQuota {
  const r = rec(raw)
  return {
    windows: list(r.windows).map(rec).map((w): QuotaWindow => ({ key: str(w.key), ...normalizeUsage(w) })),
    models: list(r.models).map(rec).map((m): ModelQuota => ({ model: str(m.model), ...normalizeUsage(m) })),
    fetched_at: time(r.fetched_at)
  }
}

export function normalizeEgress(raw: unknown): EgressReport | null {
  const r = rec(raw)
  if (!str(r.ip) && !str(r.checked_at)) return null
  return {
    ip: str(r.ip),
    country: str(r.country),
    region: str(r.region),
    city: str(r.city),
    timezone: str(r.timezone),
    org: str(r.org),
    asn_kind: str(r.asn_kind),
    asn_risk: str(r.asn_risk),
    asn_label: str(r.asn_label),
    subnet24: str(r.subnet24),
    subnet_peers: ids(r.subnet_peers),
    tainted_by: str(r.tainted_by),
    verdict: str(r.verdict),
    warnings: texts(r.warnings),
    checked_at: time(r.checked_at)
  }
}

function normalizeFamilyGroup(raw: unknown): FamilyGroup | null {
  if (!raw || typeof raw !== 'object') return null
  const r = rec(raw)
  return {
    reset_at: time(r.reset_at),
    peer_ids: ids(r.peer_ids),
    peer_emails: texts(r.peer_emails),
    banned_peer_ids: ids(r.banned_peer_ids),
    has_banned_peer: r.has_banned_peer === true,
    severity: str(r.severity)
  }
}

export function normalizeAccount(raw: unknown): HubAccount {
  const r = rec(raw)
  return {
    id: num(r.id ?? r.account_id),
    name: str(r.name),
    auth_type: str(r.auth_type),
    email: str(r.email),
    plan_type: str(r.plan_type),
    plan_label: str(r.plan_label),
    project_id: str(r.project_id),
    key_prefix: str(r.key_prefix),
    has_proxy: r.has_proxy === true,
    proxy_display: str(r.proxy_display),
    token_expires_at: time(r.token_expires_at),
    status: str(r.status),
    status_reason: str(r.status_reason),
    ban_code: str(r.ban_code),
    verify_url: str(r.verify_url),
    appeal_url: str(r.appeal_url),
    quota: normalizeQuota(r.quota),
    egress: normalizeEgress(r.egress),
    family_group: normalizeFamilyGroup(r.family_group),
    session_active: r.session_active === true,
    total_requests: num(r.total_requests),
    last_used_at: time(r.last_used_at),
    last_error: str(r.last_error),
    last_error_at: time(r.last_error_at)
  }
}

export async function fetchOverview(silent = false): Promise<OverviewStats> {
  const r = rec(await apiRequest<unknown>('/api/v1/overview', { silent }))
  return {
    total_accounts: num(r.total_accounts),
    active: num(r.active),
    active_sessions: num(r.active_sessions),
    rate_limited: num(r.rate_limited),
    auth_expired: num(r.auth_expired),
    error: num(r.error),
    verification_required: num(r.verification_required),
    banned: num(r.banned)
  }
}

export async function fetchAccounts(query: AccountsQuery, silent = false): Promise<AccountsPage> {
  const r = rec(
    await apiRequest<unknown>('/api/v1/accounts', {
      query: {
        page: query.page,
        page_size: query.page_size,
        search: query.search.trim(),
        status: query.status,
        plan_type: query.plan_type
      },
      silent
    })
  )
  const items = list(r.items).map(normalizeAccount)
  return { items, total: optNum(r.total) ?? items.length }
}

export async function updateAccount(id: number, payload: UpdateAccountPayload): Promise<HubAccount> {
  return normalizeAccount(await apiRequest<unknown>(`/api/v1/accounts/${id}`, { method: 'PATCH', body: payload }))
}

export async function deleteAccount(id: number): Promise<void> {
  await apiRequest(`/api/v1/accounts/${id}`, { method: 'DELETE' })
}

export async function rotateAccountKey(id: number): Promise<string> {
  const r = rec(await apiRequest<unknown>(`/api/v1/accounts/${id}/rotate-key`, { method: 'POST' }))
  return str(r.account_api_key)
}

export async function refreshAccountUsage(id: number): Promise<void> {
  await apiRequest(`/api/v1/accounts/${id}/refresh-usage`, { method: 'POST' })
}

export async function checkAccountEgress(id: number): Promise<EgressReport | null> {
  const r = rec(await apiRequest<unknown>(`/api/v1/accounts/${id}/check-egress`, { method: 'POST' }))
  return normalizeEgress(r.egress)
}

/** Checks a proxy before it is saved; accountId keeps an account from being reported as its own neighbour. */
export async function checkProxyEgress(proxyUrl: string, accountId?: number): Promise<EgressReport | null> {
  const body = accountId ? { proxy_url: proxyUrl, account_id: accountId } : { proxy_url: proxyUrl }
  return normalizeEgress(await apiRequest<unknown>('/api/v1/egress/check', { method: 'POST', body }))
}

function normalizeAuthResult(raw: unknown): AuthCompleteResult {
  const r = rec(raw)
  return { account: normalizeAccount(r.account), account_api_key: str(r.account_api_key) }
}

export async function startGoogleOAuth(payload: AuthCommonFields): Promise<OAuthStartResponse> {
  const r = rec(await apiRequest<unknown>('/api/v1/oauth/google/start', { method: 'POST', body: payload }))
  return {
    session_id: str(r.session_id),
    authorize_url: str(r.authorize_url),
    redirect_uri: str(r.redirect_uri),
    expires_in: num(r.expires_in)
  }
}

export async function exchangeGoogleOAuth(payload: OAuthExchangePayload): Promise<AuthCompleteResult> {
  return normalizeAuthResult(await apiRequest('/api/v1/oauth/google/exchange', { method: 'POST', body: payload }))
}

export async function importAccount(payload: ImportAccountPayload): Promise<AuthCompleteResult> {
  return normalizeAuthResult(await apiRequest('/api/v1/accounts/import', { method: 'POST', body: payload }))
}

/** Always answers HTTP 200; ok tells whether the model replied. */
export async function testAccount(id: number, payload: TestAccountPayload): Promise<TestAccountResult> {
  const r = rec(
    await apiRequest<unknown>(`/api/v1/accounts/${id}/test`, { method: 'POST', body: payload, silent: true })
  )
  return {
    ok: r.ok === true,
    status_code: optNum(r.status_code),
    transport: str(r.transport),
    model: str(r.model),
    response_model: str(r.response_model),
    latency_ms: optNum(r.latency_ms),
    output_text: str(r.output_text),
    input_tokens: optNum(r.input_tokens),
    output_tokens: optNum(r.output_tokens),
    error_code: str(r.error_code),
    message: str(r.message),
    verify_url: str(r.verify_url),
    appeal_url: str(r.appeal_url)
  }
}

/** One value of each setting's type; the values themselves are never shown or sent. */
const SETTINGS_SHAPE: HubSettings = {
  upstream_engine: '',
  agy_bin: '',
  upstream_base_url: '',
  fallback_project_id: '',
  client_persona: '',
  client_version: '',
  utls_profile: '',
  utls_http2: false,
  session_idle_timeout_sec: 0,
  max_active_sessions: 0,
  session_recycle_turns: 0,
  require_proxy: false,
  verify_egress_on_login: false,
  block_datacenter_asn: false,
  block_same_subnet24: false,
  block_tainted_ip: false,
  block_shared_egress: false,
  high_risk_proxy_hosts: [],
  egress_check_url: '',
  quota_gate_enabled: false,
  min_remaining_fraction: 0,
  block_banned_family_group: false,
  normalize_requests: false,
  strip_billing_headers: false,
  gzip_request_min_bytes: 0
}

/**
 * Accepts only a complete answer: PUT replaces every setting, so a guessed value would overwrite the Hub's own.
 * Settings this console does not know are kept and sent back.
 */
function parseSettings(raw: unknown): HubSettings {
  const r = rec(raw)
  // Go encodes an empty list as null.
  const settings: Rec = { ...r, high_risk_proxy_hosts: r.high_risk_proxy_hosts === null ? [] : r.high_risk_proxy_hosts }
  for (const [key, sample] of Object.entries(SETTINGS_SHAPE)) {
    const value = settings[key]
    if (typeof value !== typeof sample || Array.isArray(value) !== Array.isArray(sample)) {
      throw new Error(`unexpected settings response: ${key}`)
    }
  }
  return settings as unknown as HubSettings
}

export async function fetchHubSettings(): Promise<HubSettings> {
  return parseSettings(await apiRequest<unknown>('/api/v1/settings'))
}

/** Saves all settings and returns them as the Hub normalized them. */
export async function saveHubSettings(settings: HubSettings): Promise<HubSettings> {
  const saved = await apiRequest<unknown>('/api/v1/settings', { method: 'PUT', body: settings })
  try {
    return parseSettings(saved)
  } catch {
    return settings // Saved all the same; what was sent is the best knowledge left.
  }
}

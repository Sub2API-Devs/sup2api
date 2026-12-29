import { ApiError, definePluginHost, isApiError } from '@sub2api/host'
import { pickBilingualClauses } from '@subhub/plugin-ui'

export const { setHost, useHost: useAntigravityHost } = definePluginHost('antigravity')

const api = () => useAntigravityHost().pluginApi

/** Core proxy ticket request header (CONTRACTS §117). */
export const PROXY_TICKET_HEADER = 'X-Sub2API-Proxy-Ticket'

function withProxyTicket(proxyTicket?: string) {
  const ticket = (proxyTicket ?? '').trim()
  return ticket ? { headers: { [PROXY_TICKET_HEADER]: ticket } } : undefined
}

// ------------------------------------------------------------------ types

export interface AntigravityCredentials {
  account_api_key: string
  remote_account_id?: number
  email?: string
  plan_type?: string
  plan_label?: string
  project_id?: string
  auth_type?: string
  subject_id?: string
  token_expires_at?: string
}

export interface EgressReport {
  ip?: string
  country?: string
  region?: string
  city?: string
  timezone?: string
  org?: string
  asn_kind?: string
  asn_risk?: string
  asn_label?: string
  subnet24?: string
  subnet_peers?: number[]
  tainted_by?: string
  verdict?: string
  warnings?: string[]
  checked_at?: string
}

export interface FamilyGroupReport {
  reset_at?: string
  reset_unix?: number
  peer_ids?: number[]
  peer_emails?: string[]
  banned_peer_ids?: number[]
  has_banned_peer: boolean
  severity?: string
  message?: string
}

export interface QuotaWindowDTO {
  key: string
  used_percent: number
  resets_at?: string
}

export interface ModelQuotaDTO {
  model: string
  used_percent: number
  resets_at?: string
}

export interface QuotaDTO {
  windows?: QuotaWindowDTO[]
  models?: ModelQuotaDTO[]
  fetched_at?: string
}

export interface RemoteAccountView {
  id?: number
  remote_account_id?: number
  name?: string
  auth_type?: string
  email?: string
  subject_id?: string
  plan_type?: string
  plan_label?: string
  project_id?: string
  key_prefix?: string
  has_proxy?: boolean
  proxy_display?: string
  token_expires_at?: string
  status?: string
  status_reason?: string
  ban_code?: string
  verify_url?: string
  appeal_url?: string
  weekly_reset_unix?: number
  quota?: QuotaDTO | null
  egress?: EgressReport | null
  family_group?: FamilyGroupReport | null
  session_active?: boolean
  total_requests?: number
  last_used_at?: string
  last_error?: string
  last_error_at?: string | null
  created_at?: string
  updated_at?: string
}

export interface AccountSummary {
  remote_account_id?: number
  email?: string
  plan_type?: string
  plan_label?: string
  project_id?: string
  remote_status?: string
  status_reason?: string
  ban_code?: string
  verify_url?: string
  appeal_url?: string
  egress?: EgressReport | null
  family_group?: FamilyGroupReport | null
  session_active?: boolean
  updated_at?: number
}

export interface AccountIssueWire {
  code: 'verification_required' | 'account_banned'
  message?: string
  verify_url?: string
  appeal_url?: string
  detected_at_unix?: number
}

export interface HubRemoteSettings {
  upstream_engine: string
  agy_bin: string
  upstream_base_url: string
  fallback_project_id: string
  client_persona: string
  client_version: string
  utls_profile: string
  utls_http2: boolean
  session_idle_timeout_sec: number
  max_active_sessions: number
  session_recycle_turns: number
  require_proxy: boolean
  verify_egress_on_login: boolean
  block_datacenter_asn: boolean
  block_same_subnet24: boolean
  block_tainted_ip: boolean
  block_shared_egress: boolean
  high_risk_proxy_hosts: string[]
  egress_check_url: string
  quota_gate_enabled: boolean
  min_remaining_fraction: number
  block_banned_family_group: boolean
  normalize_requests: boolean
  strip_billing_headers: boolean
  gzip_request_min_bytes: number
}

export interface HubSettingsRouteResponse {
  configured: boolean
  reachable: boolean
  warning?: string
  settings?: HubRemoteSettings
}

export interface HubTestRequest {
  hub_base_url?: string
  hub_api_key?: string
}

export interface HubTestResponse {
  normalized_url: string
  health_ok: boolean
  auth_checked: boolean
  auth_ok: boolean
  total_accounts?: number
  active_accounts?: number
  message: string
}

export interface AccountRemoteResponse {
  reachable: boolean
  warning?: string
  account?: RemoteAccountView
}

export interface HubAuthPayload {
  account_id?: number
  remote_account_id?: number
  account_api_key?: string
  name?: string
  redirect_uri?: string
}

export interface GoogleOAuthStart {
  session_id: string
  authorize_url: string
  redirect_uri?: string
  expires_in?: number
}

export interface AuthCredentialsResponse {
  credentials: AntigravityCredentials
  account?: RemoteAccountView
}

export interface HubProbeResult {
  ok: boolean
  status?: string
  status_code?: number
  transport?: string
  model?: string
  response_model?: string
  latency_ms?: number
  output_text?: string
  input_tokens?: number
  output_tokens?: number
  plan_type?: string
  plan_label?: string
  project_id?: string
  error_code?: string
  message?: string
  verify_url?: string
  appeal_url?: string
}

export interface IssueProbeResponse {
  restored: boolean
  status: string
  issue: AccountIssueWire | null
  probe: HubProbeResult
  message: string
}

// ------------------------------------------------------------------ routes

export const testHubConnection = (payload: HubTestRequest = {}) =>
  api().post<HubTestResponse>('/hub/test', payload)

export const fetchHubRemoteSettings = () =>
  api().get<HubSettingsRouteResponse>('/hub/settings')

/** Changes the given settings only: the hub keeps the others. */
export const saveHubRemoteSettings = (payload: Partial<HubRemoteSettings>) =>
  api().put<HubSettingsRouteResponse>('/hub/settings', payload)

export const fetchRemoteAccount = (accountId: number) =>
  api().post<AccountRemoteResponse>('/account/remote', { account_id: accountId })

export const startGoogleOAuth = (auth: HubAuthPayload, proxyTicket?: string) => {
  const opts = withProxyTicket(proxyTicket)
  return opts
    ? api().post<GoogleOAuthStart>('/auth/google/start', auth, opts)
    : api().post<GoogleOAuthStart>('/auth/google/start', auth)
}

export const exchangeGoogleOAuth = (
  sessionId: string,
  callbackUrl: string,
  auth: HubAuthPayload,
  proxyTicket?: string
) => {
  const opts = withProxyTicket(proxyTicket)
  const body = { session_id: sessionId, callback_url: callbackUrl, ...auth }
  return opts
    ? api().post<AuthCredentialsResponse>('/auth/google/exchange', body, opts)
    : api().post<AuthCredentialsResponse>('/auth/google/exchange', body)
}

export const importRefreshToken = (
  payload: HubAuthPayload & { raw_input: string; email?: string },
  proxyTicket?: string
) => {
  const opts = withProxyTicket(proxyTicket)
  return opts
    ? api().post<AuthCredentialsResponse>('/auth/token/import', payload, opts)
    : api().post<AuthCredentialsResponse>('/auth/token/import', payload)
}

export const verifyAccountKey = (payload: { account_api_key: string; account_id?: number }) =>
  api().post<AuthCredentialsResponse>('/auth/key/verify', payload)

export const summarizeSubscriptions = (accountIds: number[]) =>
  api().post<{ accounts: Record<string, AccountSummary> }>('/subscription/summary', { account_ids: accountIds })

export const summarizeIssues = (accountIds: number[]) =>
  api().post<{ accounts: Record<string, AccountIssueWire> }>('/issue/summary', { account_ids: accountIds })

export const probeAccountIssue = (payload: { account_id: number; model?: string; prompt?: string }) =>
  api().post<IssueProbeResponse>('/issue/probe', payload)

// ------------------------------------------------------------------ error localization

const INVALID_CONFIG_PREFIX = 'invalid configuration: '

export function currentBilingualSide(): 'en' | 'zh' {
  const { i18n } = useAntigravityHost()
  return i18n.locale?.value === 'zh' ? 'zh' : 'en'
}

export function localizeMessage(raw: string): string {
  const { t } = useAntigravityHost()
  const isConfigError = raw.startsWith(INVALID_CONFIG_PREFIX)
  const clauses = pickBilingualClauses(
    isConfigError ? raw.slice(INVALID_CONFIG_PREFIX.length) : raw,
    currentBilingualSide()
  )
  if (!clauses) return raw
  return (isConfigError ? t('error.invalidConfig') : '') + clauses.join(t('error.separator'))
}

export function errorMessage(e: unknown, fallback: string): string {
  if (isApiError(e)) {
    const fields = Object.values(e.fields).filter(Boolean)
    if (fields.length) return fields.map(localizeMessage).join(useAntigravityHost().t('error.separator'))
  }
  const raw = typeof e === 'string' ? e.trim() : e instanceof Error ? e.message : ''
  return raw ? localizeMessage(raw) : fallback
}

export function localizedError(e: unknown): unknown {
  if (!isApiError(e)) return e
  const fields = Object.entries(e.fields).map(([field, message]) => ({
    field,
    code: e.fieldCodes[field],
    message: localizeMessage(message)
  }))
  return new ApiError(e.status, {
    code: e.code,
    message: localizeMessage(e.message),
    details: { ...e.details, ...(fields.length ? { fields } : {}) }
  })
}

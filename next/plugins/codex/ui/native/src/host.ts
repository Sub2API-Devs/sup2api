import { ApiError, definePluginHost, isApiError } from '@sub2api/host'
import { pickBilingualClauses } from './bilingual'
import type { HubAuthPayload } from './flow'

// Plugin-scoped host handed to register(); shared by the codex components.
// All plugin route shapes answer CONTRACTS §3.1: a success is {"data": ...},
// which pluginApi unwraps; a failure is {"error": {code, message, details}},
// thrown as an ApiError with bilingual "English / 中文" messages.
export const { setHost, useHost: useCodexHost } = definePluginHost('codex')

const api = () => useCodexHost().pluginApi

/** Core proxy ticket request header (CONTRACTS §117) resolved by Sup2API Core for plugin routes. */
export const PROXY_TICKET_HEADER = 'X-Sub2API-Proxy-Ticket'

function withProxyTicket(proxyTicket?: string) {
  const ticket = (proxyTicket ?? '').trim()
  return ticket ? { headers: { [PROXY_TICKET_HEADER]: ticket } } : undefined
}

// ------------------------------------------------------------------ credentials

/** Bound Codex Hub account credentials persisted in Sup2API (Go: account.Credentials). */
export interface CodexCredentials {
  account_api_key: string
  /** Legacy alias normalized into account_api_key when present. */
  hub_api_key?: string
  remote_account_id?: number
  email?: string
  plan_type?: string
  /** Unix seconds when the upstream access token expires (when available). */
  expires_at?: number
  /** End of the ChatGPT billing period (RFC 3339 UTC). */
  subscription_active_until?: string
  /** Unix seconds when Codex Hub verified the active plan. */
  subscription_verified_at?: number
  chatgpt_account_id?: string
  installation_id?: string
  user_agent?: string
  originator?: string
  pin_user_agent_version?: boolean
}

// ------------------------------------------------------------------ device code (codex_device)

export interface DeviceStart {
  session_id: string
  verification_url: string
  user_code: string
  /** Seconds between polls. */
  interval: number
  /** Seconds the code stays valid. */
  expires_in: number
}

export type PollStatus = 'pending' | 'done' | 'expired' | 'error'

export interface DevicePoll {
  status: PollStatus
  credentials?: CodexCredentials
  message?: string
  /** The poll interval (seconds) on pending answers. */
  interval?: number
}

export const startDevice = (auth: HubAuthPayload, proxyTicket?: string) => {
  const opts = withProxyTicket(proxyTicket)
  return opts
    ? api().post<DeviceStart>('/auth/device/start', auth, opts)
    : api().post<DeviceStart>('/auth/device/start', auth)
}
export const pollDevice = (sessionId: string, auth: HubAuthPayload, proxyTicket?: string) => {
  const opts = withProxyTicket(proxyTicket)
  const body = { session_id: sessionId, ...auth }
  return opts
    ? api().post<DevicePoll>('/auth/device/poll', body, opts)
    : api().post<DevicePoll>('/auth/device/poll', body)
}

// ------------------------------------------------------------------ Sign in with Codex (codex_oauth)

export interface OAuthStart {
  session_id: string
  authorize_url: string
}

export const startOAuth = (auth: HubAuthPayload, proxyTicket?: string) => {
  const opts = withProxyTicket(proxyTicket)
  return opts
    ? api().post<OAuthStart>('/auth/codex/start', auth, opts)
    : api().post<OAuthStart>('/auth/codex/start', auth)
}
export const exchangeOAuth = (
  sessionId: string,
  callbackUrl: string,
  auth: HubAuthPayload,
  proxyTicket?: string
) => {
  const opts = withProxyTicket(proxyTicket)
  const body = {
    session_id: sessionId,
    callback_url: callbackUrl,
    ...auth
  }
  return opts
    ? api().post<{ credentials: CodexCredentials }>('/auth/codex/exchange', body, opts)
    : api().post<{ credentials: CodexCredentials }>('/auth/codex/exchange', body)
}

// ------------------------------------------------------------------ Direct cxh_ak_... key verification

export interface VerifyKeyRequest {
  account_api_key: string
  account_id?: number
}

export const verifyAccountKey = (payload: VerifyKeyRequest) =>
  api().post<{ credentials: CodexCredentials }>('/auth/key/verify', payload)

// ------------------------------------------------------------------ Codex Hub connectivity test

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

export const testHubConnection = (payload: HubTestRequest = {}) =>
  api().post<HubTestResponse>('/hub/test', payload)

// ------------------------------------------------------------------ Codex Hub remote SSOT settings & account state

export interface HubRemoteSettings {
  user_agent: string
  originator: string
  session_pool_size: number
  session_ttl_minutes: number
  turn_pool_size: number
  turn_ttl_minutes: number
  native_websocket_enabled: boolean
  ws_max_connections: number
  telemetry_enabled: boolean
  encrypted_rectify_enabled: boolean
  auto_reset_enabled: boolean
  auto_reset_threshold_dir: ThresholdDir
  auto_reset_days: number
  auto_credits_enabled: boolean
}

export interface HubSettingsRouteResponse {
  configured: boolean
  reachable: boolean
  warning?: string
  settings?: HubRemoteSettings
}

export interface RemoteAccountView {
  remote_account_id?: number
  email?: string
  plan_type?: string
  chatgpt_account_id?: string
  expires_at?: number
  subscription_active_until?: string
  subscription_verified_at?: number
  installation_id?: string
  user_agent: string
  originator: string
  pin_user_agent_version: boolean
  auto_reset_mode: AutoMode
  auto_reset_threshold_dir?: ThresholdDir | ''
  auto_reset_days: number | null
  auto_credits_mode: AutoMode
  credits?: CreditsSnapshot
}

export interface AccountRemoteResponse {
  reachable: boolean
  warning?: string
  account?: RemoteAccountView
}

export const fetchHubRemoteSettings = () => api().get<HubSettingsRouteResponse>('/hub/settings')
export const saveHubRemoteSettings = (payload: HubRemoteSettings) =>
  api().put<HubSettingsRouteResponse>('/hub/settings', payload)
export const fetchRemoteAccount = (accountId: number) =>
  api().post<AccountRemoteResponse>('/account/remote', { account_id: accountId })

// ------------------------------------------------------------------ official usage resets

/** One reset credit of the account (POST /reset-credits/list); times are Unix seconds. */
export interface ResetCredit {
  id: string
  title: string
  description: string
  /** "available", "redeeming", "redeemed" or a newer state. */
  status: string
  granted_at: number
  /** null: does not expire. */
  expires_at: number | null
}

export interface ResetCredits {
  available_count: number
  credits: ResetCredit[]
}

/** A used reset (POST /reset-credits/consume); a refusal (nothing_to_reset, no_credit, ...) is an ApiError. */
export interface ResetOutcome {
  outcome: 'reset' | 'already_redeemed'
  windows_reset: number
  account_restored: boolean
  usage_refreshed: boolean
  usage_error?: string
}

export interface ResetSummary {
  accounts: Record<string, { available_count: number; updated_at: number }>
}

export const listResetCredits = (accountId: number) =>
  api().post<ResetCredits>('/reset-credits/list', { account_id: accountId })
export const summarizeResetCredits = (accountIds: number[]) =>
  api().post<ResetSummary>('/reset-credits/summary', { account_ids: accountIds })
export const redeemResetCredit = (accountId: number, creditId?: string) =>
  api().post<ResetOutcome>('/reset-credits/consume', {
    account_ids: [accountId],
    ...(creditId ? { credit_id: creditId } : {})
  })

// ------------------------------------------------------------------ subscription

export interface Subscription {
  plan?: string
  /** End of the current billing period, RFC 3339 UTC. */
  active_until?: string
  /** Unix seconds when upstream / fresh JWT verified this plan snapshot. */
  verified_at?: number
  /** Unix seconds (or RFC 3339) when the upstream access token expires. */
  expires_at?: number | string
  /** Unix seconds of the snapshot. */
  updated_at?: number
}

export interface SubscriptionSummary {
  accounts: Record<string, Subscription>
}

export const summarizeSubscriptions = (accountIds: number[]) =>
  api().post<SubscriptionSummary>('/subscription/summary', { account_ids: accountIds })

// ------------------------------------------------------------------ quota & credits automation

export type AutoMode = 'inherit' | 'on' | 'off'
export type ThresholdDir = 'gte' | 'lte'

export interface AutomationDefaults {
  auto_reset_enabled: boolean
  auto_reset_threshold_dir: ThresholdDir
  auto_reset_days: number
  auto_credits_enabled: boolean
}

export interface AccountAutomationPolicy {
  auto_reset_mode: AutoMode
  override_threshold_dir?: ThresholdDir | ''
  override_days?: number | null
  auto_credits_mode: AutoMode
  effective_auto_reset: boolean
  effective_threshold_dir: ThresholdDir
  effective_days: number
  effective_auto_credits: boolean
}

export interface CreditsSnapshot {
  has_credits: boolean
  unlimited: boolean
  balance?: string
  updated_at: number
}

export interface AutoHistoryEntry {
  ts: number
  kind: 'reset_ok' | 'reset_no_credit' | 'reset_nothing' | 'reset_failed' | 'credits_shielded' | 'credits_active' | string
  outcome?: string
  windows_reset?: number
  cycle_reset_at?: number
  remaining_days?: number
  credits_balance?: string
  detail?: string
}

export interface AccountAutomationSummary {
  policy: AccountAutomationPolicy
  credits?: CreditsSnapshot
  last_event?: AutoHistoryEntry
  history?: AutoHistoryEntry[]
}

export interface AutomationSummary {
  defaults: AutomationDefaults
  accounts: Record<string, AccountAutomationSummary>
}

export const fetchAutomationDefaults = () => api().get<AutomationDefaults>('/automation/defaults')
export const summarizeAutomation = (accountIds: number[], includeHistory = false) =>
  api().post<AutomationSummary>('/automation/summary', {
    account_ids: accountIds,
    ...(includeHistory ? { include_history: true } : {})
  })

// ------------------------------------------------------------------ helpers

const INVALID_CONFIG_PREFIX = 'invalid configuration: '

/**
 * A backend message ("English / 中文", or several "field: English / 中文" clauses) in the
 * console's current language; a single-language message is returned as is. Reads the locale
 * reactively: keep the raw message and call this from a computed or a template, so a message
 * that stays on screen follows a language switch.
 */
export function localizeMessage(raw: string): string {
  const { i18n, t } = useCodexHost()
  const isConfigError = raw.startsWith(INVALID_CONFIG_PREFIX)
  const clauses = pickBilingualClauses(
    isConfigError ? raw.slice(INVALID_CONFIG_PREFIX.length) : raw,
    i18n.locale?.value === 'zh' ? 'zh' : 'en'
  )
  if (!clauses) return raw
  return (isConfigError ? t('error.invalidConfig') : '') + clauses.join(t('error.separator'))
}

/**
 * Human-readable, localized message of a failed call or of a message the backend answered,
 * else `fallback`. An invalid_argument error says which field is wrong in details.fields: its
 * messages are shown rather than the generic "invalid request". Reactive like localizeMessage.
 */
export function errorMessage(e: unknown, fallback: string): string {
  if (isApiError(e)) {
    const fields = Object.values(e.fields).filter(Boolean)
    if (fields.length) return fields.map(localizeMessage).join(useCodexHost().t('error.separator'))
  }
  const raw = typeof e === 'string' ? e.trim() : e instanceof Error ? e.message : ''
  return raw ? localizeMessage(raw) : fallback
}

/** `e` with its messages localized, for shared components that show an ApiError's own texts. */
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

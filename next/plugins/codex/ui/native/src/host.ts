import { definePluginHost } from '@sub2api/host'
import {
  createAccountIssues,
  createHubUi,
  postWithProxyTicket,
  type AccountIssueWire,
  type DeviceCode,
  type HubTestAnswer
} from '@subhub/plugin-ui'
import type { HubAuthPayload } from './credentials'

// Plugin-scoped host handed to register(); shared by the codex components.
// All plugin route shapes answer CONTRACTS §3.1: a success is {"data": ...},
// which pluginApi unwraps; a failure is {"error": {code, message, details}},
// thrown as an ApiError with bilingual "English / 中文" messages.
export const { setHost, useHost: useCodexHost } = definePluginHost('codex')

const api = () => useCodexHost().pluginApi

/** What the shared components of @subhub/plugin-ui need of this plugin. */
export const hubUi = createHubUi(useCodexHost, 'codex')
export const { localizeMessage, errorMessage, localizedError } = hubUi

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

export interface DevicePollResponse {
  status: 'pending' | 'done' | 'expired' | 'error'
  credentials?: CodexCredentials
  message?: string
  /** The poll interval (seconds) on pending answers. */
  interval?: number
}

export const startDevice = (auth: HubAuthPayload, ticket?: string) =>
  postWithProxyTicket<DeviceCode>(api(), '/auth/device/start', auth, ticket)
export const pollDevice = (sessionId: string, auth: HubAuthPayload, ticket?: string) =>
  postWithProxyTicket<DevicePollResponse>(api(), '/auth/device/poll', { session_id: sessionId, ...auth }, ticket)

// ------------------------------------------------------------------ Sign in with Codex (codex_oauth)

export interface OAuthStart {
  session_id: string
  authorize_url: string
}

export const startOAuth = (auth: HubAuthPayload, ticket?: string) =>
  postWithProxyTicket<OAuthStart>(api(), '/auth/codex/start', auth, ticket)
export const exchangeOAuth = (sessionId: string, callbackUrl: string, auth: HubAuthPayload, ticket?: string) =>
  postWithProxyTicket<{ credentials: CodexCredentials }>(
    api(),
    '/auth/codex/exchange',
    { session_id: sessionId, callback_url: callbackUrl, ...auth },
    ticket
  )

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

export const testHubConnection = (payload: HubTestRequest = {}) => api().post<HubTestAnswer>('/hub/test', payload)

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
  /** Accounts without a proxy may not connect at all. */
  require_proxy: boolean
  /** 'server' or an IANA name: the time zone of accounts that follow the global one. */
  timezone: string
}

export interface HubSettingsRouteResponse {
  configured: boolean
  reachable: boolean
  warning?: string
  settings?: Partial<HubRemoteSettings>
  /** The time zone 'server' stands for. */
  server_timezone?: string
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
  /** 'proxy', 'global' or an IANA name; missing, like telemetry_mode, when the Hub does not have the setting. */
  timezone?: string
  effective_timezone?: string
  /** Missing while unknown. */
  proxy_timezone?: string
  has_proxy?: boolean
  telemetry_mode?: AutoMode
}

export interface AccountRemoteResponse {
  reachable: boolean
  warning?: string
  account?: RemoteAccountView
}

export const fetchHubRemoteSettings = () => api().get<HubSettingsRouteResponse>('/hub/settings')
/**
 * Changes the given settings only. The route replaces all of them and takes a default for a missing one, so they are
 * sent with what the hub has at that moment, not with what the form has read earlier.
 */
export async function saveHubRemoteSettings(changed: Partial<HubRemoteSettings>): Promise<HubSettingsRouteResponse> {
  const now = await fetchHubRemoteSettings()
  if (!now?.reachable || !now.settings) return { configured: now?.configured ?? true, reachable: false, warning: now?.warning }
  return api().put<HubSettingsRouteResponse>('/hub/settings', { ...now.settings, ...changed })
}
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

// ------------------------------------------------------------------ pending issues

export const summarizeIssues = (accountIds: number[]) =>
  api().post<{ accounts: Record<string, AccountIssueWire> }>('/issue/summary', { account_ids: accountIds })

/** Bans, verifications and refused proxies of the accounts shown. */
export const accountIssues = createAccountIssues(summarizeIssues)

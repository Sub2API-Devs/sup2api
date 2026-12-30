import { definePluginHost } from '@sub2api/host'
import {
  createAccountIssues,
  createHubUi,
  postWithProxyTicket,
  type AccountIssueWire,
  type DeviceCode,
  type DevicePoll,
  type HubConnection,
  type HubSettingsAnswer,
  type HubTestAnswer,
} from '@subhub/plugin-ui'

// The plugin's host handed to register(), and its routes. A failed route is an
// ApiError with a bilingual "English / 中文" message.
export const { setHost, useHost: useGrokBuildHost } = definePluginHost('grok_build')

const api = () => useGrokBuildHost().pluginApi

/** What the shared components of @subhub/plugin-ui need of this plugin. */
export const hubUi = createHubUi(useGrokBuildHost, 'grok-build')
export const { localizeMessage, errorMessage } = hubUi

// ------------------------------------------------------------------ accounts

/** What Sup2API stores of an account (Go: boundAccount). */
export interface GrokCredentials {
  account_api_key: string
  remote_account_id?: number
}

/** The parameters of an account Grok Hub keeps. */
export interface AccountParams {
  agent_id: string
  base_url: string
  client_version: string
  client_identifier: string
  user_agent: string
}

/** An account of Grok Hub without its tokens (Go: accountView). */
export interface RemoteAccount extends Partial<AccountParams> {
  remote_account_id: number
  name?: string
  email?: string
  user_id?: string
  team_id?: string
  plan?: string
}

/** An authorization that is done; nothing is stored before the form is saved. */
export interface AuthorizedAccount {
  credentials: GrokCredentials
  account?: RemoteAccount
}

export interface AccountRemoteResponse {
  migrated: boolean
  reachable: boolean
  warning?: string
  account?: RemoteAccount
}

export const fetchRemoteAccount = (accountId: number) =>
  api().post<AccountRemoteResponse>('/account/remote', { account_id: accountId })

/** Hands the tokens stored with an account to Grok Hub; returns what to store instead. */
export const importLegacyAccount = (accountId: number) =>
  api().post<GrokCredentials>('/account/import-legacy', { account_id: accountId })

// ------------------------------------------------------------------ authorization

/** What every authorization route takes besides its own fields. */
export interface AuthPayload extends Partial<AccountParams> {
  /** The saved account to authorize again. */
  account_id?: number
  /** The account an unsaved form was already authorized as. */
  account_api_key?: string
  remote_account_id?: number
}

export interface OAuthStartResponse {
  session_id: string
  authorize_url: string
  redirect_uri?: string
  expires_in?: number
}

interface DeviceStartResponse {
  session_id: string
  user_code: string
  verification_uri: string
  verification_uri_complete?: string
  interval: number
  expires_in: number
}

interface DevicePollResponse extends Partial<AuthorizedAccount> {
  status: 'pending' | 'done' | 'expired' | 'denied'
  interval?: number
  message?: string
}

const authorize = <T>(path: string, body: object, ticket?: string) => postWithProxyTicket<T>(api(), path, body, ticket)

export const startOAuth = (auth: AuthPayload, team: boolean, ticket?: string) =>
  authorize<OAuthStartResponse>('/auth/oauth/start', { ...auth, team }, ticket)

export const exchangeOAuth = (auth: AuthPayload, sessionId: string, callbackUrl: string, ticket?: string) =>
  authorize<AuthorizedAccount>('/auth/oauth/exchange', { ...auth, session_id: sessionId, callback_url: callbackUrl }, ticket)

export async function startDevice(auth: AuthPayload, team: boolean, ticket?: string): Promise<DeviceCode> {
  const code = await authorize<DeviceStartResponse>('/auth/device/start', { ...auth, team }, ticket)
  return { ...code, verification_url: code.verification_uri_complete || code.verification_uri }
}

export async function pollDevice(auth: AuthPayload, sessionId: string, ticket?: string): Promise<DevicePoll<AuthorizedAccount>> {
  const { status, interval, message, credentials, account } = await authorize<DevicePollResponse>(
    '/auth/device/poll',
    { ...auth, session_id: sessionId },
    ticket
  )
  return {
    status: status === 'denied' ? 'error' : status,
    interval,
    message,
    ...(credentials ? { result: { credentials, account } } : {}),
  }
}

export const convertSSO = (auth: AuthPayload, ssoToken: string, ticket?: string) =>
  authorize<AuthorizedAccount>('/auth/sso/convert', { ...auth, sso_token: ssoToken.trim() }, ticket)

export const verifyAccountKey = (key: string) =>
  api().post<AuthorizedAccount>('/auth/key/verify', { account_api_key: key })

// ------------------------------------------------------------------ Grok Hub

/** The global settings of Grok Hub, which alone owns them. */
export interface HubRemoteSettings {
  default_base_url: string
  client_version: string
  client_identifier: string
  user_agent: string
  session_pool_size: number
  session_ttl_minutes: number
  proactive_refresh_enabled: boolean
  require_proxy: boolean
  web_sso_enabled: boolean
}

export type HubSettingsResponse = HubSettingsAnswer<HubRemoteSettings>

export const testHubConnection = (connection: HubConnection) => api().post<HubTestAnswer>('/hub/test', connection)
export const fetchHubSettings = () => api().get<HubSettingsResponse>('/hub/settings')
/** Changes the given settings only. */
export const saveHubSettings = (changed: Partial<HubRemoteSettings>) => api().put<HubSettingsResponse>('/hub/settings', changed)

// ------------------------------------------------------------------ billing

export interface BillingProbeResponse {
  plan?: string
  usage_percent?: number
  monthly_limit_cents?: number
  used_cents?: number
  prepaid_balance_cents?: number
  on_demand_cap?: number
  on_demand_used?: number
  period_type?: string
  period_start?: string
  period_end?: string
  weekly_status_code?: number
  monthly_status_code?: number
}

export const probeBilling = (accountId: number) =>
  api().post<BillingProbeResponse>('/billing/probe', { account_id: accountId })

// ------------------------------------------------------------------ pending issues

const summarizeIssues = (accountIds: number[]) =>
  api().post<{ accounts: Record<string, AccountIssueWire> }>('/issue/summary', { account_ids: accountIds })

/** Bans, verifications and refused proxies of the accounts shown. */
export const accountIssues = createAccountIssues(summarizeIssues)

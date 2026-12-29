import { ApiError, definePluginHost, isApiError, type ProxyTicketSource } from '@sub2api/host'
import { pickBilingualClauses } from '@subhub/plugin-ui'

// The plugin's host handed to register(), and its routes. A failed route is an
// ApiError with a bilingual "English / 中文" message.
export const { setHost, useHost: useGrokBuildHost } = definePluginHost('grok_build')

const api = () => useGrokBuildHost().pluginApi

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

export interface DeviceStartResponse {
  session_id: string
  user_code: string
  verification_uri: string
  verification_uri_complete?: string
  interval: number
  expires_in: number
}

export interface DevicePollResponse extends Partial<AuthorizedAccount> {
  status: 'pending' | 'done' | 'expired' | 'denied'
  interval?: number
  message?: string
}

/** The header that carries the proxy of the account form as a ticket. */
export const PROXY_TICKET_HEADER = 'X-Sub2API-Proxy-Ticket'

async function authorize<T>(path: string, body: object, proxyTicket?: ProxyTicketSource): Promise<T> {
  const ticket = (await proxyTicket?.())?.trim()
  return ticket
    ? api().post<T>(path, body, { headers: { [PROXY_TICKET_HEADER]: ticket } })
    : api().post<T>(path, body)
}

export const startOAuth = (auth: AuthPayload, team: boolean, proxyTicket?: ProxyTicketSource) =>
  authorize<OAuthStartResponse>('/auth/oauth/start', { ...auth, team }, proxyTicket)

export const exchangeOAuth = (auth: AuthPayload, sessionId: string, callbackUrl: string, proxyTicket?: ProxyTicketSource) =>
  authorize<AuthorizedAccount>('/auth/oauth/exchange', { ...auth, session_id: sessionId, callback_url: callbackUrl.trim() }, proxyTicket)

export const startDevice = (auth: AuthPayload, team: boolean, proxyTicket?: ProxyTicketSource) =>
  authorize<DeviceStartResponse>('/auth/device/start', { ...auth, team }, proxyTicket)

export const pollDevice = (auth: AuthPayload, sessionId: string, proxyTicket?: ProxyTicketSource) =>
  authorize<DevicePollResponse>('/auth/device/poll', { ...auth, session_id: sessionId }, proxyTicket)

export const convertSSO = (auth: AuthPayload, ssoToken: string, proxyTicket?: ProxyTicketSource) =>
  authorize<AuthorizedAccount>('/auth/sso/convert', { ...auth, sso_token: ssoToken.trim() }, proxyTicket)

export const verifyAccountKey = (key: string) =>
  api().post<AuthorizedAccount>('/auth/key/verify', { account_api_key: key })

// ------------------------------------------------------------------ Grok Hub

export interface HubTestResponse {
  normalized_url: string
  auth_checked: boolean
  auth_ok: boolean
  total_accounts?: number
  active_accounts?: number
  message: string
}

/** The global settings of Grok Hub, which alone owns them. */
export interface HubRemoteSettings {
  default_base_url: string
  client_version: string
  client_identifier: string
  user_agent: string
  session_pool_size: number
  session_ttl_minutes: number
  proactive_refresh_enabled: boolean
}

export interface HubSettingsResponse {
  configured: boolean
  reachable: boolean
  warning?: string
  settings?: HubRemoteSettings
}

export const testHubConnection = (connection: { hub_base_url: string; hub_api_key: string }) =>
  api().post<HubTestResponse>('/hub/test', connection)
export const fetchHubSettings = () => api().get<HubSettingsResponse>('/hub/settings')
export const saveHubSettings = (settings: HubRemoteSettings) => api().put<HubSettingsResponse>('/hub/settings', settings)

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

// ------------------------------------------------------------------ messages

/**
 * A backend message in the console's current language. Reads the locale
 * reactively: keep the raw message and call this where it is shown.
 */
export function localizeMessage(raw: string): string {
  const { i18n, t } = useGrokBuildHost()
  const clauses = pickBilingualClauses(raw, i18n.locale?.value === 'zh' ? 'zh' : 'en')
  return clauses ? clauses.join(t('errorSeparator')) : raw
}

/** What a failed call, or a message the backend answered, says; else `fallback`. */
export function errorMessage(e: unknown, fallback: string): string {
  if (isApiError(e)) {
    const fields = Object.values(e.fields).filter(Boolean)
    if (fields.length) return fields.map(localizeMessage).join(useGrokBuildHost().t('errorSeparator'))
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
    message: localizeMessage(message),
  }))
  return new ApiError(e.status, {
    code: e.code,
    message: localizeMessage(e.message),
    details: { ...e.details, ...(fields.length ? { fields } : {}) },
  })
}

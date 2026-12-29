export type Timestamp = string | number | null

export interface OverviewStats {
  total_accounts: number
  active: number
  active_sessions: number
  rate_limited: number
  auth_expired: number
  error: number
}

/** The client identity an account or the whole Hub presents; an empty field follows its default. */
export interface ClientIdentity {
  client_version: string
  client_identifier: string
  user_agent: string
}

export interface GrokAccount extends ClientIdentity {
  id: number
  name: string
  auth_type: string
  email: string
  user_id: string
  team_id: string
  plan_type: string
  agent_id: string
  base_url: string
  proxy_display: string
  token_expires_at: Timestamp
  status: string
  status_reason: string
  active_sessions: number
  quota_window_key: string
  quota_used_percent: number | null
  quota_reset_at: Timestamp
  monthly_limit_cents: number | null
  monthly_used_cents: number | null
  prepaid_balance_cents: number | null
  period_start: Timestamp
  period_end: Timestamp
  account_api_key: string
  account_api_key_prefix: string
  total_requests: number
  last_used_at: Timestamp
  last_error: string
  last_error_at: Timestamp
  created_at: Timestamp
  updated_at: Timestamp
}

export interface AccountsQuery {
  page: number
  page_size: number
  search?: string
  status?: string
  plan_type?: string
}

export interface AccountsPage {
  items: GrokAccount[]
  total: number
  page: number
  page_size: number
}

/** Fields every way of adding or re-authorizing an account accepts. */
export interface AuthCommonFields extends Partial<ClientIdentity> {
  name?: string
  proxy_url?: string
  agent_id?: string
  base_url?: string
  /** Re-authorization only: the account that gets the new tokens. */
  account_id?: number
  /** Re-authorization only: drop the saved identity; empty fields alone keep it. */
  clear_client_identity?: boolean
}

export interface OAuthStartPayload extends AuthCommonFields {
  team: boolean
  redirect_uri?: string
}

export interface OAuthStartResponse {
  session_id: string
  authorize_url: string
  redirect_uri: string
}

export interface OAuthExchangePayload extends AuthCommonFields {
  session_id: string
  callback_url: string
}

export interface DeviceStartPayload extends AuthCommonFields {
  team: boolean
}

export interface DeviceStartResponse {
  session_id: string
  verification_url: string
  user_code: string
  interval: number
  expires_in: number
}

export interface DevicePollPayload extends AuthCommonFields {
  session_id: string
}

export interface AuthCompleteResult {
  account: GrokAccount | null
  account_api_key: string
}

export interface DevicePollResponse extends AuthCompleteResult {
  status: 'pending' | 'done' | 'expired' | 'error'
  interval?: number
  message: string
}

export interface SsoConvertPayload extends AuthCommonFields {
  sso_token: string
}

export interface ImportAccountPayload extends AuthCommonFields {
  access_token: string
  refresh_token?: string
  id_token?: string
  /** Unix seconds. */
  expires_at?: number
}

export interface UpdateAccountPayload extends Partial<ClientIdentity> {
  name?: string
  proxy_url?: string
  clear_proxy?: true
  agent_id?: string
  /** Empty follows the global default again. */
  base_url?: string
  clear_client_identity?: true
}

export type TestProtocol = 'responses' | 'chat'

export interface TestAccountPayload {
  model?: string
  protocol?: TestProtocol
  prompt?: string
}

export interface TestAccountResult {
  ok: boolean
  status_code?: number
  latency_ms?: number
  model: string
  response_model: string
  protocol: string
  output_text: string
  input_tokens?: number
  output_tokens?: number
  error_code: string
  message: string
}

/** The saved settings: identity fields hold what the administrator configured, empty follows the built-in default. */
export interface HubSettings extends ClientIdentity {
  default_base_url: string
  session_pool_size: number
  session_ttl_minutes: number
  proactive_refresh_enabled: boolean
  request_compression_enabled: boolean
}

export interface LoadedHubSettings {
  settings: HubSettings
  /** Display only: the identity in effect while the matching field is empty. */
  fallback: ClientIdentity
}

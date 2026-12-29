export type AutoMode = 'inherit' | 'on' | 'off'
export type ThresholdDir = 'gte' | 'lte'
export type AccountStatus = 'active' | 'rate_limited' | 'auth_expired' | 'error' | 'disabled' | string

export interface AdminUser {
  id: number
  username: string
  role: string
}

export interface LoginResponse {
  token: string
  user?: AdminUser
}

export interface OverviewStats {
  total_accounts: number
  active: number
  telemetry_online: number
  rate_limited: number
  auth_expired: number
  error: number
  disabled: number
}

export interface GptAccount {
  id: number
  name: string
  auth_type: string
  email: string
  chatgpt_account_id: string
  plan_type: string
  subscription_active_until: string | null
  subscription_verified_at: string | number | null
  installation_id: string
  originator: string
  user_agent: string
  proxy_display: string
  token_expires_at: string | number | null
  status: AccountStatus
  status_reason: string
  telemetry_online: boolean
  telemetry_sessions: number
  quota_5h_percent: number | null
  quota_5h_reset_at: string | number | null
  quota_7d_percent: number | null
  quota_7d_reset_at: string | number | null
  reset_credits_available: number
  reset_credits_updated_at: string | number | null
  credits_has_credits: boolean
  credits_unlimited: boolean
  credits_balance: string
  auto_reset_mode: AutoMode
  auto_reset_threshold_dir: ThresholdDir | ''
  auto_reset_days: number | null
  auto_credits_mode: AutoMode
  account_api_key: string
  account_api_key_prefix: string
  total_requests: number
  last_used_at: string | null
  last_error: string
  last_error_at: string | null
  created_at: string
  updated_at: string
}

export interface AccountsQuery {
  page: number
  page_size: number
  search?: string
  status?: string
  plan_type?: string
}

export interface AccountsPage {
  items: GptAccount[]
  total: number
  page: number
  page_size: number
}

export interface AuthCommonFields {
  name?: string
  proxy_url?: string
  originator?: string
  user_agent?: string
  account_id?: number
  /** Re-authorization only: drop the saved identity; empty fields alone keep it. */
  clear_client_identity?: boolean
}

export interface OAuthStartResponse {
  session_id: string
  authorize_url: string
}

export interface OAuthExchangePayload extends AuthCommonFields {
  session_id: string
  callback_url: string
}

export interface AuthCompleteResult {
  account: GptAccount | null
  account_api_key: string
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

export interface DevicePollResponse {
  status: 'pending' | 'done' | 'expired' | 'error'
  interval?: number
  message?: string
  account?: GptAccount | null
  account_api_key?: string
}

export interface ImportAccountPayload extends AuthCommonFields {
  access_token: string
  refresh_token?: string
  id_token?: string
}

export interface UpdateAccountPayload {
  name?: string
  proxy_url?: string
  status?: string
  user_agent?: string
  originator?: string
  auto_reset_mode?: AutoMode
  auto_reset_threshold_dir?: ThresholdDir | ''
  auto_reset_days?: number | null
  auto_credits_mode?: AutoMode
}

export interface RotateKeyResult {
  account_api_key: string
  key_prefix: string
}

export type NativeTestTransport = 'auto' | 'ws' | 'http'

export interface TestAccountPayload {
  model?: string
  prompt?: string
  transport?: NativeTestTransport
}

export interface TestAccountResult {
  ok: boolean
  status?: string
  status_code?: number
  transport?: 'ws' | 'http' | 'images_http' | string
  model?: string
  response_model?: string
  latency_ms?: number
  output_text?: string
  input_tokens?: number
  output_tokens?: number
  reasoning_tokens?: number
  error_code?: string
  message?: string
}

export interface ConsumeResetResult {
  outcome: string
  windows_reset: number
  reset_credits_available?: number
  message?: string
}

export interface ManagementApiKey {
  id: number
  name: string
  kind: string
  key_prefix: string
  api_key: string
  status: string
  last_used_at: string | null
  created_at: string
}

export interface CreateApiKeyResult {
  id: number
  name: string
  key_prefix: string
  api_key: string
  created_at: string
}

export interface HubSettings {
  /** Identity the user configured; empty follows the built-in default. */
  originator: string
  user_agent: string
  /** Display only: values in effect while the matching field above is empty. */
  fallback_originator?: string
  fallback_user_agent?: string
  telemetry_enabled: boolean
  native_websocket_enabled: boolean
  ws_max_connections: number
  encrypted_rectify_enabled: boolean
  auto_reset_enabled: boolean
  auto_reset_threshold_dir: ThresholdDir
  auto_reset_days: number
  auto_credits_enabled: boolean
  session_pool_size?: number
  session_ttl_minutes?: number
  turn_pool_size?: number
  turn_ttl_minutes?: number
}

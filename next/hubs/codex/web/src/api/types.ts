import type { DevicePollAnswer } from '@subhub/web-kit'

export type AutoMode = 'inherit' | 'on' | 'off'
export type ThresholdDir = 'gte' | 'lte'
export type AccountStatus = 'active' | 'rate_limited' | 'auth_expired' | 'error' | string

export interface OverviewStats {
  total_accounts: number
  active: number
  telemetry_online: number
  rate_limited: number
  auth_expired: number
  error: number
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
  telemetry_mode: AutoMode
  /** 'proxy', 'global' or an IANA name. */
  timezone: string
  /** Timezone found for the proxy IP; empty while unknown. */
  proxy_timezone: string
  effective_timezone: string
  account_api_key: string
  account_api_key_prefix: string
  total_requests: number
  last_used_at: string | null
  last_error: string
  last_error_at: string | null
  created_at: string
  updated_at: string
}

export interface AuthCommonFields {
  name?: string
  proxy_url?: string
  originator?: string
  user_agent?: string
  telemetry_mode?: AutoMode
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

export interface DevicePollPayload extends AuthCommonFields {
  session_id: string
}

export interface DevicePollResponse extends DevicePollAnswer {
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
  user_agent?: string
  originator?: string
  auto_reset_mode?: AutoMode
  auto_reset_threshold_dir?: ThresholdDir | ''
  auto_reset_days?: number | null
  auto_credits_mode?: AutoMode
  telemetry_mode?: AutoMode
  timezone?: string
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

export interface HubSettings {
  /** Empty: derived from the User-Agent. */
  originator: string
  user_agent: string
  /** 'server' or an IANA name. */
  timezone: string
  /** Display only: the timezone 'server' stands for. */
  server_timezone?: string
  telemetry_enabled: boolean
  native_websocket_enabled: boolean
  ws_max_connections: number
  encrypted_rectify_enabled: boolean
  auto_reset_enabled: boolean
  auto_reset_threshold_dir: ThresholdDir
  auto_reset_days: number
  auto_credits_enabled: boolean
  /** Accounts without a proxy may not connect at all. */
  require_proxy: boolean
  session_pool_size?: number
  session_ttl_minutes?: number
  turn_pool_size?: number
  turn_ttl_minutes?: number
}

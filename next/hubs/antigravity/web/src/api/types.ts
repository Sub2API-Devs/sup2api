export type AccountStatus = 'active' | 'rate_limited' | 'auth_expired' | 'error'

export interface QuotaWindow {
  /** "5h" or "7d". */
  key: string
  used_percent: number | null
  resets_at: string | null
}

export interface ModelQuota {
  model: string
  used_percent: number | null
  resets_at: string | null
}

export interface AccountQuota {
  windows: QuotaWindow[]
  models: ModelQuota[]
  fetched_at: string | null
}

export interface EgressReport {
  ip: string
  country: string
  region: string
  city: string
  timezone: string
  org: string
  /** isp, commercial, idc, rotating or unknown. */
  asn_kind: string
  /** low, medium or high. */
  asn_risk: string
  asn_label: string
  subnet24: string
  /** IDs of the other accounts leaving through the same /24. */
  subnet_peers: number[]
  /** The restricted account that used this IP before, readable; empty when there is none. */
  tainted_by: string
  /** clean, warn or blocked. */
  verdict: string
  warnings: string[]
  checked_at: string | null
}

export interface FamilyGroup {
  reset_at: string | null
  peer_ids: number[]
  peer_emails: string[]
  banned_peer_ids: number[]
  has_banned_peer: boolean
  /** warn or blocked. */
  severity: string
}

export interface HubAccount {
  id: number
  name: string
  auth_type: string
  email: string
  plan_type: string
  plan_label: string
  project_id: string
  key_prefix: string
  has_proxy: boolean
  proxy_display: string
  token_expires_at: string | null
  status: string
  status_reason: string
  ban_code: string
  verify_url: string
  appeal_url: string
  quota: AccountQuota
  /** Null until the exit was checked. */
  egress: EgressReport | null
  family_group: FamilyGroup | null
  session_active: boolean
  total_requests: number
  last_used_at: string | null
  last_error: string
  last_error_at: string | null
}

export interface OverviewStats {
  total_accounts: number
  active: number
  active_sessions: number
  rate_limited: number
  auth_expired: number
  error: number
  verification_required: number
  banned: number
}

export interface AccountsQuery {
  page: number
  page_size: number
  search: string
  status: string
  plan_type: string
}

export interface AccountsPage {
  items: HubAccount[]
  total: number
}

/** What every way of authorizing an account accepts. */
export interface AuthCommonFields {
  name?: string
  proxy_url?: string
  clear_proxy?: boolean
  /** Set when an existing account is authorized again. */
  account_id?: number
}

export interface OAuthStartResponse {
  session_id: string
  authorize_url: string
  redirect_uri: string
  expires_in: number
}

export interface OAuthExchangePayload extends AuthCommonFields {
  session_id: string
  /** The full callback URL or the bare code. */
  callback_url: string
}

export interface ImportAccountPayload extends AuthCommonFields {
  raw_input: string
}

export interface AuthCompleteResult {
  account: HubAccount
  account_api_key: string
}

export interface UpdateAccountPayload {
  name?: string
  proxy_url?: string
  clear_proxy?: boolean
}

export interface TestAccountPayload {
  model: string
  prompt: string
}

export interface TestAccountResult {
  ok: boolean
  status_code: number | null
  transport: string
  model: string
  response_model: string
  latency_ms: number | null
  output_text: string
  input_tokens: number | null
  output_tokens: number | null
  error_code: string
  message: string
  verify_url: string
  appeal_url: string
}

export interface HubSettings {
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

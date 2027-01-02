import type { Money, RateLive } from './common'
import type { AnswerSource, ConversionTrace } from './conversion'

/** Account counts by status (GET /accounts/summary, usage overview `accounts`). */
export interface AccountCounts {
  total: number
  available: number
  auto_disabled: number
  disabled: number
}

export interface UsageLog {
  id: number
  request_id: string
  /** Client's X-Request-Id (truncated to 128 characters), empty when absent (CONTRACTS §14.4). */
  client_request_id?: string | null
  user_id: number
  user_email?: string // assumed
  api_key_id: number
  api_key_name?: string
  client_ip?: string
  user_agent?: string
  node_id?: string
  attempts?: number
  /** The attempts of a request sent upstream more than once, in order (CONTRACTS §98; read with attemptTrail); null when sent once and on rows recorded before it. */
  attempt_trail?: unknown
  group_id: number
  group_name?: string // assumed
  account_id: number | null
  account_name?: string // assumed
  /** Plugin that declares the account type. */
  plugin_key: string
  /** Account type id (within plugin_key). */
  account_type?: string
  /** Platform of the client endpoint. */
  platform: string
  /** Protocol of the client endpoint. */
  protocol: string
  /** Protocol sent upstream; differs from protocol when converted. */
  upstream_protocol?: string
  /** Conversion record (operators only); null when native and nothing was refused. */
  conversion?: ConversionTrace | null
  /** Absent on rows recorded before it. */
  answer_source?: AnswerSource | ''
  /** The key of the plugin that made the request outside the gateway (an account probe, CONTRACTS §163): no user, free; '' for a gateway request. */
  source_plugin?: string
  endpoint: string
  model: string
  upstream_model?: string
  stream: boolean
  status_code: number
  success: boolean
  error_type: string
  error_message?: string
  input_tokens: number
  output_tokens: number
  cache_read_tokens: number
  cache_creation_tokens: number
  cache_creation_1h_tokens?: number
  /** The image share of input_tokens / output_tokens (image endpoints only, CONTRACTS §118). */
  image_input_tokens?: number
  image_output_tokens?: number
  total_cost: Money
  /** The cost at the list price, before the group's rate. */
  standard_cost?: Money
  rate_multiplier?: string | number
  billing_status: string
  billing_mode?: string
  matched_tier?: string
  price_id?: number | null
  expr_hash?: string
  billing_detail?: Record<string, any>
  hook_decisions?: Array<{ plugin_key: string; hook_id: string; decision: string; latency_ms: number; note?: string }>
  anomalies?: Record<string, string>
  sticky_rule?: string
  sticky_hit?: boolean
  latency_ms: number
  first_token_ms?: number
  /** Request start until the body was read (CONTRACTS §63): a large body from a distant client is part of the first token. */
  upload_ms?: number
  ledger_id?: number | null // assumed
  created_at: string
}

export interface UsageSummaryRow {
  key: string
  requests: number
  success?: number
  input_tokens?: number
  output_tokens?: number
  cache_read_tokens?: number
  cache_creation_tokens?: number
  /** Full prompt including cache; null when historical usage semantics are unknown. */
  prompt_tokens?: number | null
  total_cost: Money
  /** group_by=ip: the newest request from the address. */
  last_at?: string
  /** group_by=user: the user's email. */
  user_email?: string
  /** group_by=account in the account view (CONTRACTS §103.5): the account's name. */
  account_name?: string
  /** Rows carrying an observability marker (CONTRACTS §25.4). */
  anomalies?: number
  /** Rows billed at a plugin's estimate, and what they contribute to total_cost. */
  estimated?: number
  estimated_cost?: Money
  /** input + output + cache read + cache write (CONTRACTS §66). */
  total_tokens?: number
  /** Cost before the group multiplier. */
  standard_cost?: Money
  /** Averages over the successful requests that report a time. */
  latency_ms_avg?: number
  first_token_ms_avg?: number
}

/** One window of GET /me/usage/overview (CONTRACTS §66). */
export interface UsageTotals {
  requests: number
  success: number
  input_tokens: number
  output_tokens: number
  cache_read_tokens: number
  cache_creation_tokens: number
  prompt_tokens: number | null
  total_cost: Money
  standard_cost: Money
  latency_ms_avg: number
  first_token_ms_avg: number
}

/** GET /me/usage/overview and GET /usage/overview: the dashboard's figures in one answer. */
export interface UsageOverview {
  tz: string
  today: UsageTotals
  yesterday: UsageTotals
  last_30d: UsageTotals
  last_5m: { requests: number; tokens: number }
  /** The caller's use now, or the whole site's in the operator view; absent when the counters cannot be read. */
  live?: RateLive
  /** The caller's keys (self view only). */
  api_keys?: { total: number; active: number }
  /** Operator view with user:read. */
  users?: { total: number; new_today: number; active_today: number }
  /** Operator view with account:read. */
  accounts?: AccountCounts
}

/** GET /usage/live: the whole site's use now; `live` is absent when the counters cannot be read. */
export interface UsageLive {
  live?: RateLive
}

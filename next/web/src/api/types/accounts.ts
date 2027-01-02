import type { QuotaSnapshot } from './accountTests'
import type { AccountServedProtocol, ModelLimit, ModelProtocolRule, ModelRateUsage } from './accountTypes'
import type { LText, Money } from './common'
import type { ConversionLossPolicy } from './conversion'
import type { EnvironmentValues } from './system'

/** Usage of an account over some time (CONTRACTS §73); money as decimal strings in USD. */
export interface AccountUsageFigures {
  /** Charged, after the group multiplier. */
  cost: string
  /** Before the group multiplier ("raw ratio"). */
  raw_cost: string
  requests: number
  tokens: number
}

export type UsageLimitPeriod = 'hour' | 'day' | 'week' | 'month' | 'none'

/** The usage limit of an account and what its current period used, in the limit's basis. */
export interface AccountUsageLimitState {
  amount: string
  used: string
  period: UsageLimitPeriod
  period_count: number
  window_start: string | null
  /** When the period resets; null for a lifetime limit ("none"). */
  window_end: string | null
  /** Released by hand in this period: the limit does not disable the account again until the next one. */
  waived: boolean
}

/** Account.usage: the core's usage record of the account (CONTRACTS §73). */
export interface AccountUsage {
  /** Usage counts at the raw ratio: the main figure is raw_cost. */
  raw_cost_accounting: boolean
  total: AccountUsageFigures
  /** Since midnight in the request's ?tz= (default UTC). */
  today: AccountUsageFigures
  /** Null when no usage limit is on. */
  limit: AccountUsageLimitState | null
  /** The account is auto-disabled by its usage limit. */
  limit_disabled: boolean
}

/** One row of GET /accounts/:id/rate-models (CONTRACTS §68.7); no model on the account's own row. */
export interface AccountRateFigures {
  model?: string
  in_use: number
  rpm: number
  tpm: number
  /** Throughput tokens today. */
  tpd: number
  sessions: number
}

/** GET /accounts/:id/rate-models: the account's figures, then each client model's, the busiest first. */
export interface AccountRateModels {
  total: AccountRateFigures
  models: AccountRateFigures[]
}

/** GET /accounts/:id/usage: the details behind the usage cell. */
export interface AccountUsageDetail {
  raw_cost_accounting: boolean
  today: AccountUsageFigures
  last_7_days: AccountUsageFigures
  last_30_days: AccountUsageFigures
  total: AccountUsageFigures
  limit: AccountUsageLimitState | null
}

/** GET/PUT /accounts/:id/usage-limit (CONTRACTS §73). */
export interface AccountUsageLimit {
  raw_cost_accounting: boolean
  enabled: boolean
  amount: string
  period: UsageLimitPeriod
  period_count: number
  /** Periods are counted from here (whole hours, from 2000 up to 2100); null = 2024-01-01 00:00 in `timezone`. */
  anchor: string | null
  /** IANA time zone of the periods' boundaries ("" while never saved); the console saves the browser's. */
  timezone: string
  /** Whether the account ever saved a limit (sent by GET; ignored by PUT). */
  configured?: boolean
}

/** Success-rate figure of an account (CONTRACTS §73.1): the upstream's 400s, cancellations and local failures are not failures. */
export interface AccountOutcomes {
  success: number
  failed: number
}

export interface Account {
  id: number
  name: string
  /** Plugin that declares the account type. */
  plugin_key: string
  type: string
  type_label?: LText
  group_ids: number[]
  groups?: Array<{ id: number; name: string }>
  proxy_id: number | null
  priority: number
  /** Weighted random order inside one priority (1–1000, default 1, CONTRACTS §18.1). */
  weight: number
  max_concurrency: number
  schedulable: boolean
  /** Lets the gateway disable the account on credential or quota failures; off only cools it down (CONTRACTS §42). */
  auto_disable: boolean
  /** Models this account can serve; empty = all models. */
  models: string[]
  /** Client model -> upstream model, rewritten before the plugin builds the request. */
  model_mapping: Record<string, string>
  /** 0 = unlimited. */
  rpm_limit: number
  tpm_limit: number
  /** Session cap: sessions active within spm_window_seconds by sticky session key, 0 = unlimited (CONTRACTS §71). */
  spm_limit: number
  /** Window of spm_limit in seconds, 60–86400; absent = 60. */
  spm_window_seconds?: number
  /** Protocols of the account type's own platforms the account serves; null = all of them (DESIGN-2026-11-17-PROTOCOL-BINDING §3.1). */
  protocols?: string[] | null
  /** Protocols the type does not declare, opened through a conversion for every model without a rule; never null from the server. */
  extra_protocols?: string[]
  /** Protocols per model list, conversions included; a model in no entry is served on the account's own protocols only (§3.2). */
  model_protocols?: ModelProtocolRule[]
  /** Read-only, GET /accounts/:id: what the account serves now. */
  served_protocols?: AccountServedProtocol[]
  /** Limits of lists of client models on top of the account's own (CONTRACTS §68). */
  model_limits?: ModelLimit[]
  /** The account layer of the environment variables (CONTRACTS §74.3). */
  environment?: EnvironmentValues
  /** Client headers copied onto upstream requests: "*", "regex:<pattern>" or header names (CONTRACTS §81). */
  header_passthrough?: string[]
  /** Request parameter override in new-api's param_override format (CONTRACTS §84); null when unset. */
  param_override?: Record<string, unknown> | null
  /** Request header override in new-api's channel header_override format (CONTRACTS §108); null when unset. */
  header_override?: Record<string, string> | null
  /** Loss policy for converted requests; null inherits the group's. */
  conversion_loss_policy?: ConversionLossPolicy | null
  /** Read-only usage of the last 60 seconds, sessions within each layer's spm_window_seconds (0 when Redis is unavailable), with one entry per model list. */
  rate_usage?: { rpm: number; tpm: number; sessions?: number; models?: ModelRateUsage[] }
  /** Successful requests and failed attempts of the last minute (CONTRACTS §73); null when unavailable. */
  outcomes?: AccountOutcomes | null
  /** The core's usage record and usage limit (CONTRACTS §73); null when unavailable. */
  usage?: AccountUsage | null
  status: string
  status_reason?: string
  /** An administrator disabled the account: its creator cannot enable it or reset its status. */
  admin_locked?: boolean
  auto_disabled_until?: string | null
  credentials?: Record<string, unknown>
  settings?: { locale?: string; timezone?: string; [key: string]: unknown }
  in_use?: number
  /** Requests queueing for a free slot of the account. */
  waiting?: number
  cooldown_until?: string | null
  cooldown_reason?: string // assumed
  orphaned?: boolean
  /** The user the account belongs to (所属, CONTRACTS §103.4): own and team scopes go by it; null for a system account. */
  owner_id?: number | null
  /** Email of the owner, kept after the user was deleted. */
  owner_email?: string | null
  /** Who created the account, shown only: never changes and decides nothing. */
  created_by?: number | null
  /** Email of the creator, kept after the user was deleted. */
  created_by_email?: string | null
  last_used_at?: string | null
  created_at?: string
  /**
   * Only in the create / update responses (CONTRACTS §21.4): true when the
   * proxy_url of the request created a new proxy instead of reusing one.
   */
  proxy_created?: boolean
  /**
   * Subscription quota windows (5h / 7d / ...) of the account, from the list
   * endpoint; null for types without plan limits (API keys) — nothing is shown.
   */
  quota?: QuotaSnapshot | null
  /**
   * Credential refresh state (CONTRACTS §48); null for types whose
   * credentials do not expire. The core renews them before they expire.
   */
  refresh?: AccountRefresh | null
  /** Outcome of the latest test of the account (any model); null when never tested. */
  last_test?: AccountLastTest | null
  /** Balance of the account (CONTRACTS §52); absent when the type does not support balance. */
  balance?: AccountBalance | null
}

/** Latest test of an account, kept on the account (POST /accounts/:id/test). */
export interface AccountLastTest {
  status?: number
  error_code?: string
  error_source?: string
  at: string
  ok: boolean
  latency_ms: number
  model: string
  /** Protocol the test used (CONTRACTS §122); absent for older tests. */
  protocol?: string
  message: string
}


/** Credential refresh state of an account (CONTRACTS §48). */
export interface AccountRefresh {
  /** Expiry read from the credentials at the last attempt. */
  expires_at: string | null
  last_attempt_at: string | null
  last_success_at: string | null
  /** '' ok, 'auth_rejected' (authorize the account again), 'transient' (retried automatically). */
  error_type: '' | 'auth_rejected' | 'transient'
  error: string
}

/**
 * Balance of an account (CONTRACTS §52.5), read through its plugin. Only for
 * account types that declare one; shown only, never acted on.
 */
export interface AccountBalance {
  /** Always true: the account type reads balances. */
  supported: boolean
  /** Decimal amount of the last successful read (e.g. "1.230000"); absent before one and when unlimited. */
  amount?: Money
  /** The unit the upstream gave with amount, as it gave it (e.g. "USD", any text); absent when it gave none. Never converted. */
  currency?: string
  /** The upstream reports no limit for this account. */
  unlimited?: boolean
  /** When the last successful read happened; absent before one. */
  updated_at?: string
  /** Why the last read failed ("auth_rejected: …" or "transient: …"), cleared by a successful one. */
  error?: string
  /** When the last read failed. */
  error_at?: string
}

/** Answer of POST /accounts/:id/refresh-credentials. */
export interface CredentialRefreshOutcome {
  refreshed: boolean
  /** Why nothing was attempted, e.g. 'in_progress' or 'changed'. */
  skipped?: string
  error_type?: '' | 'auth_rejected' | 'transient'
  error?: string
  refresh: AccountRefresh
}

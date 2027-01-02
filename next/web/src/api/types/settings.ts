import type { Money } from './common'

export interface BillingSettings {
	pre_consume_tokens: number
  min_balance: Money
  big_cost_warning_usd: Money
  /** Default overdraft limit in USD (CONTRACTS §25.8): how far below min_balance a user may be admitted, unless the user sets overdraft_limit. 0–1000000, at most 8 decimals (default "0"). */
  max_overdraft_per_user: Money
  /** What a request pays when its client hangs up mid-answer (CONTRACTS §25.8). */
  client_disconnect_policy: 'precharge' | 'continue' | 'free'
}

/** GET/PUT /settings/gateway (CONTRACTS §8, §14.4). */
export interface GatewaySettings {
  /** Attempts per request incl. failover, 1–10 (default 3). */
  max_attempts: number
  /** Timeout of one plugin ClassifyError call for a failed upstream request (and of the core's client-disconnect policy lookup); a plugin's work while forwarding is not timed. 100–30000 ms (default 2000). */
  platform_call_timeout_ms: number
  /** Default hook timeout when the manifest sets none, 50–2000 ms (default 300). */
  default_hook_timeout_ms: number
  /** Timeout of the per-request platform RPCs before scheduling that are not hooks (ResolveModel, EstimateUsage for the admission estimate), 50–2000 ms (default 300). */
  platform_hotpath_timeout_ms: number
  /** Requests that may queue for a session's bound account when it is full, 0–10000 (default 8); 0 turns this queue off. */
  queue_sticky_max_waiting: number
  /** Longest wait in that queue, 0–600 s (default 120). */
  queue_sticky_wait_seconds: number
  /** Requests that may queue for an account when all candidates are full, 0–10000 (default 0, off); 0 turns this queue off. */
  queue_fallback_max_waiting: number
  /** Longest wait in that queue, 0–600 s (default 0, off). */
  queue_fallback_wait_seconds: number
  /** Built-in parameter override of Anthropic accounts: max_tokens of a request without one. */
  claude_max_tokens: ClaudeMaxTokensRule
  /** Size cap of one http(s) media file downloaded for Gemini, 1–1024 MB (default 64). */
  media_download_max_mb: number
  /** Largest client request body and WebSocket message, 1–1024 MB (default 256); the only limit on one request. */
  max_request_body_mb: number
  /** Total bytes of the client request bodies in progress at once on one node (not process memory), 0–65536 MB; 0 = no limit (default). A request beyond it gets 503. */
  max_inflight_body_mb: number
  /** Longest silence of a plugin writing an answer; 0 = no limit (default), else 1000–3600000 ms. */
  plugin_answer_idle_timeout_ms?: number
  /** Timeout of one call to a plugin converter; 0 = no limit (default), else 1000–3600000 ms. */
  converter_call_timeout_ms?: number
}

/** The two time limits of plugin answers and converters: 0, or a value within GATEWAY_TIMEOUT_RANGE. */
export type GatewayTimeoutSetting = 'plugin_answer_idle_timeout_ms' | 'converter_call_timeout_ms'
export const GATEWAY_TIMEOUT_RANGE: [number, number] = [1000, 3_600_000]

/**
 * Off (default), only a request converted to Anthropic gets max_tokens when the
 * client sets none (8192). On, every request to an anthropic.messages account
 * without max_tokens gets models[client model] ?? models.default, before the
 * account's own overrides; without "default" other models get none.
 */
export interface ClaudeMaxTokensRule {
  enabled: boolean
  /** Client model name -> max_tokens; kept while off. */
  models: Record<string, number>
}

/** The numeric gateway settings (one value each). */
export type GatewayNumberSetting = Exclude<keyof GatewaySettings, 'claude_max_tokens' | GatewayTimeoutSetting>

/** Core load balancing of new sessions within a tier (GET/PUT /settings/scheduling, CONTRACTS §89). */
export interface SchedulingSettings {
  /** The usage both the traffic balance and the limit load are computed on. */
  metric: 'rpm' | 'concurrency' | 'tpm' | 'sessions'
  /** Lower the weight as the metric nears the account's limit. */
  limit_load: boolean
  /** Balance by the request's model: the traffic balance compares that model's own usage; with limit_load, also count the model list holding it. */
  model_limits: boolean
}

/** Limits of claude_max_tokens.models, mirrored from the server; `fallback` is the value of a converted request without one. */
export const CLAUDE_MAX_TOKENS = { fallbackKey: 'default', fallback: 8192, min: 1, max: 1048576, models: 100, nameLength: 200 } as const

/** Validation ranges of GatewaySettings, mirrored from the server. */
export const GATEWAY_SETTINGS_RANGES: Record<GatewayNumberSetting, [number, number]> = {
  max_attempts: [1, 10],
  platform_call_timeout_ms: [100, 30000],
  default_hook_timeout_ms: [50, 2000],
  platform_hotpath_timeout_ms: [50, 2000],
  queue_sticky_max_waiting: [0, 10000],
  queue_sticky_wait_seconds: [0, 600],
  queue_fallback_max_waiting: [0, 10000],
  queue_fallback_wait_seconds: [0, 600],
  media_download_max_mb: [1, 1024],
  max_request_body_mb: [1, 1024],
  max_inflight_body_mb: [0, 65536]
}

// ------------------------------------------------------------------ sticky

// Built-in rules come with the core; plugins take no part in sticky sessions.
export interface StickyRule {
  id: number
  name: string
  source: 'builtin' | 'admin'
  enabled: boolean
  priority: number
  match: { protocols?: string[]; models?: string[]; user_agent_contains?: string[] }
  key_sources: Array<{ type: 'body' | 'header' | 'api_key' | 'user'; path?: string; name?: string }>
  value_regex: string
  ttl_seconds: number
  key_includes: string[]
  on_failure: 'failover' | 'stick'
  // Client headers a matching request forwards upstream ("*", "regex:…" or names).
  pass_headers?: string[]
  // A built-in rule whose definition an administrator edited; upgrades keep it.
  customized?: boolean
}

export interface StickyStats {
  rule: string
  hits: number
  misses: number
  rebinds: number
}

export interface StickySettings {
  failure_policy_managed?: boolean
  enabled: boolean
  default_ttl_seconds: number
  keep_on_account_disabled: boolean
}

/** Upstream verdict of one quota window ("" = not reported). */
export type QuotaWindowStatus = 'allowed' | 'allowed_warning' | 'rejected' | ''

/** One rolling plan window of a subscription account. */
export interface QuotaWindow {
  /** "5h", "7d", "7d_sonnet", "7d_fable"; unknown keys are shown as they are. */
  key: string
  label?: Record<string, string>
  short_label?: Record<string, string>
  /** Used share in percent (0–100, may exceed 100). */
  utilization: number
  utilization_unknown?: boolean
  resets_at: string | null
  expired?: boolean
  status: QuotaWindowStatus
}

/**
 * Quota of a subscription account (GET /accounts/:id/quota, `quota` of a list
 * row). `passive` comes from response headers of served requests, `active`
 * from an explicit upstream query (force refresh, at most every 30 s).
 */
export interface QuotaSnapshot {
  supported: boolean
  source: 'passive' | 'active' | ''
  updated_at: string | null
  /** Last query error; the windows then hold the previous values. */
  error: string
  windows: QuotaWindow[]
  next_check_at?: string | null
  refresh_status?: 'pending' | 'ready' | 'error'
}

/** Token counters the plugin reported for the probe request (all optional). */
export interface AccountTestUsage {
  input_tokens?: number
  output_tokens?: number
  cache_read_tokens?: number
  cache_creation_tokens?: number
}

export interface AccountTestResult {
  response_headers?: Record<string, string>
  error_code?: string
  error_source?: string
  ok: boolean
  status: number
  latency_ms: number
  /** Transport error or failure summary. */
  message?: string
  /** Model actually requested, as reported by the plugin (may differ from the input). */
  model?: string
  /** The model the caller asked for (before the account's model mapping); '' for the plugin default. */
  requested_model?: string
  /**
   * Protocol the plugin tested (CONTRACTS §122): the first of the account's
   * protocols for the model it has a test for; an image generation only when
   * a model was named.
   */
  protocol?: string
  /** Upstream address: scheme://host + path (the server strips the query). */
  upstream?: string
  /** Snippet of the upstream response, present on success and failure (~4 KiB max). */
  body?: string
  usage?: AccountTestUsage
  /** Failure cause classified by the plugin. */
  reason?: string
  /**
   * The account effect the plugin would suggest ('cooldown' | 'disable' | '').
   * A diagnosis only: a test never cools down or disables the account.
   */
  effect?: string
  /**
   * Findings that do not fail the test but mean client calls would still
   * fail (CONTRACTS §122.5), such as `model_price_not_configured`.
   */
  warnings?: AccountTestWarning[]
}

export interface AccountTestWarning {
  code: string
  message: string
  details?: Record<string, unknown>
}

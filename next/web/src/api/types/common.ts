export type LText = string | Record<string, string>

/** Money is a decimal string ("12.34000000"). */
export type Money = string

/** Rate caps set on an API key or a user; 0 = unlimited (CONTRACTS §60). */
export interface RateLimits {
  rpm_limit: number
  tpm_limit: number
  max_concurrency: number
}

/** Current use across the nodes: the last minute's requests and tokens, requests in flight. */
export interface RateLive {
  rpm: number
  tpm: number
  concurrency: number
}

/** What carries rate caps and their use; the server leaves `live` out when it cannot read the counters. */
export interface RateLimited extends Partial<RateLimits> {
  live?: RateLive
}

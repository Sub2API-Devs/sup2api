import type { LText } from './common'

// ------------------------------------------------------------------ platforms (CONTRACTS §13)

/** A gateway endpoint declared by a platform. */
export interface PlatformEndpoint {
  id?: string
  method: string
  /** Path pattern; segments may be ":param" or ":param:suffix". */
  path: string
  protocol: string
  /** usage: billed by usage; free: not billed (e.g. count_tokens). */
  billing: 'usage' | 'free' | string
}

/**
 * A platform: built into the core (anthropic, openai, gemini) or declared by
 * an enabled plugin. Endpoints belong to exactly one platform. As listed by
 * GET /me/platforms (CONTRACTS §14.1): every platform available now; any
 * logged-in user may read it.
 */
export interface Platform {
  id: string
  label: LText
  builtin: boolean
  endpoints: PlatformEndpoint[]
}

export interface Proxy {
  id: number
  name: string
  protocol: 'http' | 'https' | 'socks5' | 'socks5h'
  host: string
  port: number
  username: string
  /** The plain-text password is never returned (CONTRACTS §15.4); has_password tells whether one is stored and password_masked holds an irreversible partial mask. */
  has_password?: boolean
  password_masked?: string
  status: string
  account_count?: number
  /** Owner (CONTRACTS §21.2); null for legacy rows, which only all-level keys can see. */
  created_by?: number | null
  /** Email of the owner, kept after the user was deleted. */
  created_by_email?: string | null
  created_at?: string
  updated_at?: string
  real_ip?: string | null
  real_ip_updated_at?: string | null
}

export interface ProxyTestResult {
  ok: boolean
  latency_ms?: number
  ip?: string
  message?: string
}

/** The exit IP's location (GET /proxies/:id/location, POST /proxies/probe). */
export interface ProxyLocation {
  ip: string
  country_code: string
  timezone: string
}

export interface ProxyProbeAttempt {
  protocol: 'http' | 'https' | 'socks5' | 'socks5h'
  ok: boolean
  status?: number
  latency_ms: number
  message?: string
}

export interface ProxyProbeResult {
  ok: boolean
  protocol?: 'http' | 'https' | 'socks5' | 'socks5h'
  proxy_url?: string
  ip?: string
  latency_ms?: number
  location?: ProxyLocation
  attempts: ProxyProbeAttempt[]
  proxy_id?: number
  proxy_created: boolean
}

/** `edge_blocked`: the proxy works, the upstream's Cloudflare / WAF turned its exit IP away. */
export type ProxyTestVerdict = 'reachable' | 'edge_blocked' | 'proxy_error' | 'upstream_error' | 'invalid_proxy'

/** POST /account-types/:plugin_key/:type/proxy/test: from the core's own probe or the type's plugin. */
export interface AccountProxyTestResult {
  ok: boolean
  verdict: ProxyTestVerdict
  protocol?: ProxyProbeAttempt['protocol']
  /** Returned only when a scheme-less pasted proxy_url connected on a detected protocol. */
  proxy_url?: string
  proxy_display?: string
  target?: string
  /** What ran the test. */
  via?: string
  ip?: string
  location?: ProxyLocation | null
  status_code?: number
  latency_ms: number
  error_code?: string
  message?: string
}

export interface AdminUser {
  id: number
  username: string
  role: string
}

export interface LoginResponse {
  token: string
  user?: AdminUser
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

/** What a proxy test found: the upstream answered, its WAF challenged the exit IP, or what else went wrong. */
export type ProxyTestVerdict = 'reachable' | 'edge_blocked' | 'proxy_error' | 'upstream_error' | 'invalid_proxy'

/** A candidate address, or else the proxy saved for an account. */
export interface ProxyTestInput {
  proxy_url?: string
  account_id?: number
}

export interface ProxyTestResult {
  ok: boolean
  verdict: ProxyTestVerdict
  hub?: string
  helper?: string
  target?: string
  proxy_display?: string
  status_code?: number
  latency_ms: number
  error_code?: string
  message?: string
}

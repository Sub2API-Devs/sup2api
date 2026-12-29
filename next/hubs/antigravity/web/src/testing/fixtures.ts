import { vi } from 'vitest'

/** An account as the Hub reports it (documentation addresses and example names only). */
export const accountDto = (fields: Record<string, unknown> = {}): Record<string, unknown> => ({
  id: 1,
  account_id: 1,
  name: 'acc-1',
  auth_type: 'google_oauth',
  email: 'user@example.com',
  plan_type: 'g1-ultra-tier',
  plan_label: 'Google AI Ultra',
  project_id: 'cloud-comp-123',
  key_prefix: 'agh_ak_xxxx...',
  has_proxy: true,
  proxy_display: 'socks5h://***:***@198.51.100.10:1080',
  status: 'active',
  status_reason: '',
  ban_code: '',
  verify_url: '',
  appeal_url: '',
  quota: {
    windows: [
      { key: '5h', used_percent: 12.5, resets_at: '2099-12-29T18:00:00Z' },
      { key: '7d', used_percent: 30, resets_at: '2099-01-05T00:00:00Z' }
    ],
    models: [{ model: 'gemini-4-carbon-high', used_percent: 97, resets_at: '2099-12-29T18:00:00Z' }],
    fetched_at: '2026-12-29T14:00:00Z'
  },
  egress: egressDto(),
  family_group: null,
  session_active: false,
  total_requests: 42,
  last_used_at: '2026-12-29T14:00:00Z',
  last_error: '',
  last_error_at: null,
  ...fields
})

export const egressDto = (fields: Record<string, unknown> = {}): Record<string, unknown> => ({
  ip: '198.51.100.25',
  country: 'US',
  region: 'California',
  city: 'Los Angeles',
  timezone: 'America/Los_Angeles',
  org: 'AS64500 Example Broadband',
  asn_kind: 'isp',
  asn_risk: 'low',
  asn_label: 'Residential ISP / 原生住宅宽带',
  subnet24: '198.51.100.0/24',
  subnet_peers: [],
  tainted_by: '',
  verdict: 'clean',
  warnings: null,
  checked_at: '2026-12-29T14:00:00Z',
  ...fields
})

export const settingsDto = (fields: Record<string, unknown> = {}): Record<string, unknown> => ({
  upstream_engine: 'auto',
  agy_bin: '/usr/local/bin/agy',
  upstream_base_url: 'https://upstream.example.com',
  fallback_project_id: 'example-project',
  client_persona: 'cli',
  client_version: '1.6.0',
  utls_profile: 'golang',
  utls_http2: false,
  session_idle_timeout_sec: 900,
  max_active_sessions: 0,
  session_recycle_turns: 250,
  require_proxy: false,
  verify_egress_on_login: false,
  block_datacenter_asn: false,
  block_same_subnet24: false,
  block_tainted_ip: false,
  block_shared_egress: false,
  high_risk_proxy_hosts: ['proxy.example.com'],
  egress_check_url: 'https://check.example.com/json',
  quota_gate_enabled: true,
  min_remaining_fraction: 0,
  block_banned_family_group: true,
  normalize_requests: true,
  strip_billing_headers: true,
  gzip_request_min_bytes: 0,
  ...fields
})

export interface Call {
  method: string
  path: string
  query: Record<string, string>
  body: unknown
}

type Answer = unknown | ((call: Call) => unknown)

/** Thrown by an answer to fail the request. */
export class HttpFailure {
  constructor(
    readonly status: number,
    readonly code: string,
    readonly message: string
  ) {}
}

/** Answers fetch from a table of "METHOD /path" and records the calls; an unknown request gets a 404. */
export function mockHub(answers: Record<string, Answer>): Call[] {
  const calls: Call[] = []
  const reply = (status: number, body: unknown) => new Response(JSON.stringify(body), { status })
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const url = new URL(String(input), 'http://hub.test')
    const call: Call = {
      method: init?.method ?? 'GET',
      path: url.pathname,
      query: Object.fromEntries(url.searchParams),
      body: init?.body ? JSON.parse(String(init.body)) : undefined
    }
    calls.push(call)
    const key = `${call.method} ${call.path}`
    if (!(key in answers)) return reply(404, { error: { code: 'not_found', message: `no answer for ${key}` } })
    try {
      const answer = answers[key]
      return reply(200, { data: typeof answer === 'function' ? await answer(call) : answer })
    } catch (err) {
      if (err instanceof HttpFailure) return reply(err.status, { error: { code: err.code, message: err.message } })
      throw err
    }
  })
  return calls
}

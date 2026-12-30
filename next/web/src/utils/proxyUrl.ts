// Client-side parse of a proxy URL "scheme://user:pass@host:port", mirroring
// core proxy.ParseURL (CONTRACTS §21.4). The server is authoritative: the
// account editor only uses this for a shape hint, the proxies form to fill
// its fields.

export type ProxyProtocol = 'http' | 'https' | 'socks5' | 'socks5h'

export interface ProxySpec {
  protocol: ProxyProtocol
  host: string
  port: number
  username: string
  password: string
}

export type ProxyURLError = 'scheme' | 'host' | 'port' | 'extra' | 'invalid'

export type ProxyURLResult = { ok: true; spec: ProxySpec } | { ok: false; error: ProxyURLError }

const SCHEMES: Record<string, ProxyProtocol> = { http: 'http', https: 'https', socks5: 'socks5', socks5h: 'socks5h' }

/** True when `raw` looks like "scheme://..." at all (used to decide whether to hint). */
export function looksLikeProxyURL(raw: string): boolean {
  return /^[a-z0-9+.-]+:\/\//i.test(raw.trim())
}

export function parseProxyURL(raw: string): ProxyURLResult {
  const s = raw.trim()
  const m = /^([a-z0-9+.-]+):\/\//i.exec(s)
  if (!m) return { ok: false, error: 'scheme' }
  const protocol = SCHEMES[m[1].toLowerCase()]
  if (!protocol) return { ok: false, error: 'scheme' }
  let u: URL
  try {
    // The URL parser knows the default port of http(s) only; parse under a
    // neutral scheme so the port is always explicit.
    u = new URL('proxy-url://' + s.slice(m[0].length))
  } catch {
    return { ok: false, error: 'invalid' }
  }
  if ((u.pathname && u.pathname !== '/') || u.search || u.hash) return { ok: false, error: 'extra' }
  // Hostname() of an IPv6 literal keeps the brackets in the URL API.
  const host = u.hostname.replace(/^\[(.*)\]$/, '$1')
  if (!host) return { ok: false, error: 'host' }
  const port = Number(u.port)
  if (!u.port || !Number.isInteger(port) || port < 1 || port > 65535) return { ok: false, error: 'port' }
  return {
    ok: true,
    spec: { protocol, host, port, username: decode(u.username), password: decode(u.password) }
  }
}

/** The protocols a proxy pasted without one is tried in, in this order (core proxy.probeProtocols). */
const PROBE_PROTOCOLS: ProxyProtocol[] = ['socks5', 'http', 'https']

/**
 * The proxy URLs a pasted proxy may mean: the text itself with a scheme;
 * without one "host:port:user:pass", "user:pass@host:port" and "host:port"
 * in each protocol (mirrors core proxy.probeCandidates). Text of another
 * shape is returned as it is for the server to refuse.
 */
export function proxyURLCandidates(raw: string): string[] {
  const text = raw.trim()
  if (!text) return []
  if (looksLikeProxyURL(text)) return [text]
  const at = text.lastIndexOf('@')
  const [host, port, ...rest] = (at >= 0 ? text.slice(at + 1) : text).split(':')
  const auth = at >= 0 ? text.slice(0, at) : rest.join(':')
  const shaped = !!host && /^\d+$/.test(port ?? '') && (at >= 0 ? !rest.length : rest.length !== 1)
  if (!shaped) return [text]
  const colon = auth.indexOf(':')
  const [user, pass] = colon < 0 ? [auth, ''] : [auth.slice(0, colon), auth.slice(colon + 1)]
  const userinfo = auth ? `${encodeURIComponent(user)}:${encodeURIComponent(pass)}@` : ''
  return PROBE_PROTOCOLS.map((protocol) => `${protocol}://${userinfo}${host}:${port}`)
}

function decode(s: string): string {
  try {
    return decodeURIComponent(s)
  } catch {
    return s
  }
}

export const PROXY_PASSWORD_MASK = '****'

function escapeUserinfo(value: string, keepMask = false): string {
  if (keepMask) {
    const idx = value.indexOf(PROXY_PASSWORD_MASK)
    if (idx >= 0) {
      return (
        encodeURIComponent(value.slice(0, idx)) +
        PROXY_PASSWORD_MASK +
        encodeURIComponent(value.slice(idx + PROXY_PASSWORD_MASK.length))
      )
    }
  }
  return encodeURIComponent(value)
}

/**
 * Formats a stored proxy as a display URL (protocol://[user[:maskedPass]@]host:port),
 * omitting userinfo altogether when neither username nor password is present.
 */
export function formatProxyDisplayURL(p: {
  protocol: string
  host: string
  port: number
  username?: string | null
  has_password?: boolean
  password_masked?: string | null
}): string {
  const hostPort = p.host.includes(':') ? `[${p.host}]:${p.port}` : `${p.host}:${p.port}`
  const user = p.username || ''
  const pass = p.password_masked || (p.has_password ? PROXY_PASSWORD_MASK : '')
  if (!user && !pass) return `${p.protocol}://${hostPort}`
  const userEnc = escapeUserinfo(user)
  if (!pass) return `${p.protocol}://${userEnc}@${hostPort}`
  return `${p.protocol}://${userEnc}:${escapeUserinfo(pass, true)}@${hostPort}`
}

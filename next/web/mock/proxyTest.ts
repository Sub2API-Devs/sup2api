// The account editor's proxy test (POST
// /account-types/:plugin_key/:type/proxy/test): the core's own probe, or the
// upstream test of a type whose plugin overrides it. The host picks the
// outcome: "waf" is turned away by the upstream, "bad" and "eu." do not connect.
import { on } from './router'
import { invalid } from './common'
import { proxies, validateProxyURL } from './proxies'

/** Plugins that test the proxy against their own upstream, and what they reach. */
const OVERRIDES: Record<string, { target: string; via: string }> = {
  codex: { target: 'https://chatgpt.com/backend-api/codex/models', via: 'codex-cli' },
  grok_build: { target: 'https://cli-chat-proxy.grok.com/v1/models', via: 'grok-cli' }
}

/** "host:port", "host:port:user:pass" or "user:pass@host:port" as a socks5 URL (the first protocol the core tries). */
function withScheme(raw: string): string {
  if (/^[a-z0-9+.-]+:\/\//i.test(raw)) return raw
  if (raw.includes('@')) return `socks5://${raw}`
  const [host, port, user, ...pass] = raw.split(':')
  const auth = user === undefined ? '' : `${encodeURIComponent(user)}:${encodeURIComponent(pass.join(':'))}@`
  return `socks5://${auth}${host}:${port}`
}

function outcome(plugin: string, host: string) {
  const latency_ms = Math.round(80 + Math.random() * 300)
  if (/bad|^eu\./.test(host)) return { ok: false, verdict: 'proxy_error', latency_ms, error_code: 'proxy_connect_failed', message: 'cannot connect to the proxy / 无法连接代理' }
  const override = OVERRIDES[plugin]
  if (!override) {
    return { ok: true, verdict: 'reachable', latency_ms, status_code: 200, target: 'https://api.ipify.org', ip: '198.51.100.7', location: { ip: '198.51.100.7', country_code: 'US', timezone: 'America/Los_Angeles' } }
  }
  if (host.includes('waf')) return { ok: false, verdict: 'edge_blocked', latency_ms, status_code: 403, ...override, error_code: 'edge_blocked', message: 'Cloudflare challenge page / Cloudflare 质询页面' }
  return { ok: true, verdict: 'reachable', latency_ms, status_code: 401, ...override }
}

on('POST', '/account-types/:plugin_key/:type/proxy/test', async (req) => {
  const b = req.body || {}
  const raw = typeof b.proxy_url === 'string' ? b.proxy_url.trim() : ''
  if (raw && b.proxy_id != null) return invalid('proxy_url', 'Give proxy_id or proxy_url, not both', 'conflict')
  await new Promise((r) => setTimeout(r, 400 + Math.random() * 600))
  if (!raw) {
    const p = proxies.find((x) => x.id === Number(b.proxy_id))
    return p ? { protocol: p.protocol, ...outcome(req.params.plugin_key, p.host) } : invalid('proxy_id', 'Proxy not found', 'not_found')
  }
  const url = withScheme(raw)
  const err = validateProxyURL(url)
  if (err) return err
  const host = new URL(url.replace(/^[^:]+/, 'proxy-url')).hostname
  const found = outcome(req.params.plugin_key, host)
  const connected = found.verdict !== 'proxy_error'
  return { ...(connected ? { protocol: url.slice(0, url.indexOf(':')) } : {}), ...(connected && url !== raw ? { proxy_url: url } : {}), ...found }
})

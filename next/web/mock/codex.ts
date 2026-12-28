import { readFileSync, existsSync } from 'node:fs'
import { join, normalize } from 'node:path'
import { randomBytes, randomUUID } from 'node:crypto'
import { nextPath } from './paths'
import { fail, on } from './router'

// Mock of the thin codex 0.9.0 plugin: its admin routes (/p/codex/*) and its
// native UI from plugins/codex/ui/native/dist (build it first). Nothing leaves
// the mock:
//   device code        approved on the third poll (~6 s) -> cxh_ak_... credentials
//   Sign in with Codex paste back http://127.0.0.1:1455/auth/callback?code=<any>&state=<state>
//   Key verification   POST /p/codex/auth/key/verify verifies a pasted cxh_ak_... key.

const CODEX_DIR = nextPath('plugins', 'codex')
const CODEX_DIST = join(CODEX_DIR, 'ui/native/dist')

export function codexAsset(path: string): { type: string; body: Buffer } | null {
  if (path === manifest.icon && /^assets\/[\w.-]+\.svg$/.test(path) && existsSync(join(CODEX_DIR, path))) {
    return { type: 'image/svg+xml', body: readFileSync(join(CODEX_DIR, path)) }
  }
  if (!path.startsWith('ui/native/')) return null
  const rel = normalize(path.slice('ui/native/'.length))
  if (rel.startsWith('..')) return null
  const file = join(CODEX_DIST, rel)
  if (!existsSync(file)) return null
  return { type: rel.endsWith('.css') ? 'text/css' : 'text/javascript', body: readFileSync(file) }
}

const CODEX_MANIFEST = join(CODEX_DIR, 'manifest.json')
function readManifest(): any {
  try {
    return JSON.parse(readFileSync(CODEX_MANIFEST, 'utf8'))
  } catch {
    return {}
  }
}
const manifest = readManifest()
const declared = (id: string): any => (manifest.accountTypes || []).find((a: any) => a.id === id) || {}
const NAME = manifest.name || { en: 'ChatGPT (Codex)', zh: 'ChatGPT（Codex）' }
const VERSION = manifest.version || '0.9.0'
const FALLBACK = {
  codex_oauth: {
    authMethodLabel: { en: 'OAuth', zh: 'OAuth' },
    description: {
      en: 'ChatGPT subscription bound via Codex Hub browser OAuth sign-in or an existing cxh_ak_... key',
      zh: '通过 Codex Hub 浏览器 OAuth 登录或直接绑定已有 cxh_ak_... 密钥接入的 ChatGPT 订阅账号'
    }
  },
  codex_device: {
    authMethodLabel: { en: 'Device Code', zh: '设备码' },
    description: {
      en: 'ChatGPT subscription bound via Codex Hub device code sign-in or an existing cxh_ak_... key',
      zh: '通过 Codex Hub 设备码登录或直接绑定已有 cxh_ak_... 密钥接入的 ChatGPT 订阅账号'
    }
  }
}

export const codexAccountTypes = (['codex_oauth', 'codex_device'] as const).map((type) => {
  const d = declared(type)
  return {
    plugin_key: 'codex',
    plugin_name: NAME,
    plugin_version: VERSION,
    asset_base: `/plugin-ui/codex/${VERSION}-dev`,
    trust: 'official',
    ...(manifest.icon ? { icon: manifest.icon } : {}),
    type,
    label: d.label || NAME,
    description: d.description || FALLBACK[type].description,
    creation_group: d.creationGroup || 'codex',
    auth_method_label: d.authMethodLabel || FALLBACK[type].authMethodLabel,
    form: { mode: d.form?.mode || 'native', component: d.form?.component || 'CodexAuthForm' },
    sensitive_fields: d.sensitiveFields || ['account_api_key'],
    supports: ['openai'],
    // Codex declares Responses only: chat requests are converted to it (CONTRACTS §83.3).
    subset: ['openai.responses'],
    suggested_protocols: ['anthropic.messages', 'gemini.generate', 'openai.chat'],
    suggested_model_protocols: [{ models: ['gpt-image-2'], protocols: ['openai.images'] }]
  }
})

/** GET /ui/plugins entry for the codex plugin. */
export const codexUIPlugin = {
  key: 'codex',
  version: VERSION,
  name: NAME,
  asset_base: `/plugin-ui/codex/${VERSION}-dev`,
  menus: [],
  pages: {},
  slots: manifest.ui?.slots || [],
  account_actions: manifest.ui?.accountActions || [],
  native_entry: 'ui/native/entry.js',
  trust: 'official',
  host_ui_compat: manifest.hostUICompat || '*'
}

/** Mock counterpart of Go account.ValidateCredentials: requires non-empty account_api_key. */
export function codexCredentialErrors(_type: string, creds: Record<string, unknown>) {
  const key = typeof creds.account_api_key === 'string' ? creds.account_api_key.trim() : ''
  if (key) return null
  return fail(400, 'invalid_argument', 'invalid credentials', {
    fields: [
      {
        field: 'credentials.account_api_key',
        code: 'required',
        message: 'Authorize via Codex Hub or bind an account API key first'
      }
    ]
  })
}

const badRequest = (field: string, code: string, message: string) =>
  fail(400, 'invalid_argument', 'invalid request / 请求参数不正确', { fields: [{ field, code, message }] })
const noSession = () => badRequest('session_id', 'required', 'session_id is required / 缺少 session_id')

function callbackQuery(raw: string): URLSearchParams {
  let s = raw.trim().replace(/^["'<>`\s]+|["'<>`\s]+$/g, '').replace(/&amp;/g, '&')
  let fragment = ''
  const hash = s.indexOf('#')
  if (hash >= 0) [s, fragment] = [s.slice(0, hash), s.slice(hash + 1)]
  const q = s.indexOf('?')
  const query = q >= 0 ? s.slice(q + 1) : s.includes('://') || (!s.includes('=') && s.includes('/')) ? '' : s
  const params = new URLSearchParams(query)
  return !params.get('code') && !params.get('error') && fragment ? new URLSearchParams(fragment) : params
}

const day = 86400
const unix = (offsetSec: number) => Math.floor(Date.now() / 1000) + offsetSec
const isoInDays = (days: number) => new Date((unix(days * day)) * 1000).toISOString()
const hubKey = () => `cxh_ak_${randomBytes(18).toString('base64url')}`
let remoteSeq = 100

// ------------------------------------------------------------------ device code (via Codex Hub)

const deviceSessions = new Map<string, { polls: number; expires: number }>()

on('POST', '/p/codex/auth/device/start', () => {
  const session_id = randomUUID()
  deviceSessions.set(session_id, { polls: 0, expires: Date.now() + 900_000 })
  const letters = 'ABCDEFGHJKLMNPQRSTUVWXYZ23456789'
  const pick = () => Array.from({ length: 4 }, () => letters[Math.floor(Math.random() * letters.length)]).join('')
  return {
    data: {
      session_id,
      verification_url: 'https://auth.openai.com/codex/device',
      user_code: `${pick()}-${pick()}`,
      interval: 2,
      expires_in: 900
    }
  }
})

on('POST', '/p/codex/auth/device/poll', (req) => {
  const id = String(req.body?.session_id || '').trim()
  if (!id) return noSession()
  const s = deviceSessions.get(id)
  if (!s || Date.now() > s.expires) {
    deviceSessions.delete(id)
    return { data: { status: 'expired', message: 'the device code expired; start again / 设备码已过期，请重新开始' } }
  }
  if (++s.polls < 3) return { data: { status: 'pending', interval: 2 } }
  deviceSessions.delete(id)
  return {
    data: {
      status: 'done',
      credentials: {
        account_api_key: hubKey(),
        remote_account_id: ++remoteSeq,
        email: 'codex-owner@example.com',
        chatgpt_account_id: randomUUID(),
        plan_type: 'plus',
        subscription_active_until: isoInDays(24),
        subscription_verified_at: unix(0)
      }
    }
  }
})

// ------------------------------------------------------------------ Sign in with Codex (via Codex Hub)

const oauthSessions = new Map<string, string>()

on('POST', '/p/codex/auth/codex/start', () => {
  const state = randomBytes(12).toString('base64url')
  const session_id = randomUUID()
  oauthSessions.set(session_id, state)
  const q = new URLSearchParams({
    client_id: 'app_EMoamEEZ73f0CkXaXp7hrann',
    response_type: 'code',
    redirect_uri: 'http://localhost:1455/auth/callback',
    scope: 'openid profile email offline_access',
    state,
    code_challenge_method: 'S256',
    code_challenge: randomBytes(32).toString('base64url'),
    id_token_add_organizations: 'true',
    codex_cli_simplified_flow: 'true'
  })
  return { data: { session_id, authorize_url: `https://auth.openai.com/oauth/authorize?${q}` } }
})

on('POST', '/p/codex/auth/codex/exchange', (req) => {
  const id = String(req.body?.session_id || '').trim()
  if (!id) return noSession()
  const p = callbackQuery(String(req.body?.callback_url || ''))
  if (!p.get('code') && !p.get('error')) {
    return fail(
      400,
      'invalid_callback',
      'the callback address has no code: paste the whole address of the page that failed to open / 回调网址中没有 code：请粘贴打不开的那个页面的完整地址'
    )
  }
  const state = oauthSessions.get(id)
  if (!state) return fail(404, 'session_expired', 'the authorization session expired; generate a new link / 授权会话已过期，请重新生成链接')
  if (p.get('error') === 'access_denied') {
    oauthSessions.delete(id)
    return fail(400, 'access_denied', `authorization was denied / 授权被拒绝 (${p.get('error')})`)
  }
  if (p.get('error')) return fail(400, 'authorization_failed', `authorization failed / 授权失败 (${p.get('error')})`)
  if (p.get('state') !== state) {
    return fail(
      400,
      'state_mismatch',
      'the callback does not belong to this authorization (state mismatch); paste the address from the latest link / 回调与本次授权不匹配（state 不一致），请粘贴最新链接的回调地址'
    )
  }
  oauthSessions.delete(id)
  return {
    data: {
      credentials: {
        account_api_key: hubKey(),
        remote_account_id: ++remoteSeq,
        email: 'codex-owner@example.com',
        chatgpt_account_id: randomUUID(),
        plan_type: 'pro',
        subscription_active_until: isoInDays(28),
        subscription_verified_at: unix(0)
      }
    }
  }
})

// ------------------------------------------------------------------ Direct cxh_ak_... key verification

on('POST', '/p/codex/auth/key/verify', (req) => {
  const key = String(req.body?.account_api_key || '').trim()
  if (!key || key === '******') {
    return badRequest('account_api_key', 'required', 'paste the full cxh_ak_... account API key / 请粘贴完整的 cxh_ak_... 单号密钥')
  }
  if (/\s/.test(key)) {
    return badRequest('account_api_key', 'pattern', 'account_api_key must not contain spaces or control characters / account_api_key 不能包含空格或控制字符')
  }
  if (key === 'cxh_ak_invalid') {
    return fail(
      400,
      'invalid_account_key',
      'Codex Hub rejected this account API key; copy an active cxh_ak_... key from Codex Hub / Codex Hub 拒绝了该单号密钥，请从 Codex Hub 复制有效的 cxh_ak_... 密钥'
    )
  }
  return {
    data: {
      credentials: {
        account_api_key: key,
        remote_account_id: ++remoteSeq,
        email: 'codex-owner@example.com',
        chatgpt_account_id: randomUUID(),
        plan_type: 'pro',
        subscription_active_until: isoInDays(25),
        subscription_verified_at: unix(0)
      }
    }
  }
})

// ------------------------------------------------------------------ official usage resets

const resetCredits = new Map<number, any[]>([
  [
    29,
    [
      { id: 'rlrc_mock_referral', title: 'Referral reset', description: 'Thanks for inviting a friend to Codex', status: 'available', granted_at: unix(-6 * day), expires_at: unix(20 * day) },
      { id: 'rlrc_mock_welcome', title: null, description: null, status: 'available', granted_at: unix(-30 * day), expires_at: null },
      { id: 'rlrc_mock_used', title: 'Full reset', description: null, status: 'redeemed', granted_at: unix(-60 * day), expires_at: null }
    ]
  ]
])

const accountsMock = () => import('./accounts')

async function resetAccount(id: number) {
  const { accounts } = await accountsMock()
  const a = accounts.find((x) => x.id === id)
  if (!a || a.plugin_key !== 'codex') return fail(404, 'not_found', 'account not found / 账号不存在')
  return a
}

const available = (list: any[]) => list.filter((c) => c.status === 'available')

on('POST', '/p/codex/reset-credits/list', async (req) => {
  const a = await resetAccount(Number(req.body?.account_id))
  if ('__status' in a) return a
  await new Promise((ok) => setTimeout(ok, 400))
  const list = resetCredits.get(a.id) || []
  return { data: { available_count: available(list).length, credits: list } }
})

on('POST', '/p/codex/reset-credits/summary', (req) => {
  const ids: number[] = Array.isArray(req.body?.account_ids) ? req.body.account_ids : []
  const out: Record<string, { available_count: number; updated_at: number }> = {}
  for (const id of ids) {
    const list = resetCredits.get(Number(id))
    if (list) out[String(id)] = { available_count: available(list).length, updated_at: unix(-300) }
  }
  return { data: { accounts: out } }
})

on('POST', '/p/codex/reset-credits/consume', async (req) => {
  const ids = Array.isArray(req.body?.account_ids) ? req.body.account_ids : []
  if (ids.length !== 1) return badRequest('account_ids', 'invalid', 'exactly one account / 只能选择一个账号')
  const a = await resetAccount(Number(ids[0]))
  if ('__status' in a) return a
  await new Promise((ok) => setTimeout(ok, 800))
  const list = available(resetCredits.get(a.id) || [])
  const credit = req.body?.credit_id ? list.find((c) => c.id === req.body.credit_id) : list[0]
  if (!credit) return fail(409, 'no_credit', 'The account has no reset left / 账号没有剩余重置次数')
  if (a.status !== 'auto_disabled') {
    return fail(409, 'nothing_to_reset', 'No usage window can be reset right now; no reset was used / 当前没有可重置的用量窗口，未消耗次数')
  }
  credit.status = 'redeemed'
  const { resetCodexUsage } = await accountsMock()
  return { data: { outcome: 'reset', windows_reset: resetCodexUsage(a.id), account_restored: true, usage_refreshed: true } }
})

// ------------------------------------------------------------------ subscription & automation summaries

on('POST', '/p/codex/subscription/summary', async (req) => {
  const ids: number[] = Array.isArray(req.body?.account_ids) ? req.body.account_ids : []
  const { accounts } = await accountsMock()
  const out: Record<string, any> = {}
  for (const rawId of ids) {
    const a = accounts.find((x) => x.id === Number(rawId) && x.plugin_key === 'codex')
    if (!a) continue
    const c = a.credentials || {}
    if (c.plan_type || c.subscription_active_until) {
      out[String(a.id)] = {
        ...(c.plan_type ? { plan: c.plan_type } : {}),
        ...(c.subscription_active_until ? { active_until: c.subscription_active_until } : {}),
        verified_at: unix(-300),
        updated_at: unix(-300)
      }
    }
  }
  return { data: { accounts: out } }
})

const mockAutomationDefaults = {
  auto_reset_enabled: false,
  auto_reset_threshold_dir: 'gte',
  auto_reset_days: 3,
  auto_credits_enabled: false
}

on('GET', '/p/codex/automation/defaults', () => ({ data: mockAutomationDefaults }))

on('POST', '/p/codex/automation/summary', async (req) => {
  const ids: number[] = Array.isArray(req.body?.account_ids) ? req.body.account_ids : []
  const { accounts } = await accountsMock()
  const out: Record<string, any> = {}
  for (const rawId of ids) {
    const a = accounts.find((x) => x.id === Number(rawId) && x.plugin_key === 'codex')
    if (!a) continue
    out[String(a.id)] = {
      policy: {
        auto_reset_mode: 'inherit',
        auto_credits_mode: 'inherit',
        effective_auto_reset: false,
        effective_threshold_dir: 'gte',
        effective_days: 3,
        effective_auto_credits: false
      }
    }
  }
  return { data: { defaults: mockAutomationDefaults, accounts: out } }
})

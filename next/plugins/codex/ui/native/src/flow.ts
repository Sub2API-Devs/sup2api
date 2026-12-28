// Pure helpers of the codex account form (no host, no DOM): the flow of each
// account type, how fresh Codex Hub credentials replace old ones while keeping
// per-account upstream identity & automation overrides, live subscription
// summary merging, and checks on pasted OAuth callbacks.
import { SECRET_MASK } from '@sub2api/ui'
import type { CodexCredentials, RemoteAccountView, Subscription } from './host'
import { UUID_V4 } from './settings'

export type Flow = 'device' | 'oauth'

/** The login flow of each account type (manifest accountTypes[].id). */
export const FLOW_OF: Record<string, Flow> = { codex_device: 'device', codex_oauth: 'oauth' }

/**
 * Credential keys returned by Codex Hub OAuth / device-code / key-verify flows
 * (Go: account.Credentials). A fresh authorization replaces all of them.
 */
export const CODEX_FIELDS = [
  'account_api_key',
  'remote_account_id',
  'email',
  'plan_type',
  'expires_at',
  'subscription_active_until',
  'subscription_verified_at',
  'chatgpt_account_id'
] as const

/** Per-account upstream client identity header keys. */
export const AGENT_FIELDS = ['user_agent', 'originator'] as const
export type AgentField = (typeof AGENT_FIELDS)[number]

/** Per-account client emulation keys bound directly to v-model. */
export const CLIENT_FIELDS = [...AGENT_FIELDS, 'pin_user_agent_version', 'installation_id'] as const
export type ClientField = (typeof CLIENT_FIELDS)[number]

/** Per-account quota & credits automation override keys (manifest accountTypes[].settingsFields). */
export const AUTOMATION_FIELDS = [
  'auto_reset_mode',
  'auto_reset_threshold_dir',
  'auto_reset_days',
  'auto_credits_mode'
] as const
export type AutomationField = (typeof AUTOMATION_FIELDS)[number]

/** All per-account client & automation settings override keys preserved across re-authorization. */
export const ACCOUNT_SETTINGS_FIELDS = [...CLIENT_FIELDS, ...AUTOMATION_FIELDS] as const
export type AccountSettingsField = (typeof ACCOUNT_SETTINGS_FIELDS)[number]

/** The account's own client headers, version pin flag, and valid UUIDv4 installation_id. */
export interface FormAgent {
  user_agent: string
  originator: string
  pin_user_agent_version?: boolean
  installation_id?: string
}

/** Metadata forwarded to Codex Hub OAuth / device-code endpoints. */
export interface HubAuthPayload {
  user_agent?: string
  originator?: string
  pin_user_agent_version?: boolean
  installation_id?: string
  clear_client_identity?: boolean
  account_id?: number
  remote_account_id?: number
  account_api_key?: string
}

/** Generates a cryptographically random RFC 9562 UUID v4 (with non-secure context fallback). */
export function generateUUIDv4(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') {
    const u = globalThis.crypto.randomUUID()
    if (UUID_V4.test(u)) return u.toLowerCase()
  }
  const bytes = new Uint8Array(16)
  if (typeof globalThis.crypto?.getRandomValues === 'function') {
    globalThis.crypto.getRandomValues(bytes)
  } else {
    for (let i = 0; i < 16; i++) bytes[i] = Math.floor(Math.random() * 256)
  }
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

/** Extracts the account's client headers, version pin flag, and valid UUIDv4 installation_id. */
export function agentOf(creds: Record<string, unknown> | null | undefined): FormAgent {
  const v = (k: string) => (typeof creds?.[k] === 'string' ? (creds[k] as string) : '')
  const inst = v('installation_id').trim()
  return {
    user_agent: v('user_agent'),
    originator: v('originator'),
    ...(creds?.pin_user_agent_version === true ? { pin_user_agent_version: true } : {}),
    ...(UUID_V4.test(inst) ? { installation_id: inst } : {})
  }
}

/** Reads `account_api_key` or legacy alias `hub_api_key` from credentials. */
export function accountKeyOf(creds: Record<string, unknown> | null | undefined): string {
  const primary = typeof creds?.account_api_key === 'string' ? creds.account_api_key.trim() : ''
  if (primary) return primary
  const legacy = typeof creds?.hub_api_key === 'string' ? creds.hub_api_key.trim() : ''
  return legacy
}

/** Whether credentials hold an account API key (or legacy `hub_api_key`), including core's SECRET_MASK "******". */
export function hasAccountKey(creds: Record<string, unknown> | null | undefined): boolean {
  return accountKeyOf(creds) !== ''
}

/** Normalizes legacy `hub_api_key` into `account_api_key` without mutating the input object. */
export function normalizeLegacyCredentials(
  creds: Record<string, unknown> | null | undefined
): Record<string, unknown> {
  const out: Record<string, unknown> = { ...(creds || {}) }
  const primary = typeof out.account_api_key === 'string' ? out.account_api_key.trim() : ''
  const legacy = typeof out.hub_api_key === 'string' ? out.hub_api_key.trim() : ''
  if (!primary && legacy) {
    out.account_api_key = legacy
  }
  delete out.hub_api_key
  return out
}

/** Builds a clean HubAuthPayload omitting blank fields and masked secrets. */
export function buildHubAuthPayload(opts: {
  userAgent?: string
  originator?: string
  pinUserAgentVersion?: boolean
  installationId?: string
  clearClientIdentity?: boolean
  accountId?: number
  remoteAccountId?: number
  accountApiKey?: string
}): HubAuthPayload {
  const out: HubAuthPayload = {}
  const ua = (opts.userAgent ?? '').trim()
  if (ua) out.user_agent = ua
  const orig = (opts.originator ?? '').trim()
  if (orig) out.originator = orig
  if (opts.pinUserAgentVersion === true) {
    out.pin_user_agent_version = true
  } else if ((ua || orig) && opts.pinUserAgentVersion === false) {
    out.pin_user_agent_version = false
  }
  const inst = (opts.installationId ?? '').trim()
  if (UUID_V4.test(inst)) out.installation_id = inst
  if (opts.clearClientIdentity) out.clear_client_identity = true
  if (typeof opts.accountId === 'number' && Number.isInteger(opts.accountId) && opts.accountId > 0) {
    out.account_id = opts.accountId
  } else if (typeof opts.remoteAccountId === 'number' && Number.isInteger(opts.remoteAccountId) && opts.remoteAccountId > 0) {
    out.remote_account_id = opts.remoteAccountId
  }
  const key = (opts.accountApiKey ?? '').trim()
  if (key && key !== SECRET_MASK) {
    out.account_api_key = key
  }
  return out
}

function applyClientFields(out: Record<string, unknown>, src: Record<string, unknown> | null | undefined) {
  for (const k of AGENT_FIELDS) {
    if (src && k in src && typeof src[k] === 'string') out[k] = src[k]
    else delete out[k]
  }
  if (src && typeof src.pin_user_agent_version === 'boolean') {
    out.pin_user_agent_version = src.pin_user_agent_version
  } else {
    delete out.pin_user_agent_version
  }
  if (src && 'installation_id' in src && typeof src.installation_id === 'string') {
    out.installation_id = src.installation_id
  } else {
    delete out.installation_id
  }
}

function applyAutomationFields(out: Record<string, unknown>, src: Record<string, unknown> | null | undefined) {
  for (const k of AUTOMATION_FIELDS) {
    const val = src?.[k]
    if (src && k in src && val !== undefined && val !== null && !(typeof val === 'string' && !val.trim())) {
      out[k] = typeof val === 'string' ? val.trim() : val
    } else {
      delete out[k]
    }
  }
}

/** Copies base credentials and applies per-account client & automation settings overrides from `from`. */
export function withAccountSettings(
  base: Record<string, unknown>,
  from: Record<string, unknown> | null | undefined
): Record<string, unknown> {
  const normBase = normalizeLegacyCredentials(base)
  const out: Record<string, unknown> = {}
  for (const k of CODEX_FIELDS) {
    if (k in normBase && normBase[k] !== undefined && normBase[k] !== null) {
      out[k] = normBase[k]
    }
  }
  const settingsSrc = from ? normalizeLegacyCredentials(from) : normBase
  applyClientFields(out, settingsSrc)
  applyAutomationFields(out, settingsSrc)
  return out
}

export const withAgent = withAccountSettings

/** Replaces CODEX_FIELDS with `fresh` while keeping per-account client & automation settings overrides from `current`. */
export function mergeCredentials(
  current: Record<string, unknown> | null | undefined,
  fresh: CodexCredentials,
  options?: { keepExistingAgent?: boolean }
): Record<string, unknown> {
  const normCurrent = current ? normalizeLegacyCredentials(current) : undefined
  const normFresh = normalizeLegacyCredentials(fresh as unknown as Record<string, unknown>)
  const out: Record<string, unknown> = {}
  for (const k of CODEX_FIELDS) {
    const v = normFresh[k]
    if (v !== undefined && v !== null && !(typeof v === 'string' && !v.trim())) {
      out[k] = v
    }
  }

  const existingInstallId =
    typeof normCurrent?.installation_id === 'string' ? normCurrent.installation_id.trim() : ''
  const freshInstallId =
    typeof normFresh.installation_id === 'string' ? normFresh.installation_id.trim() : ''
  if (existingInstallId) {
    out.installation_id = existingInstallId
  } else if (freshInstallId) {
    out.installation_id = freshInstallId
  } else if (normCurrent && 'installation_id' in normCurrent && typeof normCurrent.installation_id === 'string') {
    out.installation_id = normCurrent.installation_id
  }

  const preserveExistingAgent = options?.keepExistingAgent === true || hasAccountKey(normCurrent)
  for (const k of AGENT_FIELDS) {
    if (normCurrent && k in normCurrent && typeof normCurrent[k] === 'string') {
      out[k] = normCurrent[k]
    } else if (!preserveExistingAgent && typeof normFresh[k] === 'string' && normFresh[k].trim()) {
      out[k] = normFresh[k]
    }
  }
  if (normCurrent && typeof normCurrent.pin_user_agent_version === 'boolean') {
    out.pin_user_agent_version = normCurrent.pin_user_agent_version
  } else if (!preserveExistingAgent && normFresh.pin_user_agent_version === true) {
    out.pin_user_agent_version = true
  }

  applyAutomationFields(out, normCurrent)
  return out
}

/** Restores `original` when "Authorize again" discards `fresh`, keeping operator edits in `current`. */
export function revertAuthorizedCredentials(
  original: Record<string, unknown>,
  current: Record<string, unknown> | null | undefined,
  fresh?: CodexCredentials | null
): Record<string, unknown> {
  const normOrig = normalizeLegacyCredentials(original)
  const out = withAccountSettings(normOrig, current)
  const origInst = typeof normOrig.installation_id === 'string' ? normOrig.installation_id.trim() : ''
  if (!origInst && fresh?.installation_id && out.installation_id === fresh.installation_id) {
    delete out.installation_id
  }
  for (const k of AGENT_FIELDS) {
    if (!(k in normOrig) && fresh?.[k] && out[k] === fresh[k]) {
      delete out[k]
    }
  }
  if (
    !('pin_user_agent_version' in normOrig) &&
    fresh?.pin_user_agent_version !== undefined &&
    out.pin_user_agent_version === fresh.pin_user_agent_version
  ) {
    delete out.pin_user_agent_version
  }
  return out
}

export interface CredentialSummary {
  email: string
  plan: string
  /** ms since the epoch when the access token expires, or null when unknown. */
  expiresAt: number | null
  accountId: string
  remoteAccountId: number | null
  /** End of the ChatGPT billing period (RFC 3339), '' when unknown. */
  activeUntil: string
  /** Unix seconds when upstream verified the plan, or null when unknown. */
  verifiedAt: number | null
}

const str = (v: unknown) => (typeof v === 'string' ? v.trim() : '')

/** Parses Unix seconds, Unix milliseconds, or RFC 3339 strings into epoch milliseconds. */
export function parseTimestampMs(raw: unknown): number | null {
  if (typeof raw === 'number' && Number.isFinite(raw) && raw > 0) {
    return raw > 1e11 ? Math.floor(raw) : Math.floor(raw * 1000)
  }
  if (typeof raw === 'string') {
    const s = raw.trim()
    if (!s) return null
    const n = Number(s)
    if (Number.isFinite(n) && n > 0) {
      return n > 1e11 ? Math.floor(n) : Math.floor(n * 1000)
    }
    const parsed = Date.parse(s)
    if (Number.isFinite(parsed) && parsed > 0) return parsed
  }
  return null
}

export function summarize(creds: Record<string, unknown> | null | undefined): CredentialSummary {
  const c = creds || {}
  const rem = Number(c.remote_account_id)
  const ver = Number(c.subscription_verified_at)
  return {
    email: str(c.email),
    plan: normalizePlanType(str(c.plan_type)),
    expiresAt: parseTimestampMs(c.expires_at),
    accountId: str(c.chatgpt_account_id),
    remoteAccountId: Number.isInteger(rem) && rem > 0 ? rem : null,
    activeUntil: str(c.subscription_active_until),
    verifiedAt: Number.isFinite(ver) && ver > 0 ? Math.floor(ver) : null
  }
}

/**
 * Merges a live RemoteAccountView (from `POST /account/remote`) over the stored
 * local credential summary, filling or overriding metadata from `codex-hub`.
 */
export function mergeRemoteAccountSummary(
  base: CredentialSummary,
  remote: RemoteAccountView | null | undefined
): CredentialSummary {
  if (!remote) return base
  const rem = summarize(remote as unknown as Record<string, unknown>)
  let activeUntil = base.activeUntil
  if ('subscription_active_until' in remote) {
    activeUntil = rem.activeUntil
  } else if (rem.plan) {
    activeUntil = ''
  }
  return {
    email: rem.email || base.email,
    plan: rem.plan || base.plan,
    expiresAt: rem.expiresAt ?? base.expiresAt,
    accountId: rem.accountId || base.accountId,
    remoteAccountId: rem.remoteAccountId ?? base.remoteAccountId,
    activeUntil,
    verifiedAt: rem.verifiedAt ?? base.verifiedAt
  }
}

/**
 * Merges a live cached Subscription snapshot (from `subscriptionOf(accountId)`)
 * over the static stored `original` credential summary, preferring fresher
 * `plan`, `active_until` (including cleared `""` / omitted `active_until` on
 * downgrade to `free`), `verified_at`, and `expires_at`.
 */
export function mergeLiveSubscription(
  base: CredentialSummary,
  live: Subscription | undefined
): CredentialSummary {
  if (!live) return base
  const hasLivePlan = typeof live.plan === 'string' && live.plan.trim() !== ''
  const hasExplicitUntil = 'active_until' in live
  const plan = hasLivePlan ? normalizePlanType(live.plan) : base.plan
  let activeUntil = base.activeUntil
  if (hasExplicitUntil) {
    activeUntil = typeof live.active_until === 'string' ? live.active_until.trim() : ''
  } else if (hasLivePlan) {
    activeUntil = ''
  }
  const liveVer =
    typeof live.verified_at === 'number' && Number.isFinite(live.verified_at) && live.verified_at > 0
      ? Math.floor(live.verified_at)
      : null
  const verifiedAt = liveVer ?? base.verifiedAt
  const expiresAt = parseTimestampMs(live.expires_at) ?? base.expiresAt
  return {
    ...base,
    plan,
    activeUntil,
    verifiedAt,
    expiresAt
  }
}

/** Seconds as m:ss (or h:mm:ss); negative counts as 0. */
export function formatCountdown(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const ss = String(s % 60).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${ss}` : `${m}:${ss}`
}

export type CallbackShape = 'empty' | 'invalid' | 'denied' | 'no_code' | 'ok'

const CALLBACK_TRIM = /^["'<>`\s]+|["'<>`\s]+$/g

function callbackParams(query: string): URLSearchParams | null {
  if (query.includes(';') || /%(?![0-9a-fA-F]{2})/.test(query)) return null
  return new URLSearchParams(query)
}

export function callbackShape(raw: string): CallbackShape {
  let text = raw.trim().replace(CALLBACK_TRIM, '').replace(/&amp;/g, '&')
  if (!text) return 'empty'
  let fragment = ''
  const hash = text.indexOf('#')
  if (hash >= 0) {
    fragment = text.slice(hash + 1)
    text = text.slice(0, hash)
  }
  const q = text.indexOf('?')
  let query: string
  if (q >= 0) query = text.slice(q + 1)
  else if (text.includes('://') || (!text.includes('=') && text.includes('/'))) query = ''
  else query = text
  let params = callbackParams(query)
  if (!params) return 'invalid'
  if (!params.get('code') && !params.get('error') && fragment) params = callbackParams(fragment) ?? params
  if (params.get('error')?.trim()) return 'denied'
  return params.get('code')?.trim() ? 'ok' : 'no_code'
}

export const CHATGPT_SECURITY_URL = 'https://chatgpt.com/settings/security'

export const USAGE_POLICY_LINKS = [
  { key: 'terms', href: 'https://openai.com/policies/row-terms-of-use/' },
  { key: 'sharing', href: 'https://help.openai.com/en/articles/10471989-openai-account-sharing-policy' }
] as const

export const DEFAULT_POLL_MS = 5000
export const MIN_POLL_SECONDS = 2
export const DEFAULT_CODE_TTL_SECONDS = 900
export const MAX_POLL_FAILURES = 3
export const COUNTDOWN_TICK_MS = 1000

export function pollDelay(interval: unknown): number {
  const n = Number(interval)
  return Number.isFinite(n) && n > 0 ? Math.max(MIN_POLL_SECONDS, n) * 1000 : DEFAULT_POLL_MS
}

export const KNOWN_PLANS = [
  'free',
  'go',
  'plus',
  'pro',
  'prolite',
  'promax',
  'team',
  'self_serve_business_prolite',
  'self_serve_business_usage_based',
  'business',
  'ent26',
  'hc_consumption',
  'law',
  'finserv',
  'enterprise_cbp_automation',
  'enterprise_cbp_usage_based',
  'enterprise',
  'edu',
  'edu_plus',
  'edu_pro',
  'sci',
  'sci_plus',
  'guest',
  'free_workspace',
  'quorum',
  'k12'
] as const

const KNOWN_PLAN_SET = new Set<string>(KNOWN_PLANS)
const PLAN_ALIASES: Record<string, string> = {
  hc: 'enterprise',
  education: 'edu'
}

export function normalizePlanType(raw?: string | null): string {
  const s = (raw ?? '').trim().toLowerCase()
  return PLAN_ALIASES[s] ?? s
}

export function isKnownPlan(plan: string): boolean {
  return KNOWN_PLAN_SET.has(plan)
}

export function formatUnknownPlanLabel(raw?: string | null): string {
  const s = (raw ?? '').trim()
  if (!s) return ''
  return s
    .split(/[_\s-]+/)
    .filter(Boolean)
    .map((w) => w.charAt(0).toUpperCase() + w.slice(1).toLowerCase())
    .join(' ')
}

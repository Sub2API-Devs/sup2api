// Pure helpers of the codex account form (no host, no DOM): the flow of each account type, the credential fields, and
// what the authorization calls tell Codex Hub about an account.
import { SECRET_MASK } from '@sub2api/ui'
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

/** Per-account client identity keys bound directly to v-model. */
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

/** Account settings only Codex Hub stores (Go: account.hubOnlyFields): in the form, and sent, only once picked. */
export const HUB_ONLY_FIELDS = ['timezone', 'telemetry_mode'] as const
export type HubOnlyField = (typeof HUB_ONLY_FIELDS)[number]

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

/** A random UUID v4. crypto.randomUUID is missing on plain HTTP pages. */
export function generateUUIDv4(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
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

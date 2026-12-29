import type { AccountParams, GrokCredentials } from './host'
import { BASE_URL_PATTERN, HEADER_VALUE, UUID_V4 } from './settings'

type Model = Record<string, unknown> | null | undefined

export const PARAM_FIELDS = ['agent_id', 'base_url', 'client_version', 'client_identifier', 'user_agent'] as const
export type ParamField = (typeof PARAM_FIELDS)[number]

/** Generates a random RFC 9562 UUID v4, also where the page is not a secure context. */
export function generateUUIDv4(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') return globalThis.crypto.randomUUID()
  const bytes = globalThis.crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

export function strOf(obj: object | null | undefined, key: string): string {
  const v = (obj as Record<string, unknown> | null | undefined)?.[key]
  return typeof v === 'string' ? v : ''
}

export const hasAccountKey = (model: Model): boolean => strOf(model, 'account_api_key').trim() !== ''

/** An account from before 0.4.0: its xAI tokens are stored here and Grok Hub does not know it. */
export const isLegacyAccount = (model: Model): boolean => !hasAccountKey(model) && strOf(model, 'access_token').trim() !== ''

export const paramsOf = (source: object | null | undefined): AccountParams =>
  Object.fromEntries(PARAM_FIELDS.map((k) => [k, strOf(source, k)])) as unknown as AccountParams

/** The parameters edited since `baseline`: the others are not sent, so that the hub keeps its own. */
export function changedParams(params: AccountParams, baseline: AccountParams): Partial<AccountParams> {
  const out: Partial<AccountParams> = {}
  for (const k of PARAM_FIELDS) {
    const value = params[k].trim()
    // An account always has an agent_id: an emptied one is not a change.
    if (value !== baseline[k].trim() && (value || k !== 'agent_id')) out[k] = value
  }
  return out
}

/** The credentials the form submits. */
export function submittedModel(
  original: Record<string, unknown>,
  fresh: GrokCredentials | null,
  changed: Partial<AccountParams>
): Record<string, unknown> {
  if (fresh) return { ...fresh, ...changed }
  if (isLegacyAccount(original)) return { ...original, ...changed }
  const { account_api_key, remote_account_id } = original
  return {
    ...(account_api_key ? { account_api_key } : {}),
    ...(remote_account_id ? { remote_account_id } : {}),
    ...changed,
  }
}

export type ParamProblem = '' | 'auth.agentIdInvalid' | 'auth.baseUrlInvalid' | 'auth.headerInvalid'

export function paramProblem(field: ParamField, raw: string): ParamProblem {
  if (field === 'agent_id' && raw.trim() && !UUID_V4.test(raw.trim())) return 'auth.agentIdInvalid'
  if (field === 'base_url' && !BASE_URL_PATTERN.test(raw)) return 'auth.baseUrlInvalid'
  return HEADER_VALUE.test(raw) ? '' : 'auth.headerInvalid'
}

/** The server's field errors no field of the form shows. */
export function unclaimedServerErrors(errors: Record<string, string> | null | undefined): Array<[string, string]> {
  return Object.entries(errors ?? {}).filter(([k, msg]) => Boolean(msg) && !(PARAM_FIELDS as readonly string[]).includes(k))
}

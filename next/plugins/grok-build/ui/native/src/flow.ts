import { isApiError } from '@sub2api/host'
import type { AccountParams, GrokCredentials } from './host'
import { BASE_URL_PATTERN, HEADER_VALUE, UUID } from './settings'

type Model = Record<string, unknown> | null | undefined

export const PARAM_FIELDS = ['agent_id', 'base_url', 'client_version', 'client_identifier', 'user_agent'] as const
export type ParamField = (typeof PARAM_FIELDS)[number]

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
  if (field === 'agent_id' && raw.trim() && !UUID.test(raw.trim())) return 'auth.agentIdInvalid'
  if (field === 'base_url' && !BASE_URL_PATTERN.test(raw)) return 'auth.baseUrlInvalid'
  return HEADER_VALUE.test(raw) ? '' : 'auth.headerInvalid'
}

/** The server's field errors no field of the form shows. */
export function unclaimedServerErrors(errors: Record<string, string> | null | undefined): Array<[string, string]> {
  return Object.entries(errors ?? {}).filter(([k, msg]) => Boolean(msg) && !(PARAM_FIELDS as readonly string[]).includes(k))
}

/** Whether an address of a sign-in page is one to link to: only HTTPS, never a script or a plain HTTP page. */
export function isHttpsUrl(raw: string): boolean {
  try {
    return new URL(raw).protocol === 'https:'
  } catch {
    return false
  }
}

/** Whether a failed call may succeed when it is repeated: nothing was refused, the way to the hub or to xAI broke. */
export function isTransient(err: unknown): boolean {
  if (!isApiError(err)) return !(err instanceof DOMException && err.name === 'AbortError')
  return err.status < 400 || err.status >= 500 || err.status === 408 || err.status === 429
}

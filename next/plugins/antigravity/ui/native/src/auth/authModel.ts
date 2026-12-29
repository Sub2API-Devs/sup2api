import { SECRET_MASK } from '@sub2api/ui'
import { safeExternalUrl } from '@subhub/plugin-ui'
import { classifyPlan } from '../caches'
import type { AntigravityCredentials, AuthCredentialsResponse, RemoteAccountView } from '../host'

/** The credentials of an account as the console's form holds them. */
export type CredentialsModel = Record<string, unknown>

const text = (v: unknown): string => (typeof v === 'string' ? v.trim() : '')
const positiveId = (v: unknown): number | undefined => (typeof v === 'number' && v > 0 ? v : undefined)

export const accountKeyOf = (m: CredentialsModel | null | undefined): string => text(m?.account_api_key)
export const remoteIdOf = (m: CredentialsModel | null | undefined): number | undefined => positiveId(m?.remote_account_id)

/** What the form shows of a hub account: as the hub reports it, else as the credentials name it. */
export function accountViewOf(remote: RemoteAccountView | null, creds: CredentialsModel) {
  return {
    email: remote?.email || text(creds.email),
    projectId: remote?.project_id || text(creds.project_id),
    remoteId: remote?.remote_account_id ?? remote?.id ?? remoteIdOf(creds),
    plan: classifyPlan(remote?.plan_type || text(creds.plan_type), remote?.plan_label || text(creds.plan_label)),
    verifyUrl: safeExternalUrl(remote?.verify_url)
  }
}
export type AccountViewData = ReturnType<typeof accountViewOf>

const METADATA = [
  'email',
  'plan_type',
  'plan_label',
  'project_id',
  'auth_type',
  'subject_id',
  'token_expires_at'
] as const satisfies readonly (keyof AntigravityCredentials)[]

/** The credentials to save for an authorized account. */
export function credentialsModel(creds: AntigravityCredentials): CredentialsModel {
  const out: CredentialsModel = { account_api_key: creds.account_api_key }
  const remoteId = positiveId(creds.remote_account_id)
  if (remoteId) out.remote_account_id = remoteId
  for (const field of METADATA) if (creds[field]) out[field] = creds[field]
  return out
}

/**
 * Whether the hub authorized the account again that is saved already. A key that can be compared decides alone, as in
 * the plugin (boundToRemote): another hub may have an account with the same id.
 */
export function sameRemoteAccount(saved: CredentialsModel, savedRemoteId: number | undefined, res: AuthCredentialsResponse) {
  const key = accountKeyOf(saved)
  if (key && key !== SECRET_MASK) return key === res.credentials.account_api_key
  const id = remoteIdOf(saved) ?? savedRemoteId
  return id !== undefined && id === (res.account?.remote_account_id ?? res.account?.id ?? res.credentials.remote_account_id)
}

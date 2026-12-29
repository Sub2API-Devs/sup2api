// What the account form shows of an account: its stored credentials, overlaid with what Codex Hub says now.
import type { RemoteAccountView, Subscription } from './host'
import { normalizePlanType } from './plans'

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

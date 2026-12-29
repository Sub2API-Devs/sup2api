import type { Tone } from '@sub2api/ui'
import { parseAccountIssue, type AccountIssue } from '@subhub/plugin-ui'
import { createSummaryCache } from '@subhub/plugin-ui'
import {
  summarizeIssues,
  summarizeSubscriptions,
  type AccountIssueWire,
  type AccountSummary,
  type EgressReport,
  type FamilyGroupReport,
  type RemoteAccountView
} from './host'

export const subscriptionCache = createSummaryCache<AccountSummary>((ids) => summarizeSubscriptions(ids))
export const issueCache = createSummaryCache<AccountIssueWire>((ids) => summarizeIssues(ids))

export function requestSubscriptionSummary(id: number) {
  if (id > 0) subscriptionCache.request(id)
}

export function subscriptionSummaryOf(id: number): AccountSummary | undefined {
  return subscriptionCache.get(id)
}

export function subscriptionAnswered(id: number): boolean {
  return subscriptionCache.answered(id)
}

export function requestAccountIssue(id: number) {
  if (id > 0) issueCache.request(id)
}

export function accountIssueOf(id: number): AccountIssue | null {
  return parseAccountIssue(issueCache.get(id))
}

export function setCachedAccountIssue(id: number, raw: AccountIssueWire | null) {
  if (id <= 0) return
  if (!raw) {
    issueCache.invalidate(id)
    return
  }
  issueCache.set(id, raw)
}

export function syncCachesFromRemoteView(id: number, view: RemoteAccountView | null | undefined) {
  if (id <= 0 || !view) return
  subscriptionCache.set(id, {
    remote_account_id: view.remote_account_id ?? view.id,
    email: view.email,
    plan_type: view.plan_type,
    plan_label: view.plan_label,
    project_id: view.project_id,
    remote_status: view.status,
    status_reason: view.status_reason,
    ban_code: view.ban_code,
    verify_url: view.verify_url,
    appeal_url: view.appeal_url,
    egress: view.egress,
    family_group: view.family_group,
    session_active: view.session_active
  })
}

export type NormalizedPlanKind = 'ultra' | 'pro' | 'free' | 'custom' | 'unknown'

export function classifyPlan(planType?: string, planLabel?: string): {
  kind: NormalizedPlanKind
  shortText: string
  chipTone: 'accent' | 'info' | 'neutral'
} {
  const combined = `${planType ?? ''} ${planLabel ?? ''}`.toLowerCase()
  if (combined.includes('ultra')) {
    return { kind: 'ultra', shortText: 'Ultra', chipTone: 'accent' }
  }
  if (combined.includes('pro') || combined.includes('ai-premium') || combined.includes('standard')) {
    return { kind: 'pro', shortText: 'Pro', chipTone: 'info' }
  }
  if (combined.includes('free')) {
    return { kind: 'free', shortText: 'Free', chipTone: 'neutral' }
  }
  const raw = (planLabel || planType || '').trim()
  if (raw) {
    return { kind: 'custom', shortText: raw.length > 14 ? `${raw.slice(0, 12)}…` : raw, chipTone: 'info' }
  }
  return { kind: 'unknown', shortText: '', chipTone: 'neutral' }
}

// The classes, risks and verdicts antigravity-hub reports (EvaluateEgressReport).
const ASN_KINDS = ['isp', 'commercial', 'idc', 'rotating', 'unknown'] as const
const ASN_RISKS = ['low', 'medium', 'high'] as const
const VERDICTS = ['clean', 'warn', 'blocked'] as const

function oneOf<T extends string>(known: readonly T[], raw: string | undefined): T | undefined {
  const v = (raw ?? '').trim().toLowerCase()
  return known.find((k) => k === v)
}

export const asnKindOf = (e: EgressReport) => oneOf(ASN_KINDS, e.asn_kind)
export const asnRiskOf = (e: EgressReport) => oneOf(ASN_RISKS, e.asn_risk)
export const verdictOf = (r: { verdict?: string }) => oneOf(VERDICTS, r.verdict)

export interface EgressAlertInfo {
  tone: Tone
  kind: 'tainted' | 'datacenter' | 'rotating' | 'risk'
}

/** The main reason to look at an exit; null when it is fine. */
export function egressAlertOf(egress?: EgressReport | null): EgressAlertInfo | null {
  if (!egress) return null
  const verdict = verdictOf(egress)
  if (egress.tainted_by) return { tone: 'danger', kind: 'tainted' }
  const tone = verdict === 'blocked' ? 'danger' : 'warning'
  const asn = asnKindOf(egress)
  if (asn === 'idc') return { tone: 'danger', kind: 'datacenter' }
  if (asn === 'rotating') return { tone, kind: 'rotating' }
  const risky = asnRiskOf(egress) === 'high' || asnRiskOf(egress) === 'medium' || Boolean(egress.warnings?.length)
  return verdict === 'blocked' || verdict === 'warn' || risky ? { tone, kind: 'risk' } : null
}

export interface FamilyAlertInfo {
  tone: Tone
  banned: boolean
  peerCount: number
}

export function familyAlertOf(fg?: FamilyGroupReport | null): FamilyAlertInfo | null {
  if (!fg) return null
  const peerCount = fg.peer_ids?.length ?? 0
  if (!fg.has_banned_peer && peerCount === 0 && !fg.message) return null
  return {
    tone: fg.has_banned_peer || fg.severity === 'blocked' ? 'danger' : 'warning',
    banned: Boolean(fg.has_banned_peer),
    peerCount
  }
}

export type CallbackShape = 'empty' | 'ok' | 'denied' | 'no_code' | 'invalid'

export function googleCallbackShape(raw: string): CallbackShape {
  const s = raw.trim()
  if (!s) return 'empty'
  const looksUrl = s.includes('://') || s.startsWith('/') || s.includes('?') || s.includes('code=') || s.includes('error=')
  if (!looksUrl) {
    return /\s/.test(s) ? 'invalid' : 'ok'
  }
  try {
    const qIdx = s.indexOf('?')
    const query = qIdx >= 0 ? s.slice(qIdx + 1).split('#', 1)[0] : s.includes('=') ? s : ''
    const params = new URLSearchParams(query)
    if (params.get('error')) return 'denied'
    if (params.get('code')?.trim()) return 'ok'
    return 'no_code'
  } catch {
    return 'invalid'
  }
}

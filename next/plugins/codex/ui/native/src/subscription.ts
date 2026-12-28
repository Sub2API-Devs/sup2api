import type { StatusTone, Tone } from '@sub2api/ui'
import { formatUnknownPlanLabel, KNOWN_PLANS, normalizePlanType } from './flow'
import { summarizeSubscriptions, type Subscription } from './host'
import { createSummaryCache } from './summaryCache'

// The ChatGPT plan and billing-period end of the codex accounts
// (docs/PLUGIN-CODEX.md §54): the list badge (CodexPlanBadge) and the detail
// card read the plugin's cached snapshots through POST /subscription/summary
// (summaryCache.ts), never OpenAI. The end is the snapshot of the last token
// refresh: a passed end of a paid plan may have renewed already, so it is
// "to verify", not "expired".

const subs = createSummaryCache((ids) => summarizeSubscriptions(ids))

/** The cached snapshot of an account; undefined when none is known. */
export const subscriptionOf = (id: number) => subs.get(id)
/** Whether the summary route has answered for the account (until then nothing is shown). */
export const subscriptionAnswered = (id: number) => subs.answered(id)
/** Asks for an account's snapshot; the ids asked for in the same tick share one request. */
export const requestSubscription = (id: number) => subs.request(id)
/** Updates an account's cached subscription snapshot in-memory. */
export const setSubscription = (id: number, value: Subscription) => subs.set(id, value)
/** Clears one account's cached subscription snapshot, or the entire cache when `id` is omitted. */
export const invalidateSubscriptions = (id?: number) => subs.invalidate(id)

const DAY_MS = 86_400_000
const SOON_DAYS = 7
/** Unknown plan names longer than this are cut in the badge (the title has the whole name). */
const MAX_PLAN_LABEL = 12
const FREE_PLANS = new Set(['free', 'free_workspace', 'guest'])
const PLAN_TONES: Record<string, StatusTone> = { free: 'neutral', free_workspace: 'neutral', guest: 'neutral', go: 'info', plus: 'info', pro: 'accent', prolite: 'accent', promax: 'accent' }

/**
 * How the end of the period reads: ok (> 7 days), soon (≤ 7 days), imminent
 * (≤ 24 h: today / tomorrow), active (passed, but upstream verified the paid
 * plan is still active after the billing date), unverified (passed, still a
 * paid plan without post-expiry verification), ended (a free plan after a paid
 * period), undated (a known plan, no end), none (nothing to say: a never-paid
 * free plan, or neither plan nor end known).
 */
export type ExpiryState = 'ok' | 'soon' | 'imminent' | 'active' | 'unverified' | 'ended' | 'undated' | 'none'

export interface ExpiryView {
  state: ExpiryState
  /** The end in ms; null when unknown. */
  until: number | null
  /** Whole days left (rounded up), for ok and soon. */
  days: number
  /** imminent: the end falls on the next calendar day. */
  tomorrow: boolean
}

export function expiryOf(sub: Subscription | undefined, now = Date.now()): ExpiryView {
  const plan = normalizePlanType(sub?.plan)
  const ms = sub?.active_until ? Date.parse(sub.active_until) : NaN
  const until = Number.isFinite(ms) ? ms : null
  const view = (state: ExpiryState, days = 0, tomorrow = false): ExpiryView => ({ state, until, days, tomorrow })
  if (FREE_PLANS.has(plan)) return view(until !== null && until <= now ? 'ended' : 'none')
  if (until === null) return view(plan ? 'undated' : 'none')
  const left = until - now
  if (left <= 0) {
    const verifiedMs = typeof sub?.verified_at === 'number' && Number.isFinite(sub.verified_at) && sub.verified_at > 0 ? sub.verified_at * 1000 : null
    return view(verifiedMs !== null && verifiedMs >= until ? 'active' : 'unverified')
  }
  if (left <= DAY_MS) return view('imminent', 1, new Date(until).toDateString() !== new Date(now).toDateString())
  const days = Math.ceil(left / DAY_MS)
  return view(days <= SOON_DAYS ? 'soon' : 'ok', days)
}

/** Badge tone of an expiry text; null is plain muted text. */
export function expiryTone(state: ExpiryState): Tone | null {
  if (state === 'soon' || state === 'unverified') return 'warning'
  if (state === 'imminent' || state === 'ended') return 'danger'
  return null
}

type T = (key: string, params?: Record<string, unknown>) => string

/** The short list text of an expiry ('' when there is nothing to say). */
export function expiryText(t: T, v: ExpiryView): string {
  switch (v.state) {
    case 'ok':
    case 'soon':
      return t('subscription.left', { n: v.days })
    case 'imminent':
      return t(v.tomorrow ? 'subscription.tomorrow' : 'subscription.today')
    case 'active':
      return t('subscription.active')
    case 'unverified':
      return t('subscription.unverified')
    case 'ended':
      return t('subscription.ended')
    case 'undated':
      return t('subscription.undated')
    default:
      return ''
  }
}

/** The plan's display name: a known plan's label, else the slug in title case ('' when unknown). */
export function planLabel(t: T, plan: string | null | undefined): string {
  const norm = normalizePlanType(plan)
  if (!norm) return ''
  return (KNOWN_PLANS as readonly string[]).includes(norm) ? t(`plan.${norm}`) : formatUnknownPlanLabel(norm)
}

/** planLabel for a list badge: an unknown plan's name is cut to fit. */
export function shortPlanLabel(t: T, plan: string | null | undefined): string {
  const label = planLabel(t, plan)
  const known = (KNOWN_PLANS as readonly string[]).includes(normalizePlanType(plan))
  return !known && label.length > MAX_PLAN_LABEL ? `${label.slice(0, MAX_PLAN_LABEL - 1)}…` : label
}

/** Badge tone of a plan: free gray, plus info, pro accent, workspace plans primary; unknown neutral. */
export function planTone(plan: string | null | undefined): StatusTone {
  const norm = normalizePlanType(plan)
  return PLAN_TONES[norm] ?? ((KNOWN_PLANS as readonly string[]).includes(norm) ? 'primary' : 'neutral')
}

/** The hover text of a snapshot: the plan, then the end with what its state means. */
export function subscriptionTitle(t: T, formatDateTime: (v: number) => string, sub: Subscription | undefined, v: ExpiryView): string {
  const label = planLabel(t, sub?.plan)
  const lines = [label ? t('subscription.planTitle', { plan: label }) : t('subscription.unknownPlan')]
  const date = v.until === null ? '' : formatDateTime(v.until)
  if (v.state === 'ok' || v.state === 'soon' || v.state === 'imminent') lines.push(t('subscription.untilTitle', { date, text: expiryText(t, v) }))
  else if (v.state === 'active') lines.push(t('subscription.activeTitle', { date }))
  else if (v.state === 'unverified') lines.push(t('subscription.unverifiedTitle', { date }))
  else if (v.state === 'ended') lines.push(t('subscription.endedTitle', { date }))
  else if (v.state === 'undated' || !label) lines.push(t('subscription.undatedTitle'))
  return lines.join('\n')
}

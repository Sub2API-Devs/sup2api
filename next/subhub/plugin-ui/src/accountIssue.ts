import { pickBilingualClauses, type BilingualSide } from './bilingual'
import { safeExternalUrl } from './externalUrl'
import { createSummaryCache } from './summaryCache'

/**
 * What somebody has to act on: the account's owner on a web page of the upstream, or an administrator on the proxy the
 * Hub refused to take over.
 */
export type AccountIssueCode = 'verification_required' | 'account_banned' | 'proxy_sync_rejected'

/** What the account owner can do about an issue. */
export type AccountIssueAction = 'verify' | 'appeal'

/** An account issue as a Hub reports it in its standard error object. */
export interface AccountIssue {
  code: AccountIssueCode
  message: string
  /** Where to complete the verification; empty when the upstream named no page. */
  verify_url: string
  /** Where to appeal a ban; empty when the upstream named no page. */
  appeal_url: string
}

/** An issue as the plugin's /issue/summary route answers it. */
export interface AccountIssueWire extends Partial<AccountIssue> {
  code: AccountIssueCode
  detected_at_unix?: number
}

const CODES: readonly unknown[] = ['verification_required', 'account_banned', 'proxy_sync_rejected'] satisfies AccountIssueCode[]

/** Reads an issue from a Hub's error object, bare or wrapped in {"error": ...}; null when it is none. */
export function parseAccountIssue(raw: unknown): AccountIssue | null {
  if (!raw || typeof raw !== 'object') return null
  const inner = (raw as { error?: unknown }).error
  const src = (inner && typeof inner === 'object' ? inner : raw) as Record<string, unknown>
  if (!CODES.includes(src.code)) return null
  return {
    code: src.code as AccountIssueCode,
    message: typeof src.message === 'string' ? src.message.trim() : '',
    verify_url: safeExternalUrl(src.verify_url),
    appeal_url: safeExternalUrl(src.appeal_url)
  }
}

/** The page the account owner should open for an issue, if the upstream named one. */
export function accountIssueLink(issue: AccountIssue): { action: AccountIssueAction; url: string } | null {
  if (issue.code === 'proxy_sync_rejected') return null
  const [action, url]: [AccountIssueAction, string] =
    issue.code === 'verification_required' ? ['verify', issue.verify_url] : ['appeal', issue.appeal_url]
  return url ? { action, url } : null
}

/** The issue's message in one language. */
export function accountIssueText(issue: AccountIssue, side: BilingualSide): string {
  return pickBilingualClauses(issue.message, side)?.join('; ') ?? issue.message
}

/** The issues of the listed accounts. A plugin without the route answers nothing, and nothing is shown. */
export function createAccountIssues(summarize: (ids: number[]) => Promise<{ accounts: Record<string, AccountIssueWire> }>) {
  const cache = createSummaryCache(summarize)
  return {
    request: (id: number) => {
      if (id > 0) cache.request(id)
    },
    of: (id: number): AccountIssue | null => parseAccountIssue(cache.get(id)),
    set: (id: number, raw: AccountIssueWire | null) => {
      if (id <= 0) return
      if (raw) cache.set(id, raw)
      else cache.invalidate(id)
    },
    clear: cache.clear
  }
}

export type AccountIssues = ReturnType<typeof createAccountIssues>

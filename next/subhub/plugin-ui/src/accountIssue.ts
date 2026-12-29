import { pickBilingualClauses, type BilingualSide } from './bilingual'

/** error.code values of a Hub that need the account owner to act on a web page. */
export type AccountIssueCode = 'verification_required' | 'account_banned'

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

/**
 * Returns raw when it is an https URL without credentials, else ''. The links come from upstream error texts and end
 * up in an <a href>, so anything else ("javascript:", plain http) must not get through.
 */
export function safeIssueUrl(raw: unknown): string {
  if (typeof raw !== 'string') return ''
  try {
    const url = new URL(raw.trim())
    return url.protocol === 'https:' && !url.username && !url.password ? url.href : ''
  } catch {
    return ''
  }
}

/** Reads an issue from a Hub's error object, bare or wrapped in {"error": ...}; null when it is none. */
export function parseAccountIssue(raw: unknown): AccountIssue | null {
  if (!raw || typeof raw !== 'object') return null
  const inner = (raw as { error?: unknown }).error
  const src = (inner && typeof inner === 'object' ? inner : raw) as Record<string, unknown>
  if (src.code !== 'verification_required' && src.code !== 'account_banned') return null
  return {
    code: src.code,
    message: typeof src.message === 'string' ? src.message.trim() : '',
    verify_url: safeIssueUrl(src.verify_url),
    appeal_url: safeIssueUrl(src.appeal_url)
  }
}

/** The page the account owner should open for an issue, if the upstream named one. */
export function accountIssueLink(issue: AccountIssue): { action: AccountIssueAction; url: string } | null {
  const [action, url]: [AccountIssueAction, string] =
    issue.code === 'verification_required' ? ['verify', issue.verify_url] : ['appeal', issue.appeal_url]
  return url ? { action, url } : null
}

/** The issue's message in one language. */
export function accountIssueText(issue: AccountIssue, side: BilingualSide): string {
  return pickBilingualClauses(issue.message, side)?.join('; ') ?? issue.message
}

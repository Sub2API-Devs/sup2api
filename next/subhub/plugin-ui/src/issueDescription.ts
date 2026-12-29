import { accountIssueText, type AccountIssue } from './accountIssue'
import type { HubUi } from './hubUi'

/** An issue in words. */
export function issueDescription(ui: HubUi, issue: AccountIssue | null): string {
  if (!issue) return ''
  const fallback = {
    account_banned: 'issue.bannedDefaultMsg',
    verification_required: 'issue.verifyDefaultMsg',
    proxy_sync_rejected: 'issue.proxyDefaultMsg'
  }
  return accountIssueText(issue, ui.side()) || ui.t(fallback[issue.code])
}

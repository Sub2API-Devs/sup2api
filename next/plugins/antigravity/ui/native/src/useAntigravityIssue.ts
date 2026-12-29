import type { Ref } from 'vue'
import { useAccountIssue, type AccountIssueWire } from '@subhub/plugin-ui'
import { syncCachesFromRemoteView } from './caches'
import { accountIssues, fetchRemoteAccount, hubUi, probeAccountIssue, summarizeIssues, type RemoteAccountView } from './host'

/** The issue the hub's account state tells of, for one the plugin has not recorded; mirrors issueFromRemoteSummary. */
function issueOfRemote(view: RemoteAccountView | null): AccountIssueWire | null {
  if (!view) return null
  const message = view.status_reason || view.ban_code || view.last_error || ''
  if (view.status === 'banned' || view.status === 'account_banned' || view.ban_code || view.appeal_url) {
    return { code: 'account_banned', message, appeal_url: view.appeal_url }
  }
  const reason = (view.status_reason ?? '').trim().toLowerCase()
  if (view.status === 'verification_required' || view.verify_url || reason.startsWith('verification_required')) {
    return { code: 'verification_required', message, verify_url: view.verify_url }
  }
  return null
}

/** The hub state and pending issue of an account. `onChanged` runs when a probe changed the account. */
export const useAntigravityIssue = (account: Ref<{ id: number } | null>, onChanged: () => void) =>
  useAccountIssue({
    ui: hubUi,
    account,
    issues: accountIssues,
    summarize: summarizeIssues,
    fetchRemote: fetchRemoteAccount,
    issueOfRemote,
    onRemote: syncCachesFromRemoteView,
    probe: (id) => probeAccountIssue({ account_id: id }),
    onChanged
  })

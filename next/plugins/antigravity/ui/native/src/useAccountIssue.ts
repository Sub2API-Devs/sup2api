import { computed, ref, shallowRef, watch, type Ref } from 'vue'
import { accountIssueLink, accountIssueText, parseAccountIssue, type AccountIssue } from '@subhub/plugin-ui'
import { setCachedAccountIssue, syncCachesFromRemoteView } from './caches'
import {
  currentBilingualSide,
  errorMessage,
  fetchRemoteAccount,
  probeAccountIssue,
  summarizeIssues,
  useAntigravityHost,
  type AccountIssueWire,
  type IssueProbeResponse,
  type RemoteAccountView
} from './host'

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

/**
 * The hub state and pending verification or ban of an account, and the probe that puts it back into scheduling.
 * `onChanged` runs when a probe changed the account. Answers for an account no longer shown are dropped.
 */
export function useAccountIssue(account: Ref<{ id: number } | null>, onChanged: () => void) {
  const host = useAntigravityHost()
  const t = host.t

  const loading = ref(false)
  const remote = shallowRef<RemoteAccountView | null>(null)
  const remoteFailure = shallowRef<unknown>(null)
  const issue = shallowRef<AccountIssue | null>(null)
  const issueFailure = shallowRef<unknown>(null)
  const probing = ref(false)
  const probeResponse = shallowRef<IssueProbeResponse | null>(null)
  const probeFailure = shallowRef<unknown>(null)

  let loads = 0
  let probes = 0

  const actionLink = computed(() => (issue.value ? accountIssueLink(issue.value) : null))
  const issueDescription = computed(() => {
    const it = issue.value
    if (!it) return ''
    return (
      accountIssueText(it, currentBilingualSide()) ||
      t(it.code === 'account_banned' ? 'issue.bannedDefaultMsg' : 'issue.verifyDefaultMsg')
    )
  })
  const probeErrorText = computed(() =>
    probeFailure.value === null ? '' : errorMessage(probeFailure.value, t('actionFailed'))
  )

  function show(id: number, raw: AccountIssueWire | null) {
    issue.value = parseAccountIssue(raw)
    setCachedAccountIssue(id, raw)
  }

  function resetProbe() {
    probes++
    probing.value = false
    probeResponse.value = null
    probeFailure.value = null
  }

  watch(
    () => account.value?.id,
    () => {
      loads++
      loading.value = false
      remote.value = null
      remoteFailure.value = null
      issue.value = null
      issueFailure.value = null
      resetProbe()
    },
    { flush: 'sync' }
  )

  async function load(opts: { keepProbe?: boolean } = {}) {
    const id = account.value?.id
    if (!id) return
    if (opts.keepProbe === false) resetProbe()
    const seq = ++loads
    loading.value = true
    const [remoteRes, issueRes] = await Promise.allSettled([fetchRemoteAccount(id), summarizeIssues([id])])
    if (seq !== loads) return
    loading.value = false

    const answer = remoteRes.status === 'fulfilled' ? remoteRes.value : null
    remote.value = (answer?.reachable && answer.account) || null
    remoteFailure.value = remoteRes.status === 'rejected' ? remoteRes.reason : remote.value ? null : answer?.warning || null
    syncCachesFromRemoteView(id, remote.value)

    issueFailure.value = issueRes.status === 'rejected' ? issueRes.reason : null
    const recorded = issueRes.status === 'fulfilled' ? issueRes.value?.accounts?.[String(id)] : undefined
    const found = recorded ?? issueOfRemote(remote.value)
    // Without an answer the issue known so far may still stand.
    if (found || issueRes.status === 'fulfilled') show(id, found)
  }

  /** Runs a live probe, which lifts the disable when it passes. Returns whether it was answered. */
  async function probe(): Promise<boolean> {
    const id = account.value?.id
    if (!id || probing.value) return false
    const hadIssue = issue.value !== null
    resetProbe()
    const seq = probes
    probing.value = true
    try {
      const res = await probeAccountIssue({ account_id: id })
      if (seq !== probes) return false
      probeResponse.value = res
      // A load begun before the probe tells of the state before it.
      loads++
      loading.value = false
      show(id, res.issue ?? null)
      if (res.restored) host.toast?.(t('issueModal.restoredToast'), 'success')
      if (res.restored || (res.probe.ok && hadIssue)) onChanged()
      return true
    } catch (e) {
      if (seq === probes) probeFailure.value = e
      return false
    } finally {
      if (seq === probes) probing.value = false
    }
  }

  return {
    loading,
    remote,
    remoteFailure,
    issue,
    issueFailure,
    issueDescription,
    actionLink,
    probing,
    probeResponse,
    probeErrorText,
    load,
    probe
  }
}

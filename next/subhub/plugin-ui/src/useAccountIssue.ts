import { computed, ref, shallowRef, watch, type Ref } from 'vue'
import {
  accountIssueLink,
  parseAccountIssue,
  type AccountIssue,
  type AccountIssues,
  type AccountIssueWire
} from './accountIssue'
import type { HubUi } from './hubUi'
import { issueDescription } from './issueDescription'
import { useLatest } from './latest'

/** What a recovery probe answers. */
export interface IssueProbeAnswer {
  restored: boolean
  issue: AccountIssueWire | null
  probe: { ok: boolean }
}

export interface AccountIssueSource<TRemote, TProbe extends IssueProbeAnswer> {
  ui: HubUi
  account: Ref<{ id: number } | null>
  issues: AccountIssues
  summarize: (ids: number[]) => Promise<{ accounts: Record<string, AccountIssueWire> }>
  fetchRemote: (id: number) => Promise<{ reachable: boolean; warning?: string; account?: TRemote }>
  /** The issue the Hub's account state tells of, for one the plugin has not recorded. */
  issueOfRemote: (remote: TRemote | null) => AccountIssueWire | null
  onRemote?: (id: number, remote: TRemote | null) => void
  probe: (id: number) => Promise<TProbe>
  /** Runs when a probe changed the account. */
  onChanged: () => void
}

/**
 * The Hub state and the pending issue of an account, and the probe that puts it back into scheduling. Answers for an
 * account no longer shown are dropped.
 */
export function useAccountIssue<TRemote, TProbe extends IssueProbeAnswer>(source: AccountIssueSource<TRemote, TProbe>) {
  const { ui, account, issues } = source
  const loading = ref(false)
  const remote = shallowRef<TRemote | null>(null)
  const remoteFailure = shallowRef<unknown>(null)
  const issue = shallowRef<AccountIssue | null>(null)
  const issueFailure = shallowRef<unknown>(null)
  const probing = ref(false)
  const probeResponse = shallowRef<TProbe | null>(null)
  const probeFailure = shallowRef<unknown>(null)
  const loads = useLatest()
  const probes = useLatest()

  const probeErrorText = computed(() =>
    probeFailure.value === null ? '' : ui.errorMessage(probeFailure.value, ui.t('actionFailed'))
  )

  function show(id: number, raw: AccountIssueWire | null) {
    issue.value = parseAccountIssue(raw)
    issues.set(id, raw)
  }

  function resetProbe() {
    probes.cancel()
    probing.value = false
    probeResponse.value = null
    probeFailure.value = null
  }

  function dropLoad() {
    loads.cancel()
    loading.value = false
  }

  watch(
    () => account.value?.id,
    () => {
      dropLoad()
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
    const current = loads.next()
    loading.value = true
    const [remoteRes, issueRes] = await Promise.allSettled([source.fetchRemote(id), source.summarize([id])])
    if (!current()) return
    loading.value = false

    const answer = remoteRes.status === 'fulfilled' ? remoteRes.value : null
    remote.value = (answer?.reachable && answer.account) || null
    remoteFailure.value = remoteRes.status === 'rejected' ? remoteRes.reason : remote.value ? null : answer?.warning || null
    source.onRemote?.(id, remote.value)

    issueFailure.value = issueRes.status === 'rejected' ? issueRes.reason : null
    const recorded = issueRes.status === 'fulfilled' ? issueRes.value?.accounts?.[String(id)] : undefined
    const found = recorded ?? source.issueOfRemote(remote.value)
    // Without an answer the issue known so far may still stand.
    if (found || issueRes.status === 'fulfilled') show(id, found)
  }

  /** Runs a live probe, which lifts the disable when it passes. Returns whether it was answered. */
  async function probe(): Promise<boolean> {
    const id = account.value?.id
    if (!id || probing.value) return false
    const hadIssue = issue.value !== null
    resetProbe()
    const current = probes.next()
    probing.value = true
    try {
      const res = await source.probe(id)
      if (!current()) return false
      probeResponse.value = res
      // A load begun before the probe tells of the state before it.
      dropLoad()
      show(id, res.issue ?? null)
      if (res.restored) ui.host().toast?.(ui.t('issueModal.restoredToast'), 'success')
      if (res.restored || (res.probe.ok && hadIssue)) source.onChanged()
      return true
    } catch (e) {
      if (current()) probeFailure.value = e
      return false
    } finally {
      if (current()) probing.value = false
    }
  }

  return {
    loading,
    remote,
    remoteFailure,
    issue,
    issueFailure,
    issueDescription: computed(() => issueDescription(ui, issue.value)),
    actionLink: computed(() => (issue.value ? accountIssueLink(issue.value) : null)),
    probing,
    probeResponse,
    probeErrorText,
    load,
    probe
  }
}

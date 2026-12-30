// Testing the account editor's proxy, the same way for every account type:
// POST /account-types/:plugin_key/:type/proxy/test. The core decides how it
// is tested (its own probe from the gateway node, or the type's plugin
// against its upstream) and tries the protocols of a pasted address without
// a scheme; the editor only sends the choice and shows the answer.
import { computed, shallowRef, type Ref } from 'vue'
import { api } from '@sub2api/host'
import type { AccountProxyTestResult, AccountType, ProxyTestVerdict } from '@/api/types'
import { errorMessage, verificationCancelled } from '@/utils/errors'
import { looksLikeProxyURL } from '@/utils/proxyUrl'
import type { ProxyMode } from './useProxyChoice'

/** The outcome shown under the field; `not_run`: the test itself was refused or failed. */
export type AccountProxyTestOutcome = Omit<AccountProxyTestResult, 'verdict'> & { verdict: ProxyTestVerdict | 'not_run' }

export interface AccountProxyTestDeps {
  accountType: () => AccountType | null
  /** The account being edited; undefined for a new one. */
  accountId: () => number | undefined
  mode: Ref<ProxyMode>
  url: Ref<string>
  basic: { proxy_id: number | null }
  /** Shows the error of a refused proxy under the field; false when the error names none. */
  showRefused: (e: unknown) => boolean
  clearErrors: (...keys: string[]) => void
}

export function useAccountProxyTest(deps: AccountProxyTestDeps) {
  const { mode, url, basic } = deps
  const available = computed(() => !!deps.accountType())
  /** The proxy of the form, '' without one. A result belongs to one and is not shown for another. */
  const current = computed(() => {
    const at = deps.accountType()
    const proxy = mode.value === 'url' ? url.value.trim() : basic.proxy_id
    return at && proxy ? JSON.stringify([at.plugin_key, at.type, mode.value, proxy]) : ''
  })
  const done = shallowRef<{ of: string; result: AccountProxyTestOutcome } | null>(null)
  const running = shallowRef<{ of: string; end: Promise<void> } | null>(null)
  const result = computed(() => (done.value && done.value.of === current.value ? done.value.result : null))
  const testing = computed(() => !!running.value && running.value.of === current.value)
  const canTest = computed(() => !!current.value)

  function send(): Promise<AccountProxyTestResult> {
    const at = deps.accountType()!
    const id = deps.accountId()
    const proxy = mode.value === 'url' ? { proxy_url: url.value.trim() } : { proxy_id: basic.proxy_id }
    return api.post<AccountProxyTestResult>(`/account-types/${encodeURIComponent(at.plugin_key)}/${encodeURIComponent(at.type)}/proxy/test`, { ...proxy, ...(id ? { account_id: id } : {}) })
  }

  /** An answer for a proxy the field no longer holds is dropped. */
  async function run(of: string): Promise<void> {
    try {
      const found = await send()
      if (current.value !== of) return
      // The protocol found completes the address; one pasted with a scheme stays as the user wrote it.
      if (mode.value === 'url' && found.proxy_url && !looksLikeProxyURL(url.value)) url.value = found.proxy_url
      done.value = { of: current.value, result: found }
    } catch (e) {
      if (current.value !== of || verificationCancelled(e) || deps.showRefused(e)) return
      done.value = { of, result: { ok: false, verdict: 'not_run', latency_ms: 0, message: errorMessage(e) } }
    }
  }

  async function test(): Promise<void> {
    if (!canTest.value) return
    if (testing.value) return running.value!.end
    deps.clearErrors('proxy_url', 'proxy_id')
    done.value = null
    const mine = { of: current.value, end: run(current.value) }
    running.value = mine
    await mine.end
    if (running.value === mine) running.value = null
  }

  /** Whether the choice can be sent as it is: only a pasted address without a scheme cannot. */
  const settled = () => !available.value || mode.value !== 'url' || !url.value.trim() || looksLikeProxyURL(url.value)

  /**
   * The protocol of a pasted address without one, which neither the save nor
   * an authorization can use. False when no protocol connects.
   */
  async function resolveScheme(): Promise<boolean> {
    if (settled()) return true
    await test()
    return settled()
  }

  return { available, canTest, testing, result, test, resolveScheme }
}

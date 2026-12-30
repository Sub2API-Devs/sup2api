// Testing the account editor's proxy where the account's traffic really goes
// out: a type whose plugin declares POST /proxy/test (AccountType.proxy_test)
// has a Hub, whose own helper process reaches the real upstream through the
// proxy. The core's probe (api.ipify.org from this gateway node) says nothing
// about that and is never used for these types. The proxy goes to the plugin
// as a proxy ticket (CONTRACTS §117), never as plain text.
import { computed, shallowRef, type Ref } from 'vue'
import { api, pluginPermissionKey } from '@sub2api/host'
import type { AccountType, HubProxyTestResult } from '@/api/types'
import type { PluginPermKey } from '@/generated/permissions'
import { useAuthStore } from '@/stores/auth'
import { errorMessage, fieldErrors, verificationCancelled } from '@/utils/errors'
import { looksLikeProxyURL, proxyURLCandidates } from '@/utils/proxyUrl'
import type { ProxyMode } from './useProxyChoice'

/** The outcome shown under the field; `not_run`: the test itself was refused or failed. */
export type HubProxyOutcome = Omit<HubProxyTestResult, 'verdict'> & { verdict: HubProxyTestResult['verdict'] | 'not_run' }

export interface HubProxyTestDeps {
  accountType: () => AccountType | null
  mode: Ref<ProxyMode>
  url: Ref<string>
  basic: { proxy_id: number | null }
  /** A proxy ticket of a choice; a refused choice is shown under the field. */
  issueTicket: (choice: Record<string, unknown>) => Promise<string>
  clearErrors: (...keys: string[]) => void
}

/** The proxy answered and spoke its protocol, even when the upstream then turned its exit IP away. */
const connected = (r: HubProxyOutcome) => (r.ok && r.verdict === 'reachable') || r.verdict === 'edge_blocked'

/** What to show when no protocol worked: the attempt that got furthest, with what each one ran into. */
function summary(tried: { scheme: string; result: HubProxyOutcome }[]): HubProxyOutcome {
  const best = tried.find((a) => a.result.verdict !== 'proxy_error') ?? tried[tried.length - 1]
  if (tried.length === 1) return best.result
  return { ...best.result, message: tried.map((a) => `${a.scheme}: ${a.result.message || a.result.error_code || a.result.verdict}`).join('; ') }
}

export function useHubProxyTest(deps: HubProxyTestDeps) {
  const auth = useAuthStore()
  const { mode, url, basic } = deps
  const route = computed(() => deps.accountType()?.proxy_test ?? null)
  const available = computed(() => !!route.value?.path)
  /** The key the plugin's route asks for, '' for none. */
  const permission = computed(() => (route.value?.permission ? pluginPermissionKey(deps.accountType()!.plugin_key, route.value.permission) : ''))
  const permitted = computed(() => !permission.value || auth.has(permission.value as PluginPermKey))
  /** The proxy of the form, '' without one. A result belongs to one and is not shown for another. */
  const current = computed(() => {
    const at = deps.accountType()
    const proxy = mode.value === 'url' ? url.value.trim() : basic.proxy_id
    return available.value && proxy ? JSON.stringify([at!.plugin_key, at!.type, mode.value, proxy]) : ''
  })
  const done = shallowRef<{ of: string; result: HubProxyOutcome } | null>(null)
  const running = shallowRef<{ of: string; end: Promise<void> } | null>(null)
  const result = computed(() => (done.value && done.value.of === current.value ? done.value.result : null))
  const testing = computed(() => !!running.value && running.value.of === current.value)
  const canTest = computed(() => !!current.value && permitted.value)

  async function send(choice: Record<string, unknown>): Promise<HubProxyOutcome> {
    const path = route.value!.path
    const ticket = await deps.issueTicket(choice)
    try {
      return await api.post<HubProxyTestResult>(path, {}, { headers: { 'X-Sub2API-Proxy-Ticket': ticket } })
    } catch (e) {
      if (verificationCancelled(e)) throw e
      return { ok: false, verdict: 'not_run', latency_ms: 0, message: errorMessage(e) }
    }
  }

  // Both answer null when the field got another proxy meanwhile.
  async function sendPicked(unchanged: () => boolean): Promise<HubProxyOutcome | null> {
    const found = await send({ proxy_id: basic.proxy_id })
    return unchanged() ? found : null
  }

  /** A pasted address: as it is, or with each protocol until one connects, which then goes into the field. */
  async function sendPasted(raw: string, unchanged: () => boolean): Promise<HubProxyOutcome | null> {
    const tried: { scheme: string; result: HubProxyOutcome }[] = []
    for (const candidate of proxyURLCandidates(raw)) {
      const found = await send({ proxy_url: candidate })
      if (!unchanged()) return null
      tried.push({ scheme: candidate.slice(0, candidate.indexOf(':')), result: found })
      if (connected(found)) {
        url.value = candidate
        return found
      }
      // Neither depends on the protocol.
      if (found.verdict === 'not_run' || found.verdict === 'invalid_proxy') break
    }
    return tried.length ? summary(tried) : null
  }

  async function run(of: string): Promise<void> {
    const unchanged = () => current.value === of
    try {
      const found = await (mode.value === 'url' ? sendPasted(url.value.trim(), unchanged) : sendPicked(unchanged))
      // Of what the field holds now: the protocol found may have been added to it.
      if (found) done.value = { of: current.value, result: found }
    } catch (e) {
      // No ticket: a field error is under the field already.
      const shown = fieldErrors(e).proxy_url || fieldErrors(e).proxy_id || verificationCancelled(e)
      if (!shown && unchanged()) done.value = { of, result: { ok: false, verdict: 'not_run', latency_ms: 0, message: errorMessage(e) } }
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
    if (running.value?.end === mine.end) running.value = null
  }

  /**
   * The protocol of a pasted address without one, which neither the save nor
   * an authorization can use. False when no protocol connects.
   */
  async function resolveScheme(): Promise<boolean> {
    if (!available.value || !permitted.value || mode.value !== 'url' || !url.value.trim() || looksLikeProxyURL(url.value)) return true
    await test()
    return looksLikeProxyURL(url.value)
  }

  return { available, permission, permitted, canTest, testing, result, test, resolveScheme }
}

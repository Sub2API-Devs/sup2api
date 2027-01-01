// The live rates over the real HTTP client and session (only fetch is a stub):
// shared with the operator dashboard, timed out, withdrawn and signed out.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { h, ref, type Component } from 'vue'
import { configureHttp, session } from '@sub2api/host'
import { i18n } from '@/i18n'
import type { Me, RateLive } from '@/api/types'
import { useAuthStore } from '@/stores/auth'
import { watchPermissions } from '@/stores/authzWatch'
import { LIVE_RATES_POLL_MS, LIVE_RATES_TIMEOUT_MS, useLiveRatesStore } from '@/stores/liveRates'
import AdminDashboard from '@/views/dashboard/AdminDashboard.vue'
import AppTopbar from './AppTopbar.vue'

vi.mock('@/stores/plugins', () => ({ usePluginStore: () => ({ refresh: () => Promise.resolve(), page: () => null }) }))
vi.mock('@/views/usage/useUsageSummary', () => ({ useUsageSummary: () => ({ rows: ref([]), loading: ref(false), error: ref(null), reload: () => {} }) }))
enableAutoUnmount(afterEach)

const LIVE: RateLive = { concurrency: 3, rpm: 19, tpm: 99_300 }
const NEXT: RateLive = { concurrency: 6, rpm: 42, tpm: 180_000 }
const PILL = '[data-testid="topbar-live-rates"]'
const ADMIN = { email: 'a@x', roles: [], permissions: ['usage:all:read'], authz_version: 1 } as unknown as Me
const totals = { requests: 10, success: 10, input_tokens: 0, output_tokens: 0, total_cost: '0', standard_cost: '0' }
const OVERVIEW = { tz: 'UTC', today: totals, yesterday: totals, last_30d: totals, last_5m: { requests: 10, tokens: 500 }, live: LIVE }

type Answer = (init: RequestInit) => Response | Promise<Response>
const ok = (data: unknown) => new Response(JSON.stringify({ data }))
const denied = () => new Response(JSON.stringify({ error: { code: 'permission_denied', message: 'denied' } }), { status: 403 })
/** Never answers; rejects like fetch does once its signal aborts. */
const hang: Answer = (init) => new Promise((_, reject) => init.signal?.addEventListener('abort', () => reject(init.signal!.reason)))

const liveAnswer = vi.fn<Answer>()
const meAnswer = vi.fn<Answer>()
const overviewAnswer = vi.fn<Answer>()
const ROUTES: Record<string, Answer> = { '/api/v1/usage/live': liveAnswer, '/api/v1/me': meAnswer, '/api/v1/usage/overview': overviewAnswer }

async function mountShell(body?: Component) {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:pathMatch(.*)*', component: { template: '<div />' } }] })
  await router.push('/dashboard')
  configureHttp(watchPermissions(router))
  const Shell: Component = { render: () => [h(AppTopbar), body && h(body)] }
  const stubs = { ChangePasswordDialog: true, PluginSlot: true, UsageCharts: true, RankingBars: true, DistributionCard: true }
  const wrapper = mount(Shell, { global: { plugins: [i18n, router], stubs } })
  await flushPromises()
  return wrapper
}
type Wrapper = Awaited<ReturnType<typeof mountShell>>
const figures = (w: Wrapper) => ['concurrency', 'rpm', 'tpm'].map((k) => w.get(`[data-testid="topbar-live-${k}"]`).text())

beforeEach(() => {
  vi.useFakeTimers()
  // Node's own timeout signal does not follow the fake timers.
  vi.spyOn(AbortSignal, 'timeout').mockImplementation((ms) => {
    const c = new AbortController()
    setTimeout(() => c.abort(new DOMException('timed out', 'TimeoutError')), ms)
    return c.signal
  })
  liveAnswer.mockReset().mockImplementation(() => ok({ live: LIVE }))
  meAnswer.mockReset().mockImplementation(() => ok(ADMIN))
  overviewAnswer.mockReset().mockImplementation(() => ok(OVERVIEW))
  vi.stubGlobal('fetch', vi.fn(async (url: string, init: RequestInit) => (ROUTES[url.split('?')[0]] ?? (() => ok(null)))(init)))
  setActivePinia(createPinia())
  i18n.global.locale.value = 'zh'
  session.set({ access_token: 's2s_a' })
  useAuthStore().me = ADMIN
})
afterEach(() => {
  session.clear()
  configureHttp({ onAuthzVersion: undefined, onForbidden: undefined })
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

describe('live rates over the real client', () => {
  it('moves the top bar and the throughput card of the dashboard together', async () => {
    const revision = ref(0)
    const wrapper = await mountShell({ render: () => h(AdminDashboard, { revision: revision.value }) })
    const card = () => wrapper.get('[data-testid="card-throughput"]').text()
    expect(figures(wrapper)).toEqual(['3', '19', '99.3K'])
    for (const text of ['19 RPM', '99.3K TPM', '当前并发 3']) expect(card()).toContain(text)

    liveAnswer.mockImplementation(() => ok({ live: NEXT }))
    await vi.advanceTimersByTimeAsync(LIVE_RATES_POLL_MS)
    expect(figures(wrapper)).toEqual(['6', '42', '180.0K'])
    for (const text of ['42 RPM', '180.0K TPM', '当前并发 6']) expect(card()).toContain(text)
    expect(overviewAnswer).toHaveBeenCalledTimes(1)

    // The dashboard's refresh button: the top bar follows at once, before its next poll.
    overviewAnswer.mockImplementation(() => ok({ ...OVERVIEW, live: { concurrency: 8, rpm: 55, tpm: 210_000 } }))
    revision.value++
    await flushPromises()
    expect(overviewAnswer).toHaveBeenCalledTimes(2)
    expect(liveAnswer).toHaveBeenCalledTimes(2)
    expect(figures(wrapper)).toEqual(['8', '55', '210.0K'])
    for (const text of ['55 RPM', '210.0K TPM', '当前并发 8']) expect(card()).toContain(text)
  })

  it('keeps the newer figures when a slower overview answers later', async () => {
    let release: (r: Response) => void = () => {}
    overviewAnswer.mockImplementation(() => new Promise((r) => (release = r)))
    const wrapper = await mountShell(AdminDashboard)
    liveAnswer.mockImplementation(() => ok({ live: NEXT }))
    await vi.advanceTimersByTimeAsync(LIVE_RATES_POLL_MS)
    release(ok(OVERVIEW))
    await flushPromises()
    expect(figures(wrapper)).toEqual(['6', '42', '180.0K'])
    expect(wrapper.get('[data-testid="card-throughput"]').text()).toContain('42 RPM')
  })

  it('gives up a read that hangs after 10 s and polls on', async () => {
    const wrapper = await mountShell()
    liveAnswer.mockImplementationOnce(hang).mockImplementation(() => ok({ live: NEXT }))
    await vi.advanceTimersByTimeAsync(LIVE_RATES_POLL_MS)
    expect(liveAnswer).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(LIVE_RATES_TIMEOUT_MS - 1)
    expect(figures(wrapper)).toEqual(['3', '19', '99.3K'])
    await vi.advanceTimersByTimeAsync(1)
    expect(figures(wrapper)).toEqual(['—', '—', '—'])
    expect(liveAnswer).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(LIVE_RATES_POLL_MS)
    expect(liveAnswer).toHaveBeenCalledTimes(3)
    expect(figures(wrapper)).toEqual(['6', '42', '180.0K'])
    expect(vi.mocked(AbortSignal.timeout).mock.calls).toEqual([[10_000], [10_000], [10_000]])
  })

  it('reloads the permissions on a 403 and goes away for good once the permission is gone', async () => {
    const wrapper = await mountShell()
    expect(meAnswer).not.toHaveBeenCalled()
    liveAnswer.mockImplementation(denied)
    meAnswer.mockImplementation(() => ok({ ...ADMIN, permissions: [], authz_version: 2 }))
    await vi.advanceTimersByTimeAsync(LIVE_RATES_POLL_MS)
    await flushPromises()
    expect(meAnswer).toHaveBeenCalledTimes(1)
    expect(wrapper.find(PILL).exists()).toBe(false)
    await vi.advanceTimersByTimeAsync(20_000)
    expect(liveAnswer).toHaveBeenCalledTimes(2)
  })

  it('drops an answer that arrives after signing out', async () => {
    let release: (r: Response) => void = () => {}
    await mountShell()
    const liveRates = useLiveRatesStore()
    expect(liveRates.live).toEqual(LIVE)
    liveAnswer.mockImplementation(() => new Promise((r) => (release = r)))
    await vi.advanceTimersByTimeAsync(LIVE_RATES_POLL_MS)
    session.clear()
    expect([liveRates.live, liveRates.loaded]).toEqual([null, false])
    release(ok({ live: NEXT }))
    await flushPromises()
    expect([liveRates.live, liveRates.loaded]).toEqual([null, false])
  })
})

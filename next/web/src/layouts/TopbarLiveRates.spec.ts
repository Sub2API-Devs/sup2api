import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import { defineComponent, h, ref, type Component } from 'vue'
import { provideViewport } from '@sub2api/ui'
import { i18n } from '@/i18n'
import type { Me, RateLive, UsageLive } from '@/api/types'
import { useAuthStore } from '@/stores/auth'
import { LIVE_RATES_POLL_MS, LIVE_RATES_TIMEOUT_MS } from '@/stores/liveRates'
import AppLayout from './AppLayout.vue'
import AppTopbar from './AppTopbar.vue'
import TopbarLiveRates from './TopbarLiveRates.vue'

const api = vi.hoisted(() => ({ get: vi.fn() }))
vi.mock('@sub2api/host', async (original) => ({ ...(await original<object>()), api }))
vi.mock('@/stores/plugins', () => ({ usePluginStore: () => ({ refresh: () => Promise.resolve(), page: () => null }) }))
enableAutoUnmount(afterEach)

const LIVE: RateLive = { concurrency: 3, rpm: 19, tpm: 99300 }
const HINT = 'TPM 统计近 1 分钟内结束的请求的非缓存输入 + 输出，不含进行中的请求和缓存 Token。'
const PILL = '[data-testid="topbar-live-rates"]'

/** What GET /usage/live answers next; every other path answers nothing. */
const answer = vi.fn<() => Promise<UsageLive | undefined>>()

let visibility: DocumentVisibilityState = 'visible'
function setVisibility(v: DocumentVisibilityState) {
  visibility = v
  document.dispatchEvent(new Event('visibilitychange'))
}

const Page = defineComponent({ template: '<div />' })
async function mountShell(component: Component, me: Partial<Me>) {
  const auth = useAuthStore()
  auth.me = { email: 'a@x', roles: [], permissions: [], ...me } as unknown as Me
  auth.balance = '853423.06'
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:pathMatch(.*)*', component: Page }] })
  await router.push('/dashboard')
  const wrapper = mount(component, { global: { plugins: [i18n, router], stubs: { ChangePasswordDialog: true, AppSidebar: true } } })
  await flushPromises()
  return { wrapper, router }
}
async function mountPill() {
  const wrapper = mount(TopbarLiveRates, { attachTo: document.body, global: { plugins: [i18n] } })
  await flushPromises()
  return wrapper
}
type Wrapper = Awaited<ReturnType<typeof mountPill>>
const figures = (w: Pick<Wrapper, 'get'>) => ['concurrency', 'rpm', 'tpm'].map((k) => w.get(`[data-testid="topbar-live-${k}"]`).text())
const detail = () => document.querySelector('[data-testid="topbar-live-rates-detail"]')
const exact = () => [...detail()!.querySelectorAll('dd')].map((d) => d.textContent)

beforeEach(() => {
  vi.useFakeTimers()
  vi.spyOn(document, 'visibilityState', 'get').mockImplementation(() => visibility)
  visibility = 'visible'
  api.get.mockReset().mockImplementation((path: string) => (path === '/usage/live' ? answer() : Promise.resolve(undefined)))
  answer.mockReset().mockResolvedValue({ live: LIVE })
  setActivePinia(createPinia())
  i18n.global.locale.value = 'zh'
})
afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('who sees the live rates', () => {
  it.each([
    ['a plain user', { permissions: ['usage:self:read'] }],
    ['a sub-admin without the site usage', { permissions: ['user:read', 'account:read'] }]
  ])('neither shows them to %s nor asks for them', async (_, me) => {
    const { wrapper } = await mountShell(AppTopbar, me)
    await vi.advanceTimersByTimeAsync(LIVE_RATES_POLL_MS * 4)
    expect(wrapper.find(PILL).exists()).toBe(false)
    expect(wrapper.find('a[href="/me/wallet"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="topbar-email"]').classes()).toContain('md:block')
    expect(wrapper.get('[data-testid="topbar-balance-label"]').classes()).toEqual([])
    expect(answer).not.toHaveBeenCalled()
  })

  it.each([
    ['usage:all:read', { permissions: ['usage:all:read'] }],
    ['a superuser', { superuser: true }]
  ])('shows them right before the balance to %s', async (_, me) => {
    const { wrapper } = await mountShell(AppTopbar, me)
    expect(answer).toHaveBeenCalledTimes(1)
    const before = wrapper.get('a[href="/me/wallet"]').element.previousElementSibling
    expect(before?.querySelector(PILL)).toBe(wrapper.get(PILL).element)
    // The email and the balance's label wait for a wide screen, so the title
    // keeps its room; the balance is still named.
    const balance = wrapper.get('a[href="/me/wallet"]')
    expect(balance.attributes('aria-label')).toMatch(/^余额 \S*853,423\.06$/)
    expect(balance.text()).toBe(balance.attributes('aria-label'))
    expect(wrapper.get('[data-testid="topbar-balance-label"]').classes()).toEqual(['hidden', 'xl:inline'])
    expect(wrapper.get('[data-testid="topbar-email"]').classes()).toContain('2xl:block')
    expect(figures(wrapper)).toEqual(['3', '19', '99.3K'])
  })

  it('stops asking once the permission is withdrawn', async () => {
    const { wrapper } = await mountShell(AppTopbar, { permissions: ['usage:all:read'] })
    useAuthStore().me = { email: 'a@x', roles: [], permissions: [] } as unknown as Me
    await vi.advanceTimersByTimeAsync(LIVE_RATES_POLL_MS * 4)
    expect(wrapper.find(PILL).exists()).toBe(false)
    expect(answer).toHaveBeenCalledTimes(1)
  })

  it('neither mounts nor asks on a phone screen, and reads at once when it widens', async () => {
    const compact = ref(true)
    const Shell: Component = {
      setup() {
        provideViewport({ compact })
        return () => h(AppTopbar)
      }
    }
    const { wrapper } = await mountShell(Shell, { permissions: ['usage:all:read'] })
    await vi.advanceTimersByTimeAsync(LIVE_RATES_POLL_MS * 4)
    expect(wrapper.find(PILL).exists()).toBe(false)
    expect(answer).not.toHaveBeenCalled()

    compact.value = false
    await flushPromises()
    expect(figures(wrapper)).toEqual(['3', '19', '99.3K'])
    expect(answer).toHaveBeenCalledTimes(1)

    compact.value = true
    await vi.advanceTimersByTimeAsync(LIVE_RATES_POLL_MS * 4)
    expect(wrapper.find(PILL).exists()).toBe(false)
    expect(answer).toHaveBeenCalledTimes(1)
  })
})

describe('figures', () => {
  it('shows compact figures, the exact ones and what they are on focus', async () => {
    const wrapper = await mountPill()
    const pill = wrapper.get(PILL)
    expect(pill.classes()).toContain('tabular-nums')
    expect(pill.attributes('aria-label')).toBe('全站实时速率')
    expect(pill.text()).toContain('并发')
    await pill.trigger('focusin')
    expect(exact()).toEqual(['3', '19', '99,300'])
    expect(detail()!.textContent).toContain(HINT)
    expect(detail()!.textContent).not.toContain('实时计数暂不可用')
  })

  it('opens the card on hover, in English under the English locale', async () => {
    i18n.global.locale.value = 'en'
    const wrapper = await mountPill()
    expect(wrapper.get(PILL).text()).toContain('Conc')
    await wrapper.trigger('mouseenter')
    await vi.advanceTimersByTimeAsync(150)
    expect(detail()!.textContent).toContain('Site live throughput')
    expect(detail()!.textContent).toContain('Requests / min (RPM)')
    expect(detail()!.textContent).toContain('TPM counts uncached input + output tokens of requests finished in the last minute, excluding in-flight requests and cached tokens.')
  })

  it('shows a quiet site as 0', async () => {
    answer.mockResolvedValue({ live: { rpm: 0, tpm: 0, concurrency: 0 } })
    expect(figures(await mountPill())).toEqual(['0', '0', '0'])
  })

  it.each([
    ['the counters are left out', () => Promise.resolve({})],
    ['there is no body', () => Promise.resolve(undefined)],
    ['the request fails', () => Promise.reject(new Error('503'))]
  ])('shows — when %s, and the figures again once they are back', async (_, broken) => {
    answer.mockImplementationOnce(broken)
    const wrapper = await mountPill()
    expect(figures(wrapper)).toEqual(['—', '—', '—'])
    await wrapper.get(PILL).trigger('focusin')
    expect(exact()).toEqual(['—', '—', '—'])
    expect(detail()!.textContent).toContain('实时计数暂不可用')
    await vi.advanceTimersByTimeAsync(LIVE_RATES_POLL_MS)
    expect(figures(wrapper)).toEqual(['3', '19', '99.3K'])
    expect(detail()!.textContent).not.toContain('实时计数暂不可用')
  })
})

describe('polling', () => {
  it('reads every 5 s, never two at once, and keeps the last figures meanwhile', async () => {
    expect(LIVE_RATES_POLL_MS).toBe(5000)
    const wrapper = await mountPill()
    expect(api.get).toHaveBeenCalledWith('/usage/live', undefined, { timeoutMs: LIVE_RATES_TIMEOUT_MS })
    let release: (v: UsageLive) => void = () => {}
    answer.mockImplementationOnce(() => new Promise((r) => (release = r)))
    await vi.advanceTimersByTimeAsync(4999)
    expect(answer).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(1)
    expect(answer).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(30_000)
    expect(answer).toHaveBeenCalledTimes(2)
    expect(figures(wrapper)).toEqual(['3', '19', '99.3K'])
    release({ live: { concurrency: 4, rpm: 20, tpm: 1_250_000 } })
    await flushPromises()
    expect(figures(wrapper)).toEqual(['4', '20', '1.25M'])
    await vi.advanceTimersByTimeAsync(5000)
    expect(answer).toHaveBeenCalledTimes(3)
  })

  it('skips the reads due while the page is hidden and makes one up when it is shown again', async () => {
    const wrapper = await mountPill()
    await vi.advanceTimersByTimeAsync(1000)
    setVisibility('hidden')
    await vi.advanceTimersByTimeAsync(30_000)
    expect(answer).toHaveBeenCalledTimes(1)
    expect(vi.getTimerCount()).toBe(0)
    expect(figures(wrapper)).toEqual(['3', '19', '99.3K'])
    setVisibility('visible')
    await flushPromises()
    expect(answer).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(5000)
    expect(answer).toHaveBeenCalledTimes(3)
  })

  it('asks nothing extra after a glance away that missed no read', async () => {
    await mountPill()
    await vi.advanceTimersByTimeAsync(1000)
    setVisibility('hidden')
    await vi.advanceTimersByTimeAsync(3000)
    setVisibility('visible')
    await flushPromises()
    expect(answer).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(1000)
    expect(answer).toHaveBeenCalledTimes(2)
  })

  it('reads once on a page opened hidden, then waits until it is shown', async () => {
    visibility = 'hidden'
    await mountPill()
    await vi.advanceTimersByTimeAsync(30_000)
    expect(answer).toHaveBeenCalledTimes(1)
    setVisibility('visible')
    await flushPromises()
    expect(answer).toHaveBeenCalledTimes(2)
  })

  it('stops with the component', async () => {
    const wrapper = await mountPill()
    wrapper.unmount()
    expect(vi.getTimerCount()).toBe(0)
    setVisibility('visible')
    await vi.advanceTimersByTimeAsync(30_000)
    expect(answer).toHaveBeenCalledTimes(1)
  })

  it('stays mounted with its figures from page to page', async () => {
    const { wrapper, router } = await mountShell(AppLayout, { permissions: ['usage:all:read'] })
    const pill = wrapper.get(PILL).element
    for (const path of ['/accounts', '/users']) {
      await router.push(path)
      await flushPromises()
      expect(wrapper.get(PILL).element).toBe(pill)
      expect(figures(wrapper)).toEqual(['3', '19', '99.3K'])
    }
    expect(answer).toHaveBeenCalledTimes(1)
  })
})

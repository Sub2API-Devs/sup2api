import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent, h, ref } from 'vue'
import { MAX_ACCOUNT_BATCH, type PluginHost } from '@sub2api/host'
import CodexResetBadge from './CodexResetBadge.vue'
import { invalidateAutomation, resolveEffectivePolicy } from './automation'
import { setHost } from './host'
import { requestResetCount, resetCount } from './resetCount'

// Three rows rendered in one tick share one POST /reset-credits/summary and
// one POST /automation/summary; a row without a cached count or full-window
// credits chip shows nothing; a click opens the details.
let calls: Array<{ path: string; body: any }>

function fakeHost(summary: Record<string, unknown>, autoAccounts: Record<string, unknown> = {}): PluginHost {
  const post = vi.fn(async (path: string, body?: any) => {
    calls.push({ path, body })
    if (path === '/reset-credits/summary') return { accounts: summary }
    if (path === '/automation/summary') {
      return {
        defaults: { auto_reset_enabled: false, auto_reset_threshold_dir: 'gte', auto_reset_days: 3, auto_credits_enabled: false },
        accounts: autoAccounts
      }
    }
    return { available_count: 0, credits: [] }
  })
  return {
    t: (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key),
    i18n: { locale: ref('en'), formatDateTime: (v: unknown) => `AT(${v})`, t: (k: string) => k, text: (v: unknown) => String(v ?? '') },
    can: () => true,
    permissions: { hasAction: () => true },
    api: { get: vi.fn() },
    pluginApi: { post }
  } as unknown as PluginHost
}

let wrapper: VueWrapper | null = null
afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  invalidateAutomation()
  setHost(null)
})

const Rows = defineComponent({
  props: { ids: { type: Array as () => number[], required: true } },
  setup: (p) => () => h('div', p.ids.map((id) => h(CodexResetBadge, { key: id, account: { id, name: `a${id}` } })))
})

describe('CodexResetBadge', () => {
  it('asks once for every row of the page and shows the known counts', async () => {
    calls = []
    setHost(fakeHost({ '1': { available_count: 2, updated_at: 1 }, '2': { available_count: 0, updated_at: 1 } }))
    wrapper = mount(Rows, { props: { ids: [1, 2, 3] }, attachTo: document.body })
    await flushPromises()
    expect(calls).toEqual([
      { path: '/reset-credits/summary', body: { account_ids: [1, 2, 3] } },
      { path: '/automation/summary', body: { account_ids: [1, 2, 3] } }
    ])
    const badges = wrapper.findAll('[data-testid="codex-reset-badge"]')
    expect(badges.map((b) => b.text())).toEqual(['reset.badge:{"n":2}', 'reset.badge:{"n":0}'])
  })

  it('renders lightning auto-reset marker, full-window credits active/shield chips, and rich multi-line tooltip', async () => {
    calls = []
    const fullQuota = { windows: [{ key: '5h', utilization: 100, resets_at: '2026-12-23T00:00:00Z' }] }
    const partialQuota = { windows: [{ key: '5h', utilization: 45, resets_at: '2026-12-23T00:00:00Z' }] }
    setHost(
      fakeHost(
        { '201': { available_count: 2, updated_at: 1 }, '202': { available_count: 0, updated_at: 1 } },
        {
          '201': {
            policy: resolveEffectivePolicy({ auto_reset_mode: 'on', auto_reset_days: 2, auto_credits_mode: 'off' }),
            credits: { has_credits: true, unlimited: false, balance: '120.0', updated_at: 10 },
            last_event: { ts: 1700000000, kind: 'reset_ok', windows_reset: 2 }
          },
          '202': {
            policy: resolveEffectivePolicy({ auto_reset_mode: 'off', auto_credits_mode: 'on' }),
            credits: { has_credits: true, unlimited: false, balance: '340', updated_at: 10 }
          },
          '203': {
            policy: resolveEffectivePolicy({ auto_credits_mode: 'on' }),
            credits: { has_credits: true, unlimited: false, balance: '50', updated_at: 10 }
          }
        }
      )
    )

    const QuotaRows = defineComponent({
      setup: () => () =>
        h('div', [
          h(CodexResetBadge, { account: { id: 201, name: 'shielded', quota: fullQuota } }),
          h(CodexResetBadge, { account: { id: 202, name: 'burning', quota: fullQuota } }),
          h(CodexResetBadge, { account: { id: 203, name: 'partial', quota: partialQuota } })
        ])
    })
    wrapper = mount(QuotaRows, { attachTo: document.body })
    await flushPromises()

    const resetBadges = wrapper.findAll('[data-testid="codex-reset-badge"]')
    expect(resetBadges).toHaveLength(2)
    expect(resetBadges[0].attributes('data-auto-reset')).toBe('on')
    expect(resetBadges[0].text()).toBe('reset.badgeAuto:{"n":2}')
    expect(resetBadges[0].attributes('title')).toContain('automation.tooltipResetOn')
    expect(resetBadges[0].attributes('title')).toContain('AT(1700000000000)')

    expect(resetBadges[1].attributes('data-auto-reset')).toBeUndefined()
    expect(resetBadges[1].text()).toBe('reset.badge:{"n":0}')

    // Full-window credits chips: 201 shows shield chip (neutral), 202 shows active credits balance chip (info), 203 (not full) shows none
    const creditBadges = wrapper.findAll('[data-testid="codex-credits-badge"]')
    expect(creditBadges).toHaveLength(2)
    expect(creditBadges[0].text()).toBe('automation.badgeCreditsShielded')
    expect(creditBadges[1].text()).toBe('automation.badgeCreditsBalance:{"balance":"340"}')
  })

  it('opens the reset details in a dialog', async () => {
    calls = []
    setHost(fakeHost({ '7': { available_count: 1, updated_at: 1 } }))
    wrapper = mount(Rows, { props: { ids: [7] }, attachTo: document.body })
    await flushPromises()
    await wrapper.get('[data-testid="codex-reset-badge"] button').trigger('click')
    await flushPromises()
    expect(document.body.querySelector('[data-testid="codex-reset-tab"]')).not.toBeNull()
    expect(calls).toContainEqual({ path: '/reset-credits/list', body: { account_id: 7 } })
    // The tab's subscription card reads the cached snapshot, never the list route.
    expect(calls).toContainEqual({ path: '/subscription/summary', body: { account_ids: [7] } })
  })

  it('splits a tick of more than MAX_ACCOUNT_BATCH ids into several requests, and keeps the counts when one fails', async () => {
    calls = []
    const ids = Array.from({ length: MAX_ACCOUNT_BATCH + 1 }, (_, i) => 1000 + i)
    setHost(fakeHost({ '1000': { available_count: 3, updated_at: 1 } }))
    ids.forEach(requestResetCount)
    await flushPromises()
    expect(calls.map((c) => c.body.account_ids.length)).toEqual([MAX_ACCOUNT_BATCH, 1])
    expect(resetCount(1000)).toBe(3)
    const failing = fakeHost({})
    vi.mocked(failing.pluginApi.post).mockRejectedValue(new Error('down'))
    setHost(failing)
    requestResetCount(1000)
    await flushPromises()
    expect(resetCount(1000)).toBe(3)
  })

  it('syncs setResetCount from /reset-credits/list and forwards @changed when a reset credit is redeemed', async () => {
    calls = []
    let listCount = 2
    const post = vi.fn(async (path: string, body?: any) => {
      calls.push({ path, body })
      if (path === '/reset-credits/summary') return { accounts: { '88': { available_count: 1, updated_at: 1 } } }
      if (path === '/reset-credits/list') {
        return {
          available_count: listCount,
          credits: listCount > 0 ? [{ id: 'rc-1', status: 'available', title: 'Full reset' }] : []
        }
      }
      if (path === '/reset-credits/consume') {
        listCount = 1
        return { windows_reset: 2, account_restored: true, usage_refreshed: false }
      }
      return {}
    })
    setHost({
      t: (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key),
      i18n: { locale: ref('en'), formatDateTime: (v: unknown) => String(v), t: (k: string) => k, text: (v: unknown) => String(v ?? '') },
      can: () => true,
      permissions: { hasAction: () => true },
      confirm: vi.fn(async () => true),
      toast: vi.fn(),
      api: { get: vi.fn() },
      pluginApi: { post }
    } as unknown as PluginHost)

    wrapper = mount(CodexResetBadge, { props: { account: { id: 88, name: 'Acct88' } }, attachTo: document.body })
    await flushPromises()
    expect(resetCount(88)).toBe(1)

    await wrapper.get('[data-testid="codex-reset-badge"] button').trigger('click')
    await flushPromises()
    // /reset-credits/list returned available_count=2 -> setResetCount updated badge live!
    expect(resetCount(88)).toBe(2)

    const useBtn = document.body.querySelector('[data-testid="codex-reset-use-next"]') as HTMLButtonElement | null
    expect(useBtn).not.toBeNull()
    useBtn!.click()
    await flushPromises()

    expect(resetCount(88)).toBe(1)
    expect(wrapper.emitted('changed')).toHaveLength(1)
  })
})

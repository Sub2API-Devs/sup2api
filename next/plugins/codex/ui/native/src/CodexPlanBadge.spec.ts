import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent, h, ref } from 'vue'
import { SBadge, SChip, SDateTime } from '@sub2api/ui'
import type { PluginHost } from '@sub2api/host'
import CodexPlanBadge from './CodexPlanBadge.vue'
import CodexSubscriptionCard from './CodexSubscriptionCard.vue'
import { setHost } from './host'
import { expiryOf, planTone, shortPlanLabel } from './subscription'

// Every row of the page shares one POST /subscription/summary; each state of
// the design (docs/PLUGIN-CODEX.md §8.3) gets its text, tone and title.
const NOW = new Date(2026, 11, 21, 12, 0, 0).getTime()
const HOUR = 3_600_000
const DAY = 24 * HOUR
const iso = (ms: number) => new Date(ms).toISOString()

let calls: Array<{ path: string; body: any }>

function fakeHost(accounts: Record<string, unknown>, can = true): PluginHost {
  const post = vi.fn(async (path: string, body?: any) => {
    calls.push({ path, body })
    return { accounts }
  })
  return {
    t: (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key),
    i18n: { locale: ref('en'), formatDateTime: (v: unknown) => `at(${v})`, t: (k: string) => k, text: (v: unknown) => String(v ?? '') },
    can: () => can,
    permissions: { hasAction: () => true },
    api: { get: vi.fn() },
    pluginApi: { post }
  } as unknown as PluginHost
}

let wrapper: VueWrapper | null = null
beforeEach(() => {
  calls = []
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(NOW)
})
afterEach(() => {
  wrapper?.unmount()
  wrapper = null
  setHost(null)
  vi.useRealTimers()
})

const Rows = defineComponent({
  props: { ids: { type: Array as () => number[], required: true } },
  setup: (p) => () => h('div', p.ids.map((id) => h(CodexPlanBadge, { key: id, account: { id } })))
})

const SNAPSHOTS: Record<string, { plan?: string; active_until?: string; verified_at?: number }> = {
  '1': { plan: 'plus', active_until: iso(NOW + 23 * DAY) },
  '2': { plan: 'pro', active_until: iso(NOW + 5 * DAY) },
  '3': { plan: 'prolite', active_until: iso(NOW + 5 * HOUR) },
  '4': { plan: 'plus', active_until: iso(NOW + 20 * HOUR) },
  '5': { plan: 'plus', active_until: iso(NOW - 3 * DAY) },
  '6': { plan: 'free', active_until: iso(NOW - 19 * DAY) },
  '7': { plan: 'free' },
  '8': { plan: 'plus' },
  '10': { plan: 'business', active_until: iso(NOW + 18 * DAY) },
  '11': { plan: 'custom_tier_super_long' },
  '69': { plan: 'pro', active_until: iso(NOW - 2 * DAY), verified_at: Math.floor((NOW - HOUR) / 1000) }
}

async function mountRows(ids: number[]) {
  setHost(fakeHost(SNAPSHOTS))
  wrapper = mount(Rows, { props: { ids } })
  await flushPromises()
  return wrapper
}

function row(w: VueWrapper, i: number) {
  const el = w.findAllComponents(CodexPlanBadge)[i]
  const chip = el.findComponent(SChip)
  const badge = el.findComponent(SBadge)
  const exp = el.find('[data-testid="codex-plan-expiry"]')
  return {
    state: el.get('[data-testid="codex-plan-badge"]').attributes('data-state'),
    title: el.get('[data-testid="codex-plan-badge"]').attributes('title') ?? '',
    plan: chip.text(),
    planTone: chip.props('tone'),
    dashed: chip.classes().includes('codex-plan-unknown'),
    expiry: exp.exists() ? exp.text() : null,
    expiryTone: badge.exists() ? badge.props('tone') : null
  }
}

describe('CodexPlanBadge', () => {
  it('asks once for every row of the page', async () => {
    await mountRows([1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11])
    expect(calls).toEqual([{ path: '/subscription/summary', body: { account_ids: [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11] } }])
  })

  it('shows the days left: gray beyond 7 days, amber within', async () => {
    const w = await mountRows([1, 2])
    expect(row(w, 0)).toMatchObject({ state: 'ok', plan: 'plan.plus', planTone: 'info', expiry: 'subscription.left:{"n":23}', expiryTone: null })
    expect(row(w, 0).title).toContain('subscription.untilTitle')
    expect(row(w, 1)).toMatchObject({ state: 'soon', plan: 'plan.pro', planTone: 'accent', expiry: 'subscription.left:{"n":5}', expiryTone: 'warning' })
  })

  it('says today or tomorrow in red within 24 hours', async () => {
    const w = await mountRows([3, 4])
    expect(row(w, 0)).toMatchObject({ state: 'imminent', plan: 'plan.prolite', planTone: 'accent', expiry: 'subscription.today', expiryTone: 'danger' })
    expect(row(w, 1)).toMatchObject({ state: 'imminent', expiry: 'subscription.tomorrow', expiryTone: 'danger' })
  })

  it('marks a passed end of a paid plan as to verify when unverified since expiry, and active (plain gray) when verified upstream after expiry', async () => {
    const w = await mountRows([5, 69])
    const rUnverified = row(w, 0)
    expect(rUnverified).toMatchObject({ state: 'unverified', expiry: 'subscription.unverified', expiryTone: 'warning' })
    expect(rUnverified.title).toContain(`subscription.unverifiedTitle:{"date":"at(${NOW - 3 * DAY})"}`)

    const rActive = row(w, 1)
    expect(rActive).toMatchObject({ state: 'active', plan: 'plan.pro', planTone: 'accent', expiry: 'subscription.active', expiryTone: null })
    expect(rActive.title).toContain(`subscription.activeTitle:{"date":"at(${NOW - 2 * DAY})"}`)
  })

  it('says a free plan after a paid period has ended, and shows a never-paid free plan alone', async () => {
    const w = await mountRows([6, 7])
    expect(row(w, 0)).toMatchObject({ state: 'ended', plan: 'plan.free', planTone: 'neutral', expiry: 'subscription.ended', expiryTone: 'danger' })
    expect(row(w, 0).title).toContain(`subscription.endedTitle:{"date":"at(${NOW - 19 * DAY})"}`)
    expect(row(w, 1)).toMatchObject({ state: 'none', plan: 'plan.free', expiry: null })
  })

  it('shows "ends —" for a known plan without an end, and a dashed unknown plan without either', async () => {
    const w = await mountRows([8, 9])
    expect(row(w, 0)).toMatchObject({ state: 'undated', expiry: 'subscription.undated', expiryTone: null, dashed: false })
    expect(row(w, 0).title).toContain('subscription.undatedTitle')
    expect(row(w, 1)).toMatchObject({ state: 'none', plan: 'subscription.unknownPlan', dashed: true, expiry: null })
  })

  it('colours workspace plans primary and cuts long unknown plan names', async () => {
    const w = await mountRows([10, 11])
    expect(row(w, 0)).toMatchObject({ plan: 'plan.business', planTone: 'primary', expiry: 'subscription.left:{"n":18}' })
    expect(row(w, 1).plan).toBe('Custom Tier…')
    expect(row(w, 1).title).toContain('Custom Tier Super Long')
  })
})

describe('CodexPlanBadge before an answer', () => {
  function pendingHost() {
    let settle!: { resolve: (v: unknown) => void; reject: (e: unknown) => void }
    const post = vi.fn(
      (path: string, body?: any) =>
        new Promise((resolve, reject) => {
          calls.push({ path, body })
          settle = { resolve, reject }
        })
    )
    setHost({ ...fakeHost({}), pluginApi: { post } } as unknown as PluginHost)
    return () => settle
  }

  it('renders nothing while the request is pending, then the unknown plan once answered', async () => {
    const settle = pendingHost()
    wrapper = mount(Rows, { props: { ids: [201] } })
    await flushPromises()
    expect(calls).toEqual([{ path: '/subscription/summary', body: { account_ids: [201] } }])
    expect(wrapper.find('[data-testid="codex-plan-badge"]').exists()).toBe(false)
    expect(wrapper.text()).toBe('')
    settle().resolve({ accounts: {} })
    await flushPromises()
    expect(row(wrapper, 0)).toMatchObject({ state: 'none', plan: 'subscription.unknownPlan', dashed: true })
  })

  it('renders nothing when the request fails', async () => {
    const settle = pendingHost()
    wrapper = mount(Rows, { props: { ids: [202] } })
    await flushPromises()
    settle().reject(new Error('down'))
    await flushPromises()
    expect(wrapper.find('[data-testid="codex-plan-badge"]').exists()).toBe(false)
    expect(wrapper.text()).toBe('')
  })

  it('keeps the detail card free of "unknown plan" until answered', async () => {
    const settle = pendingHost()
    wrapper = mount(CodexSubscriptionCard, { props: { accountId: 203 } })
    await flushPromises()
    expect(wrapper.text()).not.toContain('subscription.unknownPlan')
    expect(wrapper.find('[data-testid="codex-subscription-expiry"]').exists()).toBe(false)
    settle().resolve({ accounts: { '203': { plan: 'pro', active_until: iso(NOW + 23 * DAY) } } })
    await flushPromises()
    expect(wrapper.text()).toContain('plan.pro')
    expect(wrapper.get('[data-testid="codex-subscription-expiry"]').attributes('data-state')).toBe('ok')
  })
})

describe('subscription rules', () => {
  const t = (k: string) => k
  it('puts the thresholds at 7 days and 24 hours', () => {
    expect(expiryOf({ plan: 'plus', active_until: iso(NOW + 7 * DAY) }, NOW).state).toBe('soon')
    expect(expiryOf({ plan: 'plus', active_until: iso(NOW + 7 * DAY + 1000) }, NOW).state).toBe('ok')
    expect(expiryOf({ plan: 'plus', active_until: iso(NOW + DAY) }, NOW).state).toBe('imminent')
    expect(expiryOf({ plan: 'plus', active_until: iso(NOW) }, NOW).state).toBe('unverified')
    expect(expiryOf({ active_until: iso(NOW + 9 * DAY) }, NOW).state).toBe('ok')
    expect(expiryOf({ plan: 'plus', active_until: 'garbage' }, NOW).state).toBe('undated')
  })
  it('maps plan names and tones', () => {
    expect(shortPlanLabel(t, 'hc')).toBe('plan.enterprise')
    expect(shortPlanLabel(t, 'education')).toBe('plan.edu')
    expect(planTone('team')).toBe('primary')
    expect(planTone('edu')).toBe('primary')
    expect(planTone('mystery')).toBe('neutral')
  })
})

describe('CodexSubscriptionCard', () => {
  it('shows the plan and the end with its state', async () => {
    setHost(fakeHost({ '5': SNAPSHOTS['5'] }))
    wrapper = mount(CodexSubscriptionCard, { props: { accountId: 5 } })
    await flushPromises()
    expect(calls).toEqual([{ path: '/subscription/summary', body: { account_ids: [5] } }])
    expect(wrapper.text()).toContain('plan.plus')
    const exp = wrapper.get('[data-testid="codex-subscription-expiry"]')
    expect(exp.attributes('data-state')).toBe('unverified')
    expect(exp.text()).toContain('subscription.unverifiedDetail')
    expect(exp.find('.codex-strike').exists()).toBe(true)
  })

  it('shows active detail with last-period prefix and without strikethrough when a paid plan was verified after its billing date', async () => {
    setHost(fakeHost({ '69': SNAPSHOTS['69'] }))
    wrapper = mount(CodexSubscriptionCard, { props: { accountId: 69 } })
    await flushPromises()
    const exp = wrapper.get('[data-testid="codex-subscription-expiry"]')
    expect(exp.attributes('data-state')).toBe('active')
    expect(exp.text()).toContain('subscription.activePrefix')
    expect(exp.findComponent(SDateTime).props('value')).toBe(NOW - 2 * DAY)
    expect(exp.text()).toContain('· subscription.activeDetail')
    expect(exp.find('.codex-strike').exists()).toBe(false)
    expect(exp.findComponent(SBadge).exists()).toBe(false)
  })

  it('is hidden and asks nothing without codex:view', async () => {
    setHost(fakeHost({}, false))
    wrapper = mount(CodexSubscriptionCard, { props: { accountId: 5 } })
    await flushPromises()
    expect(calls).toEqual([])
    expect(wrapper.find('[data-testid="codex-subscription-card"]').exists()).toBe(false)
  })
})

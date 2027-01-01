import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import UserDashboard from './UserDashboard.vue'

const mocks = vi.hoisted(() => ({ get: vi.fn(), list: vi.fn(async () => ({ items: [] })), perms: new Set<string>(), auth: {} as { me?: object } }))
vi.mock('@sub2api/host', async (original) => ({ ...(await original<object>()), api: { get: mocks.get, list: mocks.list } }))
vi.mock('vue-router', () => ({ RouterLink: { props: ['to'], template: '<a><slot /></a>' } }))
vi.mock('@/stores/auth', async () => {
  const { reactive } = await import('vue')
  mocks.auth = reactive({})
  return {
    useAuthStore: () => Object.assign(mocks.auth, { has: (p: string | string[]) => [p].flat().some((k) => mocks.perms.has(k)), hasAction: (a: string) => [a, `${a}:own`].some((k) => mocks.perms.has(k)), balance: null, refreshBalance: vi.fn() })
  }
})
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ theme: 'light', menus: [] }) }))
vi.mock('@/components/stats/UsageCharts.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/components/plugin/PluginSlot.vue', () => ({ default: { template: '<div />' } }))
enableAutoUnmount(afterEach)

describe('user dashboard accounts card (T81)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    i18n.global.locale.value = 'zh'
    mocks.get.mockImplementation(async (path: string) => (path === '/accounts/summary' ? { total: 4, available: 0, auto_disabled: 3, disabled: 1 } : null))
  })

  it('shows a supplier the accounts in its scope by status, without usage permissions', async () => {
    mocks.perms = new Set(['account:read:own'])
    const w = mount(UserDashboard, { global: { plugins: [i18n] } })
    await flushPromises()
    expect(mocks.get).toHaveBeenCalledWith('/accounts/summary')
    const card = w.get('[data-testid="card-accounts"]')
    expect(card.text()).toContain('0/4')
    expect(card.text()).toContain(i18n.global.t('stats.admin.accountsSub', { auto: '3', disabled: '1' }))
  })

  it('has no accounts card without an account read permission', async () => {
    mocks.perms = new Set(['usage:self:read'])
    const w = mount(UserDashboard, { global: { plugins: [i18n] } })
    await flushPromises()
    expect(w.find('[data-testid="card-accounts"]').exists()).toBe(false)
    expect(mocks.get).not.toHaveBeenCalledWith('/accounts/summary')
  })
})

describe('user dashboard account limits', () => {
  const card = '[data-testid="dashboard-rate-limits"]'
  const render = async (before: object, answer: object | null) => {
    mocks.perms = new Set()
    mocks.auth.me = before
    mocks.get.mockImplementation(async (path: string) => (path === '/me' ? answer : null))
    const w = mount(UserDashboard, { global: { plugins: [i18n] } })
    await flushPromises()
    return w
  }

  it('shows a capped user its caps and use as /me has them now', async () => {
    const w = await render({ id: 1 }, { id: 1, rpm_limit: 60, live: { rpm: 51, tpm: 900, concurrency: 1 } })
    expect(w.get(card).findAll('[data-limit]').map((p) => p.text())).toEqual(['1', '51/60', '900'])
    mocks.get.mockImplementation(async (path: string) => (path === '/me' ? { id: 1, rpm_limit: 60, live: { rpm: 60, tpm: 0, concurrency: 0 } } : null))
    await w.setProps({ revision: 1 })
    await flushPromises()
    expect(w.get(`${card} [data-limit="rpm"]`).text()).toBe('60/60')
  })

  it('takes no room on the page without a cap', async () => {
    const w = await render({ id: 1 }, { id: 1, rpm_limit: 0, tpm_limit: 0, max_concurrency: 0, live: { rpm: 1, tpm: 1, concurrency: 1 } })
    expect(w.find(card).exists()).toBe(false)
  })
})

describe('user dashboard throughput', () => {
  const card = async (live?: object) => {
    mocks.perms = new Set(['usage:self:read'])
    mocks.get.mockImplementation(async (path: string) => (path === '/me/usage/overview' ? { yesterday: {}, last_30d: {}, last_5m: { requests: 12, tokens: 600 }, live } : null))
    const w = mount(UserDashboard, { global: { plugins: [i18n] } })
    await flushPromises()
    return w.get('[data-testid="card-throughput"]').text()
  }

  it('shows the last minute and the requests in flight when they are live', async () => {
    const text = await card({ rpm: 7, tpm: 900, concurrency: 0 })
    for (const s of ['7 RPM', '900 TPM · 近 1 分钟', '当前并发 0']) expect(text).toContain(s)
  })

  it('shows the average of the last 5 minutes otherwise', async () => {
    const text = await card()
    for (const s of ['2.4 RPM', '120 TPM · 近 5 分钟']) expect(text).toContain(s)
    expect(text).not.toContain('当前并发')
  })
})

import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { ref } from 'vue'
import { cleanup } from '@sub2api/ui/testing'
import { ApiError, type PluginHost } from '@sub2api/host'
import GrokBuildBillingTab from './GrokBuildBillingTab.vue'
import { setHost } from './host'

function makeHost(post: ReturnType<typeof vi.fn>) {
  const formatNumber = vi.fn((n: unknown, digits?: number) => Number(n).toFixed(digits ?? 0))
  const formatMoney = vi.fn((v: unknown, digits?: number) => `USD ${Number(v).toFixed(digits ?? 2)}`)
  const host = {
    t: (k: string, params?: Record<string, unknown>) =>
      params ? `${k}:${JSON.stringify(params)}` : k,
    i18n: {
      locale: ref('en'),
      t: (k: string) => k,
      text: (v: unknown) => String(v ?? ''),
      formatNumber,
      formatMoney,
      formatDateTime: (v: unknown) => `local ${v}`,
    },
    can: (permission: string) => permission !== 'grok_build:view',
    pluginApi: { post },
  } as unknown as PluginHost
  return { host, formatNumber, formatMoney }
}

afterEach(() => {
  setHost(null)
  cleanup()
})

describe('GrokBuildBillingTab', () => {
  it('explains the usage-limit pause and how a refresh lifts it', () => {
    const { host } = makeHost(vi.fn())
    setHost(host)
    const wrapper = mount(GrokBuildBillingTab, { props: { account: { id: 77 } } })
    expect(wrapper.get('[data-testid="grok-build-billing-limit-hint"]').text()).toContain('billing.limitHint')
  })

  it('drops the answer for an account no longer shown', async () => {
    let answer!: (v: unknown) => void
    setHost(makeHost(vi.fn(() => new Promise((resolve) => (answer = resolve)))).host)
    const wrapper = mount(GrokBuildBillingTab, { props: { account: { id: 77 } } })
    await wrapper.get('[data-testid="grok-build-billing-probe"]').trigger('click')
    await wrapper.setProps({ account: { id: 78 } })
    answer({ plan: 'SuperGrok' })
    await flushPromises()
    expect(wrapper.text()).not.toContain('SuperGrok')
  })

  it('probes billing and formats numbers and money via host.i18n', async () => {
    const post = vi.fn().mockResolvedValue({
      plan: 'SuperGrok',
      usage_percent: 42.5,
      monthly_limit_cents: 15000,
      used_cents: 3250,
      prepaid_balance_cents: 1850,
      period_start: '2027-01-13T00:00:00Z',
      weekly_status_code: 200,
      monthly_status_code: 200,
    })
    const { host, formatNumber, formatMoney } = makeHost(post)
    setHost(host)

    const wrapper = mount(GrokBuildBillingTab, {
      props: { account: { id: 77 } },
    })

    await wrapper.get('[data-testid="grok-build-billing-probe"]').trigger('click')
    await flushPromises()

    expect(post).toHaveBeenCalledWith('/billing/probe', { account_id: 77 })
    expect(formatNumber).toHaveBeenCalledWith(42.5, 1)
    expect(formatMoney).toHaveBeenCalledWith(32.5, 2)
    expect(formatMoney).toHaveBeenCalledWith(150, 2)
    expect(formatMoney).toHaveBeenCalledWith(18.5, 2)
    expect(wrapper.text()).toContain('SuperGrok')
    expect(wrapper.text()).toContain('42.5%')
    expect(wrapper.text()).toContain('USD 32.50 / USD 150.00')
    expect(wrapper.text()).toContain('USD 18.50')
    expect(wrapper.text()).toContain('local 2027-01-13T00:00:00Z ~ -')
    expect(wrapper.find('[data-testid="grok-build-billing-status-alert"]').exists()).toBe(false)
  })

  it('shows SAlert when weekly_status_code or monthly_status_code is non-2xx', async () => {
    const post = vi.fn().mockResolvedValue({
      weekly_status_code: 401,
      monthly_status_code: 500,
    })
    const { host } = makeHost(post)
    setHost(host)

    const wrapper = mount(GrokBuildBillingTab, {
      props: { account: { id: 88 } },
    })

    await wrapper.get('[data-testid="grok-build-billing-probe"]').trigger('click')
    await flushPromises()

    const alert = wrapper.get('[data-testid="grok-build-billing-status-alert"]')
    expect(alert.attributes('role')).toBe('alert')
    expect(alert.text()).toContain('"weekly":401')
    expect(alert.text()).toContain('"monthly":500')
  })

  it.each([
    ['account_not_migrated', 'billing.notMigrated'],
    ['hub_not_configured', 'billing.notConnected'],
  ])('says what to do first on %s', async (code, hint) => {
    const { host } = makeHost(vi.fn().mockRejectedValue(new ApiError(400, { code, message: 'x' })))
    setHost(host)
    const wrapper = mount(GrokBuildBillingTab, { props: { account: { id: 88 } } })
    await wrapper.get('[data-testid="grok-build-billing-probe"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="grok-build-billing-setup"]').text()).toBe(hint)
    expect(wrapper.find('[data-testid="grok-build-billing-error"]').exists()).toBe(false)
  })

  it('shows another failure in the language of the console', async () => {
    const { host } = makeHost(vi.fn().mockRejectedValue(new ApiError(502, { code: 'hub_unreachable', message: 'cannot reach / 无法连接' })))
    setHost(host)
    const wrapper = mount(GrokBuildBillingTab, { props: { account: { id: 88 } } })
    await wrapper.get('[data-testid="grok-build-billing-probe"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="grok-build-billing-error"]').text()).toBe('cannot reach')
  })
})

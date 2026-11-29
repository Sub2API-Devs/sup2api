import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { ref } from 'vue'
import type { PluginHost } from '@sub2api/host'
import GrokBuildBillingTab from './GrokBuildBillingTab.vue'
import { setHost } from './host'

describe('GrokBuildBillingTab', () => {
  it('probes billing and renders SuperGrok summary', async () => {
    const post = vi.fn().mockResolvedValue({
      plan: 'SuperGrok',
      usage_percent: 42.5,
      monthly_limit_cents: 15000,
      used_cents: 3250,
      prepaid_balance: 18.5,
      weekly_status_code: 200,
      monthly_status_code: 200,
    })
    setHost({
      t: (k: string) => k,
      i18n: { locale: ref('en'), t: (k: string) => k, text: (v: unknown) => String(v ?? '') },
      pluginApi: { post },
    } as unknown as PluginHost)

    const wrapper = mount(GrokBuildBillingTab, {
      props: { account: { id: 77 } },
    })

    await wrapper.find('button').trigger('click')
    await flushPromises()

    expect(post).toHaveBeenCalledWith('/billing/probe', { account_id: 77 })
    expect(wrapper.text()).toContain('SuperGrok')
    expect(wrapper.text()).toContain('42.5%')
    expect(wrapper.text()).toContain('$32.50 / $150.00')
    expect(wrapper.text()).toContain('$18.50')
  })
})

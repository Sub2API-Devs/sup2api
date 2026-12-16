import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import '@sub2api/ui'
import { codexAccount, fixtureHost, result, stubs } from './test.fixture'
import { defaultConfig, type AccountOverride } from './host'

// The account detail tab: the highest-probability model with its Top-3,
// the summary and source, the account override saved inline, and runs.
enableAutoUnmount(afterEach)
afterEach(async () => (await import('./host')).setHost(null))

function routes(over: { override?: AccountOverride | null } = {}) {
  let override = over.override ?? null
  const r = {
    'GET /catalog': () => ({ groups: [{ id: 1, name: 'codex-pool' }], accounts: [codexAccount(109, 'codex-team-02', ['gpt-6.3-astra', 'gpt-6.2-astra', 'gpt-6-luna'])] }),
    'GET /config': () => ({ version: 4, updated_at: 1, config: { ...defaultConfig(), accounts: override ? { '109': override } : {} } }),
    'GET /results': () => ({
      stats: { total: 2, matched: 1, mismatched: 1, insufficient: 0, pending: 0, running: 0, error: 0 },
      items: [result({}), result({ model: 'gpt-6.2-astra', state: 'matched', top_model: 'gpt-6.2-astra', top_probability: 0.968, top_candidates: [], checked_at: new Date(Date.now() - 3600_000).toISOString() })],
      page: { page: 1, page_size: 200, total: 2 }
    }),
    'PUT /accounts/override': vi.fn((b: any) => {
      override = b.mode === 'follow' ? null : { mode: b.mode, models: b.models ?? [] }
      return { version: 5, updated_at: 2, override }
    }),
    'POST /run': vi.fn(() => ({ queued: 2 }))
  }
  return r
}

async function mountTab(r: ReturnType<typeof routes>) {
  vi.resetModules()
  const f = fixtureHost(r)
  ;(await import('./host')).setHost(f.host)
  const { default: Tab } = await import('./ModelCheckAccountTab.vue')
  const w = mount(Tab, { props: { account: { id: 109, name: 'codex-team-02' } }, global: { stubs } })
  await flushPromises()
  return { w, ...f }
}

describe('ModelCheckAccountTab', () => {
  it('shows the summary and the highest-probability model with its Top-3', async () => {
    const { w, api } = await mountTab(routes())
    expect(api.get).toHaveBeenCalledWith('/results', { account_id: '109', page_size: '200' })
    expect(w.get('[data-testid="mc-tab-summary"]').text()).toBe('Fingerprint 1/2 matched')
    expect(w.text()).toContain('Configured by: its groups’ rules')
    expect(w.text()).toContain('gpt-5.5')
    expect(w.text()).toContain('91.2%')
    expect(w.text()).toContain('Top-3: gpt-5.5 91.2% · gpt-5.6-luna 6.1% · gpt-4o 1.9%')
    expect(w.text()).toContain('96.8%')
    // checked_at as unix seconds or as RFC 3339: both read as a time, so both rows offer a recheck.
    expect(w.findAll('button').filter((b) => b.text() === 'Recheck')).toHaveLength(2)
  })

  it('shows a verdict without a confidence as insufficient samples, with no percentage', async () => {
    const r = routes()
    r['GET /results'] = () => ({
      stats: { total: 1, matched: 0, mismatched: 0, insufficient: 1, pending: 0, running: 0, error: 0 },
      items: [result({ state: 'insufficient', top_model: 'gpt-5.6-luna', top_probability: 0, probability_status: 'uncalibrated', valid_samples: 2, top_candidates: [{ model: 'gpt-5.6-luna', probability: 0, score: 1 }] })],
      page: { page: 1, page_size: 200, total: 1 }
    })
    const { w } = await mountTab(r)
    expect(w.text()).toContain('Insufficient samples')
    expect(w.text()).toContain('gpt-5.6-luna')
    expect(w.get('[data-testid="mc-no-confidence"]').text()).toBe('Confidence unavailable · based on 2/3 valid samples')
    expect(w.text()).not.toMatch(/\d%/)
    expect(w.text()).not.toContain('Top-3')
  })

  it('saves the account override inline and reloads', async () => {
    const r = routes()
    const { w, api } = await mountTab(r)
    await w.get('[data-testid="mc-configure"]').trigger('click')
    w.findComponent({ name: 'SRadioGroup' }).vm.$emit('update:modelValue', 'custom')
    await flushPromises()
    // The models tick from the account's inspectable models; the ones checked start ticked.
    const luna = w.findAllComponents({ name: 'SCheckbox' }).find((c) => c.text() === 'gpt-6-luna')!
    luna.vm.$emit('update:modelValue', true)
    await flushPromises()
    api.get.mockClear()
    await w.get('[data-testid="mc-panel-save"]').trigger('click')
    await flushPromises()
    expect(api.put).toHaveBeenCalledWith('/accounts/override', { account_id: 109, mode: 'custom', models: ['gpt-6.3-astra', 'gpt-6.2-astra', 'gpt-6-luna'] })
    expect(api.get).toHaveBeenCalledWith('/results', expect.anything())
    expect(w.text()).toContain('Configured by: this account’s override')
    expect(w.find('[data-testid="mc-panel-save"]').exists()).toBe(false)
  })

  it('exempts the account and runs all its models', async () => {
    const r = routes({ override: { mode: 'custom', models: ['gpt-6.3-astra'] } })
    const { w, api } = await mountTab(r)
    expect(w.text()).toContain('Configured by: this account’s override')
    await w.get('[data-testid="mc-run-account"]').trigger('click')
    await flushPromises()
    expect(api.post).toHaveBeenCalledWith('/run', { account_ids: [109] })
    await w.get('[data-testid="mc-configure"]').trigger('click')
    w.findComponent({ name: 'SRadioGroup' }).vm.$emit('update:modelValue', 'exempt')
    await flushPromises()
    await w.get('[data-testid="mc-panel-save"]').trigger('click')
    await flushPromises()
    expect(api.put).toHaveBeenCalledWith('/accounts/override', { account_id: 109, mode: 'exempt' })
    expect(w.text()).toContain('Configured by: exempt')
  })
})

import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import '@sub2api/ui'
import { fixtureHost, stubs, summary } from './test.fixture'
import type { AccountSummary } from './host'

// The account list decorations: the quota badge (one GET /summary for the
// rows of one tick, ✓ / ✗ / nothing) and the toolbar chip (setIds).
enableAutoUnmount(afterEach)
afterEach(async () => (await import('./host')).setHost(null))

async function fresh(routes: Parameters<typeof fixtureHost>[0], granted?: string[]) {
  vi.resetModules()
  const f = fixtureHost(routes, granted)
  ;(await import('./host')).setHost(f.host)
  return f
}

describe('ModelCheckAccountBadge', () => {
  it('asks once for the rows of a tick and marks matched, mismatched and uncovered accounts', async () => {
    const { api } = await fresh({
      'GET /summary': () => ({
        accounts: {
          '108': summary(3, 0, 3, { models: [{ model: 'gpt-6.3-astra', state: 'matched', top_model: 'gpt-6.3-astra', top_probability: 0.981, probability_status: 'reference_calibrated' }] }),
          '109': summary(2, 1, 4, { source: 'account' })
        }
      })
    })
    const { default: Badge } = await import('./ModelCheckAccountBadge.vue')
    const Rows = defineComponent({ setup: () => () => h('div', [108, 109, 115].map((id) => h(Badge, { key: id, account: { id } }))) })
    const w = mount(Rows, { global: { stubs } })
    await flushPromises()
    expect(api.get).toHaveBeenCalledTimes(1)
    expect(api.get).toHaveBeenCalledWith('/summary', { account_ids: '108,109,115' })
    expect(w.get('[data-testid="mc-badge-108"]').text()).toBe('✓ gpt-6.3-astra 98.1%')
    expect(w.get('[data-testid="mc-badge-109"]').text()).toBe('✗ Fingerprint 2/4') // no models listed: the overall count
    expect(w.find('[data-testid="mc-badge-115"]').exists()).toBe(false)
    expect(w.findAll('.mc-acct-badge')).toHaveLength(2)
  })

  it('shows the highest-probability model of each model on hover', async () => {
    await fresh({
      'GET /summary': () => ({
        accounts: {
          '109': summary(1, 1, 3, {
            models: [
              { model: 'gpt-6.3-astra', state: 'mismatched', top_model: 'gpt-5.5', top_probability: 0.912, probability_status: 'reference_calibrated' },
              { model: 'gpt-6.2-astra', state: 'matched', top_model: 'gpt-6.2-astra', top_probability: 0.968, probability_status: 'reference_calibrated' },
              { model: 'gpt-6-luna', state: 'pending', top_model: '', top_probability: 0 }
            ]
          })
        }
      })
    })
    const { default: Badge } = await import('./ModelCheckAccountBadge.vue')
    const w = mount(Badge, { props: { account: { id: 109 } }, global: { stubs }, attachTo: document.body })
    await flushPromises()
    expect(w.get('[data-testid="mc-badge-109"]').text()).toBe('✗ gpt-5.5 91.2%')
    expect(w.get('[data-testid="mc-badge-sum-109"]').text()).toBe('1/3')
    await w.get('.mc-acct-badge').trigger('focusin')
    await flushPromises()
    const card = document.body.querySelector('.mc-acct-card')!
    expect(card.textContent).toContain('Top: gpt-5.5 (91.2%)')
    expect(card.textContent).toContain('Top: gpt-6.2-astra (96.8%)')
    expect(card.textContent).toContain('Pending')
    expect(card.textContent).toContain('View results')
  })

  it('shows insufficient samples on hover without a percentage', async () => {
    await fresh({
      'GET /summary': () => ({
        accounts: {
          '110': summary(0, 0, 1, {
            pending: 0,
            insufficient: 1,
            models: [{ model: 'gpt-6.3-astra', state: 'insufficient', top_model: 'gpt-5.6-luna', top_probability: 0, probability_status: 'uncalibrated', valid_samples: 1 }]
          })
        }
      })
    })
    const { default: Badge } = await import('./ModelCheckAccountBadge.vue')
    const w = mount(Badge, { props: { account: { id: 110 } }, global: { stubs }, attachTo: document.body })
    await flushPromises()
    expect(w.text()).toBe('? Insufficient samples')
    await w.get('.mc-acct-badge').trigger('focusin')
    await flushPromises()
    const card = document.body.querySelector('.mc-acct-card')!.textContent!
    expect(card).toContain('1 with insufficient samples')
    expect(card).toContain('Insufficient samples · Top: gpt-5.6-luna (Confidence unavailable · based on 1/3 valid samples)')
    expect(card).not.toMatch(/\d%/)
  })

  it('prompts partial match inline and on hover when judged on fewer than 3 valid samples', async () => {
    await fresh({
      'GET /summary': () => ({
        accounts: {
          '111': summary(0, 1, 1, {
            pending: 0,
            models: [{ model: 'gpt-6.3-astra', state: 'mismatched', top_model: 'gpt-5.6-luna', top_probability: 0, probability_status: 'uncalibrated', valid_samples: 2 }]
          })
        }
      })
    })
    const { default: Badge } = await import('./ModelCheckAccountBadge.vue')
    const w = mount(Badge, { props: { account: { id: 111 } }, global: { stubs }, attachTo: document.body })
    await flushPromises()
    expect(w.get('[data-testid="mc-badge-111"]').text()).toBe('✗ gpt-5.6-luna partial 2/3')
    await w.get('.mc-acct-badge').trigger('focusin')
    await flushPromises()
    const card = document.body.querySelector('.mc-acct-card')!.textContent!
    expect(card).toContain('Top: gpt-5.6-luna (Partial match · based on 2/3 valid samples (no confidence))')
    expect(card).not.toMatch(/\d%/)
  })

  it('shows the running checks and the unknown mark, and auto-refreshes while running', async () => {
    vi.useFakeTimers()
    try {
      let running = true
      const { api } = await fresh({
        'GET /summary': () => ({
          accounts: {
            '1': running
              ? summary(1, 0, 3, { running: 1, pending: 1 })
              : summary(3, 0, 3, { models: [{ model: 'gpt-6.3-astra', state: 'matched', top_model: 'gpt-6.3-astra', top_probability: 0.99, probability_status: 'reference_calibrated' }] }),
            '2': summary(0, 0, 3)
          }
        })
      })
      const { default: Badge } = await import('./ModelCheckAccountBadge.vue')
      const Rows = defineComponent({ setup: () => () => h('div', [1, 2].map((id) => h(Badge, { key: id, account: { id } }))) })
      const w = mount(Rows, { global: { stubs } })
      await flushPromises()
      expect(w.get('[data-testid="mc-badge-1"]').text()).toBe('Checking 1/3')
      expect(w.get('[data-testid="mc-badge-2"]').text()).toBe('? Fingerprint 0/3')

      running = false
      await vi.advanceTimersByTimeAsync(10_000)
      await flushPromises()
      expect(w.get('[data-testid="mc-badge-1"]').text()).toBe('✓ gpt-6.3-astra 99.0%')
      const callsAfterDone = api.get.mock.calls.length
      await vi.advanceTimersByTimeAsync(20_000)
      await flushPromises()
      expect(api.get).toHaveBeenCalledTimes(callsAfterDone)
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('ModelCheckAccountBadge inline first model', () => {
  type M = Partial<AccountSummary['models'][number]>
  const cal = (model: string, state: string, top: string, p: number): M => ({ model, state, top_model: top, top_probability: p, probability_status: 'reference_calibrated' })
  // Mounts one row per first model (ids 1..n), each with `more` after it.
  async function rows(firsts: M[], more: M[] = []) {
    const accounts = Object.fromEntries(
      firsts.map((m, i) => {
        const models = [m, ...more].map((x) => ({ model: 'gpt-6.3-astra', state: 'pending', top_model: '', top_probability: 0, ...x }))
        const count = (st: string) => models.filter((x) => x.state === st).length
        return [String(i + 1), summary(count('matched'), count('mismatched'), models.length, { pending: count('pending'), running: count('running'), error: count('error'), insufficient: count('insufficient'), low_confidence: count('low_confidence'), models })]
      })
    )
    await fresh({ 'GET /summary': () => ({ accounts }) })
    const { default: Badge } = await import('./ModelCheckAccountBadge.vue')
    const Rows = defineComponent({ setup: () => () => h('div', firsts.map((_, i) => h(Badge, { key: i + 1, account: { id: i + 1 } }))) })
    const w = mount(Rows, { global: { stubs } })
    await flushPromises()
    const badge = (id: number) => w.get(`[data-testid="mc-badge-${id}"]`)
    const sum = (id: number) => w.find(`[data-testid="mc-badge-sum-${id}"]`)
    return { w, badge, sum }
  }
  const tone = (el: { classes: () => string[] }) => el.classes().find((c) => c.startsWith('badge-') && c !== 'badge-xs')

  it('shows the state of the first model, a percentage only when calibrated', async () => {
    const { badge, sum } = await rows([
      cal('gpt-6.3-astra', 'mismatched', 'gpt-5.6-luna', 1),
      cal('gpt-6.3-astra', 'matched', 'gpt-6.3-astra', 0.981),
      { state: 'insufficient', top_model: 'gpt-5.6-luna', top_probability: 0.024, probability_status: 'uncalibrated', valid_samples: 1 },
      { state: 'low_confidence', top_model: 'gpt-5.6-luna', top_probability: 0.6, probability_status: 'reference_calibrated' },
      { state: 'pending' },
      { state: 'running' },
      { state: 'error' },
      { state: 'mismatched', top_model: '', top_probability: 0 },
      { state: 'matched', top_model: 'gpt-6.3-astra', top_probability: 0.02, probability_status: 'uncalibrated' },
      { state: 'matched', top_model: 'gpt-6.3-astra', top_probability: 0, probability_status: 'uncalibrated', valid_samples: 2 }
    ])
    const texts = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10].map((id) => badge(id).text())
    expect(texts).toEqual([
      '✗ gpt-5.6-luna 100.0%',
      '✓ gpt-6.3-astra 98.1%',
      '? Insufficient samples',
      '? Low confidence',
      'Pending',
      'Checking',
      'Failed',
      '✗ Fingerprint mismatched',
      '✓ gpt-6.3-astra',
      '✓ gpt-6.3-astra partial 2/3'
    ])
    expect([1, 2, 3, 4, 5, 6, 7].map((id) => tone(badge(id)))).toEqual(['badge-danger', 'badge-success', 'badge-gray', 'badge-purple', 'badge-gray', 'badge-info', 'badge-warning'])
    expect(texts.join(' ')).not.toMatch(/2\.4%|60\.0%/)
    expect(sum(1).exists()).toBe(false) // one model: no overall count
  })

  it('adds the overall M/T after the first model, danger when a later model mismatches', async () => {
    const { badge, sum } = await rows(
      [cal('gpt-6.3-astra', 'matched', 'gpt-6.3-astra', 0.981), cal('gpt-6.3-astra', 'running', '', 0)],
      [cal('gpt-6.2-astra', 'mismatched', 'gpt-5.5', 0.912)]
    )
    expect(badge(1).text()).toBe('✓ gpt-6.3-astra 98.1%')
    expect(tone(badge(1))).toBe('badge-success')
    expect(sum(1).text()).toBe('1/2')
    expect(tone(sum(1))).toBe('badge-danger')
    expect(tone(sum(2))).toBe('badge-info')
    expect(badge(1).element.closest('a')!.getAttribute('aria-label')).toBe('Fingerprint check (1/2 matched)')
  })

  it('keeps a long model name in one line with its full text as the title', async () => {
    const long = 'gpt-6.3-astra-preview-2026-12-01-experimental'
    const { badge } = await rows([cal('gpt-6.3-astra', 'mismatched', long, 0.95)])
    const name = badge(1).get('.mc-acct-model')
    expect(name.text()).toBe(long)
    expect(name.attributes('title')).toBe(`✗ ${long} 95.0%`)
  })
})

describe('ModelCheckMismatchChip', () => {
  it('filters the account list to the mismatched accounts and back', async () => {
    await fresh({ 'GET /mismatched': () => ({ count: 2, account_ids: [109, 112] }) })
    const { default: Chip } = await import('./ModelCheckMismatchChip.vue')
    const setIds = vi.fn()
    const w = mount(Chip, { props: { ids: null, setIds } })
    await flushPromises()
    expect(w.text()).toBe('Mismatch 2')
    await w.get('button').trigger('click')
    expect(setIds).toHaveBeenLastCalledWith([109, 112], 'Mismatch 2')
    await w.setProps({ ids: [109, 112] })
    await w.get('button').trigger('click')
    expect(setIds).toHaveBeenLastCalledWith(null, '')
  })

  it('asks nothing and stays hidden without account:read or without a mismatch', async () => {
    const { api } = await fresh({ 'GET /mismatched': () => ({ count: 0, account_ids: [] }) }, ['modelcheck:read'])
    const { default: Chip } = await import('./ModelCheckMismatchChip.vue')
    const w = mount(Chip, { props: { ids: null, setIds: vi.fn() } })
    await flushPromises()
    expect(api.get).not.toHaveBeenCalled()
    expect(w.html()).toBe('<!--v-if-->')
  })
})

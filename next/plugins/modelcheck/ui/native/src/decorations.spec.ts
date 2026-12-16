import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import '@sub2api/ui'
import { fixtureHost, stubs, summary } from './test.fixture'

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
    expect(w.get('[data-testid="mc-badge-108"]').text()).toBe('✓ Fingerprint 3/3')
    expect(w.get('[data-testid="mc-badge-109"]').text()).toBe('✗ Fingerprint 2/4')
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
    expect(w.text()).toBe('✗ Fingerprint 1/3')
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
    expect(w.text()).toBe('? Fingerprint 0/1')
    await w.get('.mc-acct-badge').trigger('focusin')
    await flushPromises()
    const card = document.body.querySelector('.mc-acct-card')!.textContent!
    expect(card).toContain('1 with insufficient samples')
    expect(card).toContain('Insufficient samples · Top: gpt-5.6-luna (Confidence unavailable · based on 1/3 valid samples)')
    expect(card).not.toMatch(/\d%/)
  })

  it('shows the running checks and the unknown mark', async () => {
    await fresh({ 'GET /summary': () => ({ accounts: { '1': summary(1, 0, 3, { running: 1, pending: 1 }), '2': summary(0, 0, 3) } }) })
    const { default: Badge } = await import('./ModelCheckAccountBadge.vue')
    const Rows = defineComponent({ setup: () => () => h('div', [1, 2].map((id) => h(Badge, { key: id, account: { id } }))) })
    const w = mount(Rows, { global: { stubs } })
    await flushPromises()
    expect(w.get('[data-testid="mc-badge-1"]').text()).toBe('Checking 1/3')
    expect(w.get('[data-testid="mc-badge-2"]').text()).toBe('? Fingerprint 0/3')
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

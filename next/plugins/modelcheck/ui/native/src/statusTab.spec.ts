import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { provideHost } from '@sub2api/host'
// The plugin projects resolve no vue-router of their own: the console's.
import { createMemoryHistory, createRouter, type Router } from '../../../../../web/node_modules/vue-router'
import '@sub2api/ui'
import { codexAccount, fixtureHost, result, stubs } from './test.fixture'

// The results tab against a real vue-router (navigations commit a few
// microtasks after they start, as in the console): filters and page live in
// the URL, the search box applies when submitted, and the page's ?account=
// preset survives the dashboard dropping it from the address.
enableAutoUnmount(afterEach)
afterEach(async () => {
  vi.useRealTimers()
  ;(await import('./host')).setHost(null)
})

const DASHBOARD = '/p/modelcheck/dashboard'

async function mountAt(url: string, component: 'StatusTab' | 'ModelCheckDashboard' = 'StatusTab') {
  vi.resetModules()
  const results = vi.fn((q: Record<string, string>) => ({
    stats: { total: 120, matched: 60, mismatched: 60, low_confidence: 0, insufficient: 0, pending: 0, running: 0, error: 0 },
    items: [result({ account_id: Number(q?.account_id) || 109 })],
    page: { page: Number(q?.page) || 1, page_size: 50, total: 120 }
  }))
  const runPost = vi.fn(() => ({ queued: 2 }))
  const routes = {
    'GET /catalog': () => ({ groups: [{ id: 1, name: 'codex-pool' }], accounts: [codexAccount(12, 'codex-a', ['gpt-6.3-astra']), codexAccount(109, 'codex-team-02', ['gpt-6.3-astra'])] }),
    'GET /config': () => ({ version: 1, updated_at: 1, config: {} }),
    'GET /verifiers': () => ({ items: [] }),
    'GET /results': results,
    'POST /run': runPost
  }
  const router: Router = createRouter({ history: createMemoryHistory(), routes: [{ path: DASHBOARD, component: defineComponent({ render: () => null }) }] })
  router.beforeEach(async () => {
    await Promise.resolve()
  })
  await router.push(url)
  const f = fixtureHost(routes)
  ;(f.host as { router: Router }).router = router
  provideHost({ router } as never)
  ;(await import('./host')).setHost(f.host)
  const { default: C } = component === 'StatusTab' ? await import('./StatusTab.vue') : await import('./ModelCheckDashboard.vue')
  const w = mount(C, { global: { stubs, plugins: [router] }, attachTo: document.body })
  await settle()
  return { w, router, results, runPost, host: f.host, api: f.api }
}

async function settle() {
  for (let i = 0; i < 4; i++) await flushPromises()
}

const query = (router: Router) => router.currentRoute.value.query
const lastCall = (results: ReturnType<typeof vi.fn>) => results.mock.calls.at(-1)![0]
const searchBox = (w: ReturnType<typeof mount>) => w.get('input[placeholder]')

describe('StatusTab', () => {
  it('applies the search box only when submitted, back on page 1 (M4)', async () => {
    const { w, router, results } = await mountAt(`${DASHBOARD}?page=2`)
    expect(results).toHaveBeenCalledTimes(1)
    expect(lastCall(results)).toMatchObject({ page: '2' })

    vi.useFakeTimers()
    await searchBox(w).setValue('codex')
    await vi.advanceTimersByTimeAsync(400)
    vi.useRealTimers()
    await settle()
    expect(results).toHaveBeenCalledTimes(1)
    expect(query(router)).toEqual({ page: '2' })

    await searchBox(w).trigger('keydown', { key: 'Enter' })
    await settle()
    expect(results).toHaveBeenCalledTimes(2)
    expect(lastCall(results)).toMatchObject({ page: '1', q: 'codex' })
    expect(query(router)).toEqual({ q: 'codex' })

    // The Search button with the same words reloads.
    await w.findAll('button').find(b => b.text() === 'Search')!.trigger('click')
    await settle()
    expect(results).toHaveBeenCalledTimes(3)
    expect(lastCall(results)).toMatchObject({ page: '1', q: 'codex' })
  })

  it('pages from the pager with one load each', async () => {
    const { w, router, results } = await mountAt(DASHBOARD)
    w.findComponent({ name: 'SPagination' }).vm.$emit('update:page', 3)
    await settle()
    expect(results).toHaveBeenCalledTimes(2)
    expect(lastCall(results)).toMatchObject({ page: '3' })
    expect(query(router)).toEqual({ page: '3' })
  })

  it('rejects malformed URL filters', async () => {
    const { results } = await mountAt(`${DASHBOARD}?account_id=abc&group_id=1&state=bogus`)
    expect(lastCall(results)).toEqual({ group_id: '1', page: '1', page_size: '50' })
  })

  it('keeps the ?account= preset of the dashboard and clears it from the chip (M1)', async () => {
    const { w, router, results } = await mountAt(`${DASHBOARD}?account=12`, 'ModelCheckDashboard')
    expect(results).toHaveBeenCalledTimes(1)
    expect(lastCall(results)).toMatchObject({ account_id: '12', page: '1' })
    expect(query(router)).toEqual({ account_id: '12' })
    expect(w.find('.mc-filter-chips').text()).toContain('codex-a #12')

    await w.findComponent({ name: 'SChip' }).vm.$emit('close')
    await settle()
    expect(results).toHaveBeenCalledTimes(2)
    expect(lastCall(results)).not.toHaveProperty('account_id')
    expect(query(router)).toEqual({})
    expect(w.find('.mc-filter-chips').exists()).toBe(false)
  })

  it('queues filtered checks directly without a confirmation dialog and warns when 0 are queued', async () => {
    const { w, host, api, runPost } = await mountAt(`${DASHBOARD}?group_id=1`)
    await w.get('[data-testid="mc-run-filtered"]').trigger('click')
    await settle()
    expect(host.confirm).not.toHaveBeenCalled()
    expect(api.post).toHaveBeenCalledWith('/run', { group_id: 1 })
    expect(host.toast).toHaveBeenCalledWith('Queued for checking: 2', 'success')

    runPost.mockReturnValueOnce({ queued: 0 })
    await w.get('[data-testid="mc-run-filtered"]').trigger('click')
    await settle()
    expect(host.confirm).not.toHaveBeenCalled()
    expect(host.toast).toHaveBeenLastCalledWith(
      'Nothing to queue; check that verification, the account status switches and the rules cover eligible accounts',
      'warning'
    )
  })
})

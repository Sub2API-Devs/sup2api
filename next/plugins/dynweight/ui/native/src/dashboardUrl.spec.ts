import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent, ref } from 'vue'
import { provideHost, type PluginHost } from '@sub2api/host'
// The plugin projects resolve no vue-router of their own: the console's.
import { createMemoryHistory, createRouter, type Router } from '../../../../../web/node_modules/vue-router'
import '@sub2api/ui'

// The dashboard against a real vue-router (navigations commit a few
// microtasks after they start, as in the console): the account list's
// ?account=&group=&model= preset survives the page dropping it from the
// address, and a status row's "events" survives the ?tab= switch.
enableAutoUnmount(afterEach)
afterEach(async () => (await import('./host')).setHost(null))

const PAGE = '/p/dynweight/dashboard'

async function mountAt(url: string) {
  vi.resetModules()
  const list = vi.fn(async (_path: string, _q: Record<string, unknown>) => ({
    items: [],
    page: { page: 1, page_size: 50, total: 1 },
    paged: true
  }))
  const router: Router = createRouter({ history: createMemoryHistory(), routes: [{ path: PAGE, component: defineComponent({ render: () => null }) }] })
  router.beforeEach(async () => {
    await Promise.resolve()
  })
  await router.push(url)
  const held = ['dynweight:read']
  const host = {
    t: (k: string) => k,
    i18n: { locale: ref('en'), formatDateTime: String, formatNumber: String },
    can: (k: string) => held.includes(k),
    permissions: { has: (k: string) => held.includes(k), hasAction: () => false },
    components: { EntityPicker: defineComponent({ props: ['id'], render: () => null }) },
    router,
    confirm: vi.fn(async () => true),
    toast: vi.fn(),
    api: { list: vi.fn(), get: vi.fn() },
    pluginApi: { list, get: vi.fn(async () => ({})) }
  }
  ;(await import('./host')).setHost(host as unknown as PluginHost)
  provideHost({ router } as never)
  const { default: Dashboard } = await import('./DynweightDashboard.vue')
  const w = mount(Dashboard, { global: { plugins: [router] }, attachTo: document.body })
  await settle()
  return { w, router, list }
}

async function settle() {
  await new Promise(r => setTimeout(r, 300))
  for (let i = 0; i < 4; i++) await flushPromises()
}

const query = (router: Router) => router.currentRoute.value.query
const calls = (list: ReturnType<typeof vi.fn>, path: string) => list.mock.calls.filter(c => c[0] === path).map(c => c[1])

describe('DynweightDashboard URL state', () => {
  it('keeps the link preset while dropping it from the address (M1)', async () => {
    const { w, router, list } = await mountAt(`${PAGE}?account=12&group=3&model=gpt-4`)
    const status = w.findComponent({ name: 'StatusTab' })
    expect(status.vm.$.setupState.list.filters).toEqual({ account_id: '12', group_id: '3', model: 'gpt-4', degraded: '0' })
    expect(calls(list, '/status')).toEqual([{ account_id: '12', group_id: '3', model: 'gpt-4', degraded: '0', page: 1, page_size: 50 }])
    expect(query(router)).toEqual({ status_account_id: '12', status_group_id: '3', status_model: 'gpt-4', status_degraded: '0' })
  })

  it("keeps a status row's events filter through the tab switch (M1)", async () => {
    const { w, router, list } = await mountAt(PAGE)
    w.findComponent({ name: 'KeyStatusTable' }).vm.$emit('show-events', { account_id: 12, group_id: 3, model: 'gpt-4' })
    await settle()
    const events = w.findComponent({ name: 'EventsTab' })
    expect(events.vm.$.setupState.list.filters).toEqual({ account_id: '12', group_id: '3', model: 'gpt-4', kind: '' })
    expect(calls(list, '/events')).toEqual([{ account_id: '12', group_id: '3', model: 'gpt-4', kind: '', page: 1, page_size: 50 }])
    expect(query(router)).toEqual({ tab: 'events', events_account_id: '12', events_group_id: '3', events_model: 'gpt-4' })
  })

  it('rejects malformed URL filters', async () => {
    const { w } = await mountAt(`${PAGE}?status_account_id=x&status_group_id=-1&status_degraded=maybe&status_model=m`)
    expect(w.findComponent({ name: 'StatusTab' }).vm.$.setupState.list.filters).toEqual({ account_id: '', group_id: '', model: 'm', degraded: '1' })
  })
})

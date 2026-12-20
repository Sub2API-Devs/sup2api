import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { provideHost, type PluginHost } from '@sub2api/host'
// The plugin projects resolve no vue-router of their own: the console's.
import { createMemoryHistory, createRouter, type Router } from '../../../../../web/node_modules/vue-router'
import '@sub2api/ui'
import { setHost } from './host'
import { resetSessionCaches } from './session'

// The records and the watch list against a real vue-router (navigations
// commit a few microtasks after they start, as in the console): what the URL
// holds comes back after a reload, '' included, and bad values are dropped.
const EntityPicker = defineComponent({ props: { kind: String, id: String, text: String }, render: () => h('div') })
const PAGE = '/p/moderation/dashboard'

const pluginGet = vi.fn(async (_path: string, _q?: unknown): Promise<unknown> => null)
const pluginList = vi.fn(async (_path: string, _q?: Record<string, unknown>) => ({ items: [], page: { page: 1, page_size: 20, total: 0 }, paged: true }))
const fetchMock = vi.fn(async (_url: string) => new Response(JSON.stringify({ data: [], page: { page: 1, page_size: 20, total: 0 }, counts: { watching: 0, watching_with_new: 0 } }), { status: 200, headers: { 'Content-Type': 'application/json' } }))
let router: Router

beforeEach(async () => {
  pluginGet.mockClear()
  pluginList.mockClear()
  fetchMock.mockClear()
  vi.stubGlobal('fetch', fetchMock)
  router = createRouter({ history: createMemoryHistory(), routes: [{ path: PAGE, component: defineComponent({ render: () => null }) }] })
  router.beforeEach(async () => {
    await Promise.resolve()
  })
  const t = (key: string) => key
  setHost({
    t,
    i18n: { t, text: (v: unknown) => String(v ?? ''), formatNumber: String, formatDateTime: String, locale: { value: 'en' } },
    components: { EntityPicker },
    plugin: { key: 'moderation' },
    router,
    pluginApi: { get: pluginGet, list: pluginList },
    api: { get: vi.fn(async () => ({})), list: async () => ({ items: [], paged: false, page: {} }) },
    permissions: { superuser: () => true, has: () => true, hasAction: () => true },
    can: () => true,
    toast: vi.fn(),
    confirm: vi.fn(async () => true)
  } as unknown as PluginHost)
  provideHost({ router } as never)
})
afterEach(() => {
  resetSessionCaches()
  setHost(null)
  provideHost(null)
  vi.unstubAllGlobals()
})
enableAutoUnmount(afterEach)

async function settle() {
  await new Promise(r => setTimeout(r, 300))
  for (let i = 0; i < 4; i++) await flushPromises()
}

async function mountAt(url: string, component: 'EventsTab' | 'WatchTab') {
  await router.push(url)
  const C = component === 'EventsTab' ? (await import('./EventsTab.vue')).default : (await import('./WatchTab.vue')).default
  const w = mount(C, { global: { plugins: [router] }, attachTo: document.body })
  await settle()
  return w
}

const setup = (w: ReturnType<typeof mount>) => (w.vm.$ as unknown as { setupState: Record<string, any> }).setupState
const query = () => router.currentRoute.value.query

describe('EventsTab URL state', () => {
  it("keeps the result filter 'any result' through a reload (M3)", async () => {
    const w = await mountAt(PAGE, 'EventsTab')
    expect(pluginList.mock.calls.at(-1)![1]).toMatchObject({ result: 'suspicious' })

    setup(w).form.result = ''
    await settle()
    expect(query()).toEqual({ result: '' })
    expect(pluginList.mock.calls.at(-1)![1]).toMatchObject({ result: '' })

    // F5: the page mounts again from the same URL (unmounting the last app resets the router).
    const url = router.currentRoute.value.fullPath
    w.unmount()
    pluginList.mockClear()
    const again = await mountAt(url, 'EventsTab')
    expect(setup(again).form.result).toBe('')
    expect(pluginList).toHaveBeenCalledTimes(1)
    expect(pluginList.mock.calls[0][1]).toMatchObject({ result: '' })
  })

  it('drops malformed ids from the URL', async () => {
    const w = await mountAt(`${PAGE}?flow_id=x&flow_version=2&user_id=-3&group_id=0&api_key_id=abc&endpoint=e`, 'EventsTab')
    expect(setup(w).list.filters).toMatchObject({ flow_id: '', flow_version: '', user_id: '', group_id: '0', api_key_id: '', endpoint: 'e' })
    expect(setup(w).form).toMatchObject({ flow: '', group_id: '0', api_key_id: '', endpoint: 'e' })
  })
})

describe('WatchTab URL state', () => {
  const watchQuery = () => Object.fromEntries(new URL(fetchMock.mock.calls.at(-1)![0], 'http://x').searchParams)

  it('drops a bad sort and user id (S3)', async () => {
    const w = await mountAt(`${PAGE}?watch_sort=bogus&watch_user_id=abc`, 'WatchTab')
    expect(setup(w).list.filters).toMatchObject({ sort: 'new', user_id: '', new_only: '' })
    expect(setup(w).filter).toEqual({ new_only: false, category: '', sort: 'new' })
    expect(watchQuery()).toMatchObject({ sort: 'new' })
    expect(watchQuery()).not.toHaveProperty('user_id')
  })

  it('reads good values', async () => {
    const w = await mountAt(`${PAGE}?watch_new_only=1&watch_sort=total&watch_user_id=7`, 'WatchTab')
    expect(setup(w).list.filters).toMatchObject({ new_only: true, sort: 'total', user_id: 7 })
    expect(setup(w).filter).toEqual({ new_only: true, category: '', sort: 'total' })
    expect(setup(w).user).toEqual({ id: '7', text: '' })
    expect(watchQuery()).toMatchObject({ new_only: 'true', sort: 'total', user_id: '7' })
  })
})

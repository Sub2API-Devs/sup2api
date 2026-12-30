// Shared by the specs of the API key list (MyApiKeysView.*.spec.ts): the
// mocked host, stores and lookups, the keys the server holds, and how the
// view is mounted. Import it before the view.
import { afterEach, beforeEach, expect, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount, type DOMWrapper, type VueWrapper } from '@vue/test-utils'
import { mountPinned } from '@sub2api/ui/testing'
import { i18n } from '@/i18n'
import { startOfToday } from '@/utils/format'
import { key, lastListQuery, legacy, mocks, runner, server, type ListQuery } from './apiKeysState'
import MyApiKeysView from '../MyApiKeysView.vue'

// The factories run before this module's imports are bound: what they read at once comes by a dynamic import.
vi.mock('@sub2api/host', async original => {
  const { mocks } = await import('./apiKeysState')
  return {
    ...(await original<typeof import('@sub2api/host')>()),
    api: { get: mocks.get, list: mocks.list, post: mocks.post, patch: mocks.patch, del: mocks.del }
  }
})
vi.mock('@sub2api/ui', async original => {
  const { mocks } = await import('./apiKeysState')
  return { ...(await original<typeof import('@sub2api/ui')>()), confirm: mocks.confirm, toast: mocks.toast }
})
vi.mock('@/stores/auth', async () => {
  const { mocks } = await import('./apiKeysState')
  return { useAuthStore: () => ({ has: (p: string) => mocks.permissions.has(p) }) }
})
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ theme: 'light' }) }))
vi.mock('@/composables/lookups', async () => {
  const { GROUPS } = await import('./apiKeysState')
  return { fetchMyGroups: async () => GROUPS }
})
vi.mock('@/composables/platforms', () => ({
  usePlatforms: () => ({ platforms: { value: [] }, load: vi.fn(), label: (value: string) => value })
}))
vi.mock('@/utils/errors', async () => {
  const { mocks } = await import('./apiKeysState')
  return { fieldErrors: () => ({}), errorMessage: (e: Error) => e.message, notifyError: mocks.notifyError }
})
vi.mock('@/utils/format', async original => {
  const { mocks } = await import('./apiKeysState')
  return { ...(await original<typeof import('@/utils/format')>()), copyText: mocks.copyText }
})
enableAutoUnmount(afterEach)

// The quick-setup menu and guide have their own specs; here they show what they were given.
const stubs = {
  Teleport: true,
  SChart: true,
  RouterLink: true,
  KeyUseMenu: {
    props: ['apiKey', 'platforms'],
    emits: ['guide'],
    template: '<button data-testid="key-quick-setup" :data-platforms="(platforms || []).join()" @click="$emit(\'guide\')" />'
  },
  KeyUseGuide: {
    props: ['apiKey', 'platforms', 'served'],
    template: '<i v-if="apiKey" data-testid="key-use-guide" :data-key="apiKey.id" :data-platforms="(platforms || []).join()" :data-served="(served || []).map(s => s.protocol).join()" />'
  }
}
const options = { global: { plugins: [i18n], stubs } }
export async function render() {
  const w = mount(MyApiKeysView, options)
  await flushPromises()
  return w
}
export async function renderPhone() {
  const w = mountPinned(MyApiKeysView, options)
  await flushPromises()
  return w
}

export const tid = (id: string) => `[data-testid="${id}"]`
export const rows = (w: VueWrapper) => w.findAll('tbody tr')
export const rowOf = (w: VueWrapper, name: string) => rows(w).find(r => r.text().includes(name))!
export const badge = (row: DOMWrapper<Element>) => row.get(tid('status-badge')).text()
export const tick = (row: Pick<DOMWrapper<Element>, 'get'>) => row.get('input[type="checkbox"]').setValue(true)
/** Picks the option reading `label` of a filter's native select. */
export async function choose(w: VueWrapper, filter: string, label: string) {
  const select = w.get(tid(filter))
  await select.setValue(
    select
      .findAll('option')
      .find(o => o.text() === label)!
      .attributes('value')
  )
}
/** Waits out the debounce of a changed filter. */
export const reloaded = (query: Record<string, unknown>) => vi.waitFor(() => expect(lastListQuery()).toMatchObject(query))
export async function click(w: VueWrapper | DOMWrapper<Element>, id: string) {
  await w.get(tid(id)).trigger('click')
  await flushPromises()
}

beforeEach(() => {
  vi.clearAllMocks()
  localStorage.clear()
  i18n.global.locale.value = 'zh'
  mocks.permissions = new Set(['apikey:self:manage', 'usage:self:read'])
  server.stored = [key(), runner(), legacy()]
  server.matching = () => true
  mocks.list.mockImplementation(async (_path: string, query: ListQuery) => {
    const found = server.stored.filter(k => server.matching(k, query))
    const start = (query.page - 1) * query.page_size
    return {
      // As from a server: every answer is a new object, never the row answered before.
      items: found.slice(start, start + query.page_size).map(k => ({ ...k })),
      page: { page: query.page, page_size: query.page_size, total: found.length },
      paged: true
    }
  })
  // Today's and the last 30 days' usage per key (group_by=api_key).
  mocks.get.mockImplementation(async (_path: string, q: { from: string }) => [
    {
      key: '7',
      requests: q.from === startOfToday().toISOString() ? 3 : 12,
      total_cost: q.from === startOfToday().toISOString() ? '0.25' : '1.5'
    }
  ])
  mocks.post.mockImplementation(async (path: string) => ({ key: `secret-of-${path.split('/')[3]}` }))
  mocks.copyText.mockResolvedValue(true)
  mocks.confirm.mockResolvedValue(true)
})
afterEach(() => (document.body.innerHTML = ''))

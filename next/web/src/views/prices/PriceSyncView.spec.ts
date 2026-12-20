import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import { i18n } from '@/i18n'
import PriceSyncView from './PriceSyncView.vue'

const def = { mode: 'token', enabled: true, source: 'sync', input: 1, output: 2 }
const item = (n: number, action: string) => ({ model: `m${String(n).padStart(3, '0')}`, action, incoming: def, current: action === 'create' ? null : def })
const mocks = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }))
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: mocks.get, post: mocks.post } }))
enableAutoUnmount(afterEach)

/** Lets the URL writes and the navigations settle. */
async function settle() {
  for (let i = 0; i < 3; i++) {
    await flushPromises()
    await new Promise(r => setTimeout(r, 0))
  }
}

async function open(url: string) {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/prices/sources/:id/sync', component: PriceSyncView }] })
  await router.push(url)
  const w = mount({ template: '<router-view />' }, { global: { plugins: [i18n, router], stubs: { PriceDefSummary: true, ModelBadge: { props: ['model'], template: '<span>{{ model }}</span>' } } } })
  await settle()
  return { w, router }
}
const models = (w: Awaited<ReturnType<typeof open>>['w']) => w.findAll('[data-testid="price-sync-table"] tr[data-model]').map(r => r.attributes('data-model'))

describe('price sync preview on the URL', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    i18n.global.locale.value = 'en'
    mocks.get.mockResolvedValue([{ id: 4, name: 'upstream' }])
    const items = [...Array.from({ length: 120 }, (_, i) => item(i, 'update')), ...Array.from({ length: 30 }, (_, i) => item(200 + i, 'create'))]
    mocks.post.mockResolvedValue({ fetched_at: '2026-12-20T00:00:00Z', total: items.length, items })
  })

  it('reads a page size beyond the limit as the default', async () => {
    const { w } = await open('/prices/sources/4/sync?page_size=999')
    expect(models(w)).toHaveLength(100)
  })

  it('keeps the page Back / Forward restores along with the tab, and starts a tab picked here from the first page', async () => {
    const { w, router } = await open('/prices/sources/4/sync?tab=update&page=2&page_size=50')
    expect(models(w)[0]).toBe('m050')
    await router.push({ query: { tab: 'create' } })
    await settle()
    expect(models(w)[0]).toBe('m200')
    router.back()
    await settle()
    expect(router.currentRoute.value.query).toEqual({ tab: 'update', page: '2', page_size: '50' })
    expect(models(w)[0]).toBe('m050')

    await w.get('input[data-testid="price-sync-search"]').setValue('m0')
    await settle()
    await new Promise(r => setTimeout(r, 300))
    await settle()
    expect(router.currentRoute.value.query).toEqual({ tab: 'update', q: 'm0', page_size: '50' })
    expect(models(w)[0]).toBe('m000')
  })
})

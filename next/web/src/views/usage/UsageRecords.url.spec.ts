import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { ref } from 'vue'
import { createMemoryHistory, createRouter } from 'vue-router'
import { i18n } from '@/i18n'
import UsageRecords from './UsageRecords.vue'

// The page on a real router and the real list URL sync: what UsageRecords.spec
// stubs away.
const list = vi.hoisted(() => vi.fn(async () => ({ items: [], page: { page: 1, page_size: 20, total: 0 }, paged: true })))
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { list, get: async () => ({ items: [], more: false }) } }))
vi.mock('./useUsageSummary', () => ({ useUsageSummary: () => ({ rows: ref([]), loading: ref(false), error: ref(null), reload: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ has: () => true, hasAction: () => true }) }))
vi.mock('./UsageTable.vue', () => ({ default: { name: 'UsageTable', template: '<div />' } }))
vi.mock('./UsageIPPanel.vue', () => ({ default: { name: 'UsageIPPanel', template: '<div />' } }))
vi.mock('./UsageLiveStats.vue', () => ({ default: { name: 'UsageLiveStats', template: '<div />' } }))
vi.mock('./UserRanking.vue', () => ({ default: { name: 'UserRanking', emits: ['select'], template: '<div />' } }))
enableAutoUnmount(afterEach)

async function open(url: string) {
  const router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/usage', component: { render: () => null } }] })
  await router.push(url)
  const w = mount(UsageRecords, {
    props: { listPath: '/usage', summaryPath: '/usage/summary', view: 'all' },
    global: { plugins: [i18n, router], stubs: { SChart: true } }
  })
  await flushPromises()
  return { w, router }
}

describe('usage records on the URL', () => {
  it('keeps a ranked user picked while the log type goes back to the requests', async () => {
    const { w, router } = await open('/usage?tab=ranking')
    w.findComponent({ name: 'UserRanking' }).vm.$emit('select', '42')
    await flushPromises()
    await new Promise(r => setTimeout(r, 300))
    await flushPromises()
    expect(router.currentRoute.value.query).toMatchObject({ user_id: '42' })
    expect(router.currentRoute.value.query.tab).toBeUndefined()
    expect(list).toHaveBeenLastCalledWith('/usage', expect.objectContaining({ user_id: '42' }))
  })

  it('opens on the custom range a link brings', async () => {
    const { w } = await open('/usage?from=2026-10-01T00:00:00.000Z&to=2026-10-02T00:00:00.000Z')
    expect(list).toHaveBeenLastCalledWith('/usage', expect.objectContaining({ from: '2026-10-01T00:00:00.000Z' }))
    expect(w.findComponent({ name: 'SDateRange' }).props('range')).toBe('custom')
  })
})

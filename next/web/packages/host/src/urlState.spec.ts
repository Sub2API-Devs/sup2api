import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, effectScope, h, nextTick, provide, ref } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import type { LocationQuery, Router } from 'vue-router'
import { URL_SCOPE_KEY, provideHost, useList, useUrlState } from './index'

function makeFakeRouter(initialPath = '/accounts', initialQuery: LocationQuery = {}) {
  const currentRoute = ref({ path: initialPath, query: { ...initialQuery } })
  const replace = vi.fn(async (to: { path?: string; query?: Record<string, any> }) => {
    const clean: LocationQuery = {}
    for (const [k, v] of Object.entries(to.query ?? {})) {
      if (v !== undefined) clean[k] = String(v)
    }
    currentRoute.value = { path: to.path ?? currentRoute.value.path, query: clean }
  })
  return {
    router: { currentRoute, replace } as unknown as Router,
    currentRoute,
    replace
  }
}

describe('useUrlState and useList URL synchronization (UI 4.4)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    provideHost(null)
  })

  afterEach(() => {
    provideHost(null)
    vi.useRealTimers()
  })

  it('degrades cleanly to plain reactive state when no host router is initialized', async () => {
    const state = useUrlState({ q: '', status: 'all', page: 1 })
    expect(state).toEqual({ q: '', status: 'all', page: 1 })
    state.q = 'codex'
    vi.advanceTimersByTime(300)
    await flushPromises()
    expect(state.q).toBe('codex')
  })

  it('hydrates synchronously with type coercion, omits defaults on write, and preserves unrelated query keys', async () => {
    const { router, currentRoute, replace } = makeFakeRouter('/accounts', {
      status: 'active',
      page: '3',
      mine: 'true',
      edit: '42',
      tab: 'overview'
    })
    provideHost({ router } as any)

    const state = useUrlState(
      { q: '', status: '', page: 1, mine: false, ids: '' },
      { omit: ['ids'], debounce: 100 }
    )
    expect(state).toEqual({ q: '', status: 'active', page: 3, mine: true, ids: '' })
    expect(replace).not.toHaveBeenCalled()

    // Omitted fields stay purely in memory.
    state.ids = '1,2,3'
    vi.advanceTimersByTime(150)
    await flushPromises()
    expect(replace).not.toHaveBeenCalled()

    // Resetting fields back to their defaults deletes them from URL while preserving ?edit=42&tab=overview.
    state.status = ''
    state.page = 1
    state.mine = false
    state.q = 'gpt'
    vi.advanceTimersByTime(150)
    await flushPromises()
    expect(replace).toHaveBeenCalledTimes(1)
    expect(currentRoute.value.query).toEqual({ edit: '42', tab: 'overview', q: 'gpt' })

    // Clearing the remaining filter restores a clean query with only unrelated keys.
    state.q = ''
    vi.advanceTimersByTime(150)
    await flushPromises()
    expect(currentRoute.value.query).toEqual({ edit: '42', tab: 'overview' })
  })

  it('syncs external route.query changes (Back/Forward) back into state without writing back', async () => {
    const { router, currentRoute, replace } = makeFakeRouter('/users', { role: 'admin' })
    provideHost({ router } as any)

    const state = useUrlState({ q: '', role: '' }, { debounce: 50 })
    expect(state.role).toBe('admin')

    // Simulate browser Back/Forward changing route.query externally.
    currentRoute.value = { path: '/users', query: { role: 'member', q: 'alice' } }
    await nextTick()
    vi.advanceTimersByTime(100)
    await flushPromises()

    expect(state).toEqual({ q: 'alice', role: 'member' })
    expect(replace).not.toHaveBeenCalled()
  })

  it('applies parse() sanitization to drop unauthorized or invalid incoming query parameters', () => {
    const { router } = makeFakeRouter('/me/usage', { user_id: '999', model: 'gpt-6.3-astra' })
    provideHost({ router } as any)

    const state = useUrlState(
      { user_id: '', model: '' },
      { parse: raw => ({ model: raw.model }) }
    )
    expect(state).toEqual({ user_id: '', model: 'gpt-6.3-astra' })
  })

  it('automatically disables URL sync inside an OverlaySurface scope (URL_SCOPE_KEY = false)', async () => {
    const { router, currentRoute, replace } = makeFakeRouter('/accounts', { status: 'active' })
    provideHost({ router } as any)

    let innerState!: { status: string; q: string }
    const Child = defineComponent({
      setup() {
        innerState = useUrlState({ status: '', q: '' }, { debounce: 0 })
        return () => h('div')
      }
    })
    const Overlay = defineComponent({
      setup() {
        provide(URL_SCOPE_KEY, false)
        return () => h(Child)
      }
    })

    mount(Overlay)
    // Inside the modal/drawer, innerState does NOT absorb the parent page's ?status=active nor overwrite it.
    expect(innerState).toEqual({ status: '', q: '' })
    innerState.status = 'disabled'
    await nextTick()
    await flushPromises()
    expect(replace).not.toHaveBeenCalled()
    expect(currentRoute.value.query).toEqual({ status: 'active' })
  })

  it('prevents a secondary overlapping list on the same route from colliding with the primary list, and releases on unmount', async () => {
    const { router, currentRoute, replace } = makeFakeRouter('/promo-codes', { status: 'active' })
    provideHost({ router } as any)

    const scope1 = effectScope()
    const primary = scope1.run(() => useUrlState({ status: '' }, { debounce: 0 }))!
    expect(primary.status).toBe('active')

    // A drawer mounted while primary is active with overlapping key `status` stays in memory.
    const scope2 = effectScope()
    const secondary = scope2.run(() => useUrlState({ status: '' }, { debounce: 0 }))!
    expect(secondary.status).toBe('')
    secondary.status = 'expired'
    await nextTick()
    await flushPromises()
    expect(replace).not.toHaveBeenCalled()
    expect(currentRoute.value.query).toEqual({ status: 'active' })

    // Disposing primary (e.g. tab switch) releases the claim for the next tab.
    scope2.stop()
    scope1.stop()
    const scope3 = effectScope()
    const nextTab = scope3.run(() => useUrlState({ status: '' }, { debounce: 0 }))!
    expect(nextTab.status).toBe('active')
    scope3.stop()
  })

  it('integrates with useList to hydrate before initial fetch, batch filter+page reset into one replace, and reload once on Back', async () => {
    const { router, currentRoute, replace } = makeFakeRouter('/accounts', { status: 'active', page: '2', edit: '9' })
    provideHost({ router } as any)

    const listApi = vi.fn(async (_path: string, q: any) => ({
      items: [q],
      page: { page: q.page, page_size: q.page_size, total: 50 },
      paged: true
    }))
    const client = { list: listApi } as any

    const list = useList(client, '/accounts', { status: '', q: '', ids: '' }, { url: { omit: ['ids'] } })
    await flushPromises()

    // 1. Single initial request directly on page 2 with status=active!
    expect(listApi).toHaveBeenCalledTimes(1)
    expect(listApi).toHaveBeenLastCalledWith('/accounts', { page: 2, page_size: 20, status: 'active', q: '', ids: '' })
    expect(replace).not.toHaveBeenCalled()

    // 2. Changing filter from page 2 resets to page 1, reloads once, and issues ONE router.replace preserving ?edit=9.
    list.filters.status = 'disabled'
    vi.advanceTimersByTime(260)
    await flushPromises()

    expect(list.page.value).toBe(1)
    expect(listApi).toHaveBeenCalledTimes(2)
    expect(listApi).toHaveBeenLastCalledWith('/accounts', { page: 1, page_size: 20, status: 'disabled', q: '', ids: '' })
    expect(replace).toHaveBeenCalledTimes(1)
    expect(currentRoute.value.query).toEqual({ edit: '9', status: 'disabled' })

    // 3. Navigating to page 3 writes ?page=3 immediately.
    list.page.value = 3
    await flushPromises()
    expect(listApi).toHaveBeenCalledTimes(3)
    expect(currentRoute.value.query).toEqual({ edit: '9', status: 'disabled', page: '3' })

    // 4. Browser Back restores ?status=active&page=2 and reloads ONCE immediately without calling replace.
    replace.mockClear()
    currentRoute.value = { path: '/accounts', query: { edit: '9', status: 'active', page: '2' } }
    await nextTick()
    vi.advanceTimersByTime(300)
    await flushPromises()

    expect(list.filters.status).toBe('active')
    expect(list.page.value).toBe(2)
    expect(listApi).toHaveBeenCalledTimes(4)
    expect(replace).not.toHaveBeenCalled()
  })
})

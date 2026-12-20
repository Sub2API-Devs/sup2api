import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, effectScope, h, nextTick, provide, reactive, ref, watch, type EffectScope } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter, type LocationQuery, type Router } from 'vue-router'
import {
  MAX_PAGE_SIZE,
  URL_SCOPE_KEY,
  provideHost,
  urlEnum,
  urlId,
  urlInt,
  useDraftFilters,
  useList,
  useUrlState
} from './index'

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

  it('applies parse() sanitization: an explicit undefined rejects a key, keys parse leaves alone keep the built-in coercion', () => {
    const { router } = makeFakeRouter('/me/usage', { user_id: '999', model: 'gpt-6.3-astra', limit: '5', flag: 'true', group_id: 'abc', other: 'x' })
    provideHost({ router } as any)

    const state = useUrlState(
      { user_id: '', model: '', limit: 10, flag: false, group_id: '' },
      { parse: raw => ({ user_id: undefined, model: raw.model, group_id: urlId(raw.group_id) }) }
    )
    // `other` is not an owned key; `user_id` and the invalid `group_id` are rejected.
    expect(state).toEqual({ user_id: '', model: 'gpt-6.3-astra', limit: 5, flag: true, group_id: '' })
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

    // A drawer mounted while primary is active with overlapping key `status` stays in memory (with a dev warning).
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const scope2 = effectScope()
    const secondary = scope2.run(() => useUrlState({ status: '' }, { debounce: 0 }))!
    expect(secondary.status).toBe('')
    expect(warn).toHaveBeenCalledTimes(1)
    expect(warn.mock.calls[0][0]).toContain('status')
    expect(warn.mock.calls[0][0]).toContain('/promo-codes')
    warn.mockRestore()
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

describe('URL helpers, validation and draft filters (UI 4.4)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    provideHost(null)
  })

  afterEach(() => {
    provideHost(null)
    vi.useRealTimers()
  })

  it('urlInt / urlId / urlEnum validate raw query strings', () => {
    expect(urlInt('5')).toBe(5)
    expect(urlInt('0')).toBeUndefined()
    expect(urlInt('0', { min: 0 })).toBe(0)
    expect(urlInt('-2', { min: -5 })).toBe(-2)
    expect(urlInt('1.5')).toBeUndefined()
    expect(urlInt('300', { max: MAX_PAGE_SIZE })).toBeUndefined()
    expect(urlInt('99999999999999999999')).toBeUndefined()
    expect(urlInt(undefined)).toBeUndefined()

    expect(urlId('')).toBe('')
    expect(urlId('007')).toBe('7')
    for (const bad of ['abc', '-1', '0', undefined]) expect(urlId(bad), String(bad)).toBeUndefined()

    expect(urlEnum('a', ['a', 'b'])).toBe('a')
    expect(urlEnum('z', ['a', 'b'], 'b')).toBe('b')
    expect(urlEnum(undefined, ['a'])).toBeUndefined()
  })

  it('validates page and page_size in useUrlState and useList (page_size capped at 200)', () => {
    expect(MAX_PAGE_SIZE).toBe(200)
    provideHost({ router: makeFakeRouter('/a', { page: '-3', page_size: '999' }).router } as any)
    expect(useUrlState({ page: 1, page_size: 50 })).toEqual({ page: 1, page_size: 50 })

    provideHost({ router: makeFakeRouter('/a', { page: '2.5', page_size: '200' }).router } as any)
    expect(useUrlState({ page: 1, page_size: 50 })).toEqual({ page: 1, page_size: 200 })

    provideHost({ router: makeFakeRouter('/a', { page: '4', page_size: '500' }).router } as any)
    const list = useList({ list: vi.fn(async () => ({ items: [], page: { total: 0 } })) } as any, '/rows', {}, { url: true, immediate: false })
    expect([list.page.value, list.pageSize.value]).toEqual([4, 20])
  })

  it('keeps a non-string value written to a string-default filter without a second reload, and honours url.debounce', async () => {
    const fake = makeFakeRouter('/keys')
    provideHost({ router: fake.router } as any)
    const listApi = vi.fn(async (_p: string, q: any) => ({ items: [q], page: { total: 1 } }))
    const list = useList({ list: listApi } as any, '/keys', { group_id: '' as number | '' }, { url: { debounce: 0 } })
    await flushPromises()
    list.filters.group_id = 5
    await flushPromises()
    expect(listApi).toHaveBeenCalledTimes(2)
    expect(fake.currentRoute.value.query).toEqual({ group_id: '5' })
    expect(list.filters.group_id).toBe(5)
  })

  it('useDraftFilters edits a draft, applies or resets on demand and follows applied changes', async () => {
    const applied = reactive({ q: '', status: '' })
    const onSync = vi.fn()
    const scope = effectScope()
    const d = scope.run(() => useDraftFilters(applied, { onSync }))!
    d.draft.q = 'abc'
    await nextTick()
    expect(applied.q).toBe('')
    expect(d.apply()).toBe(true)
    expect(applied.q).toBe('abc')
    expect(d.apply()).toBe(false)

    // URL hydration / Back changes the applied filters: the draft follows.
    applied.status = 'active'
    await nextTick()
    expect(d.draft).toEqual({ q: 'abc', status: 'active' })
    expect(onSync).toHaveBeenLastCalledWith(d.draft, applied)

    expect(d.reset({ status: 'disabled' })).toBe(true)
    expect(applied).toEqual({ q: '', status: 'disabled' })
    scope.stop()
  })

  it('useDraftFilters maps a draft of another shape', () => {
    const applied = reactive({ user_ids: '' })
    const scope = effectScope()
    const d = scope.run(() =>
      useDraftFilters(applied, {
        toDraft: a => ({ users: a.user_ids ? a.user_ids.split(',') : [] }),
        fromDraft: dr => ({ user_ids: dr.users.join(',') }),
        initial: () => ({ users: [] as string[] })
      })
    )!
    d.draft.users = ['1', '2']
    expect(d.apply()).toBe(true)
    expect(applied.user_ids).toBe('1,2')
    expect(d.reset()).toBe(true)
    expect(applied.user_ids).toBe('')
    scope.stop()
  })
})

// ---------------------------------------------------------------------------
// Real vue-router (memory history, an async global guard): navigations commit
// a few microtasks after they start, as in the console.

const Page = defineComponent({ render: () => null })

async function realRouter(start: string) {
  const history = createMemoryHistory()
  const router = createRouter({
    history,
    routes: [
      { path: '/a', component: Page },
      // A lazily loaded page: the navigation stays pending for 400 ms.
      { path: '/other', component: () => new Promise(resolve => setTimeout(() => resolve(Page), 400)) }
    ]
  })
  router.beforeEach(async () => {
    await Promise.resolve()
  })
  await router.push(start)
  provideHost({ router } as any)
  return { router, push: vi.spyOn(history, 'push'), replace: vi.spyOn(history, 'replace') }
}

function rowsApi(total: number, pageCount = Infinity) {
  return vi.fn(async (_p: string, q: any) => ({ items: q.page > pageCount ? [] : [q], page: { total } }))
}

describe('URL synchronization against a real vue-router (UI 4.4 regressions)', () => {
  let scopes: EffectScope[] = []
  const inScope = <R>(fn: () => R): R => {
    const scope = effectScope()
    scopes.push(scope)
    return scope.run(fn)!
  }

  beforeEach(() => {
    vi.useFakeTimers()
    provideHost(null)
  })

  afterEach(() => {
    for (const s of scopes) s.stop()
    scopes = []
    provideHost(null)
    vi.useRealTimers()
  })

  it('M1: a parent replace landing inside the debounce window never rolls back a child preset', async () => {
    const { router } = await realRouter('/a?account=123')
    const listApi = rowsApi(1)
    let list!: ReturnType<typeof useList>
    let state!: { model: string }
    const Child = defineComponent({
      setup() {
        list = useList({ list: listApi } as any, '/rows', { account_id: '' }, { url: true })
        state = useUrlState({ model: '' })
        // Link presets written right after hydration (?account=<id> jump-in).
        list.filters.account_id = String(router.currentRoute.value.query.account ?? '')
        state.model = 'gpt'
        return () => null
      }
    })
    const Parent = defineComponent({
      setup() {
        // Consumes ?account= asynchronously while the child mounts.
        void router.replace({ query: { tab: 'status' } })
        return () => h(Child)
      }
    })
    const w = mount(Parent)
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ tab: 'status' })
    expect(list.filters.account_id).toBe('123')
    expect(state.model).toBe('gpt')

    await vi.advanceTimersByTimeAsync(260)
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ tab: 'status', account_id: '123', model: 'gpt' })
    expect(list.filters.account_id).toBe('123')
    expect(state.model).toBe('gpt')
    expect(listApi).toHaveBeenCalledTimes(2)
    expect(listApi).toHaveBeenLastCalledWith('/rows', { page: 1, page_size: 20, account_id: '123' })
    w.unmount()
  })

  it('M2: two instances changing in the same tick merge into one replace and keep both values', async () => {
    const { router, push, replace } = await realRouter('/a?page=3')
    const { view, table } = inScope(() => ({
      view: useUrlState({ action: '' }, { debounce: 0 }),
      table: useUrlState({ page: 1, page_size: 20 }, { debounce: 0 })
    }))
    expect(table.page).toBe(3)
    view.action = 'login'
    table.page = 1
    await flushPromises()
    expect(push).not.toHaveBeenCalled()
    expect(replace).toHaveBeenCalledTimes(1)
    expect(router.currentRoute.value.query).toEqual({ action: 'login' })
    expect(view.action).toBe('login')
    expect(table.page).toBe(1)

    // A second write while the first navigation is still in flight stacks on its target.
    view.action = 'logout'
    await Promise.resolve()
    await Promise.resolve()
    table.page = 2
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ action: 'logout', page: '2' })
    expect([view.action, table.page]).toEqual(['logout', 2])
  })

  it('M2: two prefixed lists moving pages in the same tick end in one push', async () => {
    const { router, push, replace } = await realRouter('/a?a_page=2&b_page=2')
    const { a, b } = inScope(() => ({
      a: useList({ list: rowsApi(1000) } as any, '/a-rows', {}, { url: { prefix: 'a_' } }),
      b: useList({ list: rowsApi(1000) } as any, '/b-rows', {}, { url: { prefix: 'b_' } })
    }))
    await flushPromises()
    a.page.value = 5
    b.page.value = 3
    await flushPromises()
    expect(replace).not.toHaveBeenCalled()
    expect(push).toHaveBeenCalledTimes(1)
    expect(router.currentRoute.value.query).toEqual({ a_page: '5', b_page: '3' })
    expect([a.page.value, b.page.value]).toEqual([5, 3])
  })

  it('M3: a non-empty default switched to "" survives a reload through parse', async () => {
    const { router } = await realRouter('/a')
    const make = () =>
      useUrlState({ result: 'suspicious' }, { parse: raw => ({ result: urlEnum(raw.result, ['', 'suspicious', 'flagged'] as const) }) })
    const first = effectScope()
    const a = first.run(make)!
    a.result = ''
    await vi.advanceTimersByTimeAsync(260)
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ result: '' })
    first.stop()

    expect(inScope(make).result).toBe('')
  })

  it('S7: page moves push entries Back walks through; filter and page size changes replace', async () => {
    const { router, push, replace } = await realRouter('/a')
    const listApi = rowsApi(1000)
    const list = inScope(() => useList({ list: listApi } as any, '/rows', { q: '' }, { url: true }))
    await flushPromises()
    list.page.value = 2
    await flushPromises()
    list.page.value = 3
    await flushPromises()
    expect(push).toHaveBeenCalledTimes(2)
    expect(replace).not.toHaveBeenCalled()
    expect(router.currentRoute.value.query).toEqual({ page: '3' })

    router.back()
    await flushPromises()
    expect(list.page.value).toBe(2)
    expect(listApi).toHaveBeenLastCalledWith('/rows', { page: 2, page_size: 20, q: '' })
    router.back()
    await flushPromises()
    expect(list.page.value).toBe(1)
    expect(listApi).toHaveBeenLastCalledWith('/rows', { page: 1, page_size: 20, q: '' })
    expect(replace).not.toHaveBeenCalled()

    // Typing a search replaces: no history entry per keystroke.
    list.filters.q = 'a'
    await vi.advanceTimersByTimeAsync(260)
    list.filters.q = 'ab'
    await vi.advanceTimersByTimeAsync(260)
    await flushPromises()
    expect(push).toHaveBeenCalledTimes(2)
    expect(router.currentRoute.value.query).toEqual({ q: 'ab' })

    list.page.value = 2
    await flushPromises()
    expect(push).toHaveBeenCalledTimes(3)
    // A page size change (SPagination resets to page 1 in the same tick) replaces.
    list.pageSize.value = 50
    list.page.value = 1
    await flushPromises()
    expect(push).toHaveBeenCalledTimes(3)
    expect(router.currentRoute.value.query).toEqual({ q: 'ab', page_size: '50' })

    // Back leaves the page-size entry for the search entry, never an older search term.
    router.back()
    await flushPromises()
    expect(router.currentRoute.value.query).toEqual({ q: 'ab' })
    expect([list.filters.q, list.page.value, list.pageSize.value]).toEqual(['ab', 1, 20])
  })

  it('S9: a pending filter write never cancels a cross-route navigation still loading its page', async () => {
    const { router, replace } = await realRouter('/a')
    const state = inScope(() => useUrlState({ q: '' }))
    state.q = 'x'
    const nav = router.push('/other')
    await vi.advanceTimersByTimeAsync(300)
    expect(replace).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(200)
    expect(await nav).toBeUndefined()
    expect(router.currentRoute.value.path).toBe('/other')
    expect(replace).not.toHaveBeenCalled()
  })

  it('S10: a value derived while an external change is applied is written back with replace', async () => {
    const { router, push, replace } = await realRouter('/a')
    const state = inScope(() => {
      const s = useUrlState({ tab: 'pending', page: 1 }, { debounce: 0 })
      watch(
        () => s.tab,
        () => {
          s.page = 1
        }
      )
      return s
    })
    await router.push('/a?tab=update&page=3')
    push.mockClear()
    await flushPromises()
    expect(state).toEqual({ tab: 'update', page: 1 })
    expect(router.currentRoute.value.query).toEqual({ tab: 'update' })
    expect(replace).toHaveBeenCalledTimes(1)
    expect(push).not.toHaveBeenCalled()
  })

  it('S11: a page past the last one falls back to the last page with replace', async () => {
    const { router, push, replace } = await realRouter('/a?page=999')
    const listApi = rowsApi(45, 3)
    const list = inScope(() => useList({ list: listApi } as any, '/rows', {}, { url: true }))
    await flushPromises()
    expect(list.page.value).toBe(3)
    expect(listApi).toHaveBeenCalledTimes(2)
    expect(listApi).toHaveBeenLastCalledWith('/rows', { page: 3, page_size: 20 })
    expect(list.items.value).toHaveLength(1)
    expect(router.currentRoute.value.query).toEqual({ page: '3' })
    expect(replace).toHaveBeenCalledTimes(1)
    expect(push).not.toHaveBeenCalled()
  })

  it('onExternalChange runs once after Back applied a change of the owned keys only', async () => {
    const { router } = await realRouter('/a')
    const onExternalChange = vi.fn()
    const state = inScope(() => useUrlState({ q: '' }, { onExternalChange, debounce: 0 }))
    await router.push('/a?tab=x')
    await flushPromises()
    expect(onExternalChange).not.toHaveBeenCalled()
    await router.push('/a?tab=x&q=codex')
    await flushPromises()
    expect(state.q).toBe('codex')
    expect(onExternalChange).toHaveBeenCalledTimes(1)
  })
})

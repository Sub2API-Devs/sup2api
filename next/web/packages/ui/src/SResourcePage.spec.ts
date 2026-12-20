import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises } from '@vue/test-utils'
import { defineComponent, h, ref, type Component } from 'vue'
import type { Router } from 'vue-router'
import { provideHost, useList, useUrlState, type HostContext } from '@sub2api/host'
import SDrawer from './SDrawer.vue'
import SModal from './SModal.vue'
import SResourcePage from './SResourcePage.vue'
import { mountPinned } from './testViewport'

enableAutoUnmount(afterEach)

function fakeRouter(path: string, query: Record<string, string>) {
  const currentRoute = ref({ path, query: { ...query } })
  const replace = vi.fn(async (to: { query?: Record<string, any> }) => {
    const clean: Record<string, string> = {}
    for (const [k, v] of Object.entries(to.query ?? {})) if (v !== undefined) clean[k] = String(v)
    currentRoute.value = { path, query: clean }
  })
  provideHost({ router: { currentRoute, replace } as unknown as Router, i18n: { t: (k: string) => k } } as unknown as HostContext)
  return { currentRoute, replace }
}

describe('URL query synchronization of @sub2api/ui surfaces (UI 4.4)', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    provideHost(null)
    vi.useRealTimers()
    document.body.innerHTML = ''
  })

  const overlays: [string, Component][] = [
    ['SModal', SModal],
    ['SDrawer', SDrawer]
  ]
  for (const [name, Overlay] of overlays) {
    it(`keeps lists inside ${name} in memory: they neither read nor write the page URL`, async () => {
      const { currentRoute, replace } = fakeRouter('/accounts', { status: 'active', page: '2' })
      let state!: { status: string }
      let list!: ReturnType<typeof useList>
      const Inner = defineComponent({
        setup() {
          state = useUrlState({ status: '' }, { debounce: 0 })
          list = useList({ list: async () => ({ items: [], page: { total: 0 } }) } as any, '/rows', { q: '' }, { url: true, immediate: false })
          return () => h('div', 'inner')
        }
      })
      mountPinned(() => h(Overlay, { open: true, title: 'T' }, { default: () => h(Inner) }), {}, { compact: false })
      await flushPromises()
      expect(state.status).toBe('')
      expect(list.page.value).toBe(1)
      state.status = 'disabled'
      list.filters.q = 'x'
      await vi.advanceTimersByTimeAsync(300)
      await flushPromises()
      expect(replace).not.toHaveBeenCalled()
      expect(currentRoute.value.query).toEqual({ status: 'active', page: '2' })
    })
  }

  it('SResourcePage :url="true" hydrates the search and page from the URL and writes changes back', async () => {
    const { currentRoute, replace } = fakeRouter('/p/shop', { q: 'foo', page: '2', tab: 'items' })
    const list = vi.fn(async (_p: string, q: any) => ({ items: [{ id: 1 }], page: { total: 100, page: q.page, page_size: q.page_size } }))
    const w = mountPinned(SResourcePage, { props: { client: { list } as any, path: '/items', columns: [{ key: 'id', label: 'ID' }], search: 'q', url: true } }, { compact: false })
    await flushPromises()
    expect(list).toHaveBeenCalledTimes(1)
    expect(list).toHaveBeenLastCalledWith('/items', { page: 2, page_size: 20, q: 'foo' })

    await w.find('input[type="search"]').setValue('bar')
    await vi.advanceTimersByTimeAsync(300)
    await flushPromises()
    expect(replace).toHaveBeenCalledTimes(1)
    expect(currentRoute.value.query).toEqual({ q: 'bar', tab: 'items' })
    expect(list).toHaveBeenLastCalledWith('/items', { page: 1, page_size: 20, q: 'bar' })
  })

  it('SResourcePage leaves the URL alone without `url`', async () => {
    const { replace } = fakeRouter('/p/shop', { q: 'foo' })
    const list = vi.fn(async () => ({ items: [], page: { total: 0 } }))
    mountPinned(SResourcePage, { props: { client: { list } as any, path: '/items', columns: [], search: 'q' } }, { compact: false })
    await flushPromises()
    expect(list).toHaveBeenLastCalledWith('/items', { page: 1, page_size: 20, q: '' })
    expect(replace).not.toHaveBeenCalled()
  })
})

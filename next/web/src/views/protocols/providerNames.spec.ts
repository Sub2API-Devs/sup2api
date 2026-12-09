import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import { i18n } from '@/i18n'
import { resetProviderNames, useProviderNames } from './providerNames'

const mocks = vi.hoisted(() => ({ list: vi.fn(), perms: ['plugin:read'] }))
vi.mock('@sub2api/host', async (original) => ({ ...(await original<object>()), api: { list: mocks.list } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ has: (p: string) => mocks.perms.includes(p) }) }))
enableAutoUnmount(afterEach)

const plugin = (key: string) => ({ key, name: { en: `Name of ${key}`, zh: `Name of ${key}` } })
/** GET /plugins answered a page at a time. */
const paged = (keys: string[], size: number) => async (_path: string, q: { page?: number }) => {
  const page = q.page ?? 1
  return { items: keys.slice((page - 1) * size, page * size).map(plugin), paged: true, page: { total: keys.length } }
}

/** Renders the provider names of `ids`, one per line. */
const render = (ids: string[]) =>
  mount(
    defineComponent(() => {
      const { providerName } = useProviderNames()
      return () => h('ul', ids.map((id) => h('li', providerName(id))))
    }),
    { global: { plugins: [i18n] } }
  )
const names = (w: ReturnType<typeof render>) => w.findAll('li').map((li) => li.text())

beforeEach(() => {
  resetProviderNames()
  mocks.list.mockReset()
  mocks.perms = ['plugin:read']
  i18n.global.locale.value = 'en'
})

describe('provider names', () => {
  it('asks nothing while only the core is named', async () => {
    const w = render(['core'])
    await flushPromises()
    expect(names(w)).toEqual(['Built-in'])
    expect(mocks.list).not.toHaveBeenCalled()
  })

  it('names the plugins of every page, asked once', async () => {
    mocks.list.mockImplementation(paged(['_a__one', '_a__two', '_a__three'], 2))
    const w = render(['_a__one', '_a__three'])
    await flushPromises()
    expect(names(w)).toEqual(['Name of _a__one', 'Name of _a__three'])
    expect(mocks.list.mock.calls.map(([path, q]) => [path, q.page])).toEqual([['/plugins', 1], ['/plugins', 2]])
    render(['_a__two'])
    await flushPromises()
    expect(mocks.list).toHaveBeenCalledTimes(2)
  })

  it('shows the ids and sends nothing without plugin:read', async () => {
    mocks.perms = []
    const w = render(['_a__one'])
    await flushPromises()
    expect(names(w)).toEqual(['a/one'])
    expect(mocks.list).not.toHaveBeenCalled()
  })
})

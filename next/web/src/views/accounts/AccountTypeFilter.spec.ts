import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h, nextTick, reactive, ref } from 'vue'
import { i18n } from '@/i18n'
import AccountTypeFilter from './AccountTypeFilter.vue'
import { useAccountTypes } from './accountTypes'
import { typeCountsQuery, useAccountTypeCounts, type TypeCounts } from './useAccountTypeCounts'
import { useAccountFilters } from './useAccountFilters'

const mocks = vi.hoisted(() => ({ get: vi.fn() }))
vi.mock('@sub2api/host', async original => ({ ...(await original<typeof import('@sub2api/host')>()), api: { get: mocks.get } }))

enableAutoUnmount(afterEach)
afterEach(() => {
  document.body.innerHTML = ''
})

const TYPES = [
  { plugin_key: 'anthropic', plugin_name: { en: 'Anthropic' }, type: 'apikey', label: { en: 'API Key' }, icon: 'assets/anthropic.svg', asset_base: '/plugin-ui/anthropic/1' },
  { plugin_key: 'vertex', plugin_name: { en: 'Vertex AI' }, type: 'vertex_sa', label: { en: 'Service account' } },
  { plugin_key: 'vertex', plugin_name: { en: 'Vertex AI' }, type: 'vertex_apikey', label: { en: 'API Key' } },
  { plugin_key: 'relay', plugin_name: { en: 'Claude relay' }, type: 'relay_key', label: { en: 'Relay key' } }
]
const COUNTS: TypeCounts = {
  items: [
    { plugin_key: 'anthropic', type: 'apikey', count: 12 },
    { plugin_key: 'vertex', type: 'vertex_apikey', count: 2 },
    { plugin_key: 'vertex', type: 'vertex_sa', count: 3 }
  ],
  total: 17
}

/** Answers GET /account-types with TYPES and GET /accounts/type-counts with `counts` (a function of the query). */
function serve(counts: (query: Record<string, string>) => TypeCounts = () => COUNTS) {
  mocks.get.mockImplementation(async (path: string, query: Record<string, string>) => (path === '/account-types' ? TYPES : counts(query)))
}

/** The filter over a model and the counts of `filters`, as the accounts list wires them. */
function render(initial = '') {
  const filters = reactive<Record<string, string>>({ status: '', q: '', plugin_key: '', type: '' })
  const loads = ref(0)
  const host = defineComponent({
    setup() {
      const { typeFilter } = useAccountFilters(filters, () => {})
      typeFilter.value = initial
      const counts = useAccountTypeCounts(filters, loads)
      return () => h(AccountTypeFilter, { modelValue: typeFilter.value, 'onUpdate:modelValue': (v: string) => (typeFilter.value = v), count: counts.count, total: counts.total.value })
    }
  })
  const w = mount(host, { global: { plugins: [i18n] }, attachTo: document.body })
  return { w, filters, loads }
}
const menu = () => document.querySelector<HTMLElement>('[data-testid="account-type-menu"]')
const options = () => Array.from(document.querySelectorAll<HTMLButtonElement>('[data-testid="account-type-option"]'))
/** Each option as "<icon letter> <name> <count>" (an image icon has no text), "✓" when checked. */
const rows = () => options().map((b) => [...Array.from(b.children).map((c) => c.textContent?.trim()).filter(Boolean), ...(b.getAttribute('aria-checked') === 'true' ? ['✓'] : [])].join(' '))
async function open(w: ReturnType<typeof render>['w']) {
  await w.get('[data-testid="account-type-filter"]').trigger('click')
  await flushPromises()
}
async function search(text: string) {
  const input = document.querySelector<HTMLInputElement>('[data-testid="account-type-search"]')!
  input.value = text
  input.dispatchEvent(new Event('input'))
  await nextTick()
}

describe('AccountTypeFilter', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    i18n.global.locale.value = 'zh'
    serve()
    await useAccountTypes().load(true)
  })

  it('lists all types with the total, each plugin with its icon and count, and the types of a plugin with several', async () => {
    const { w } = render()
    await flushPromises()
    expect(w.get('[data-testid="account-type-filter"]').text()).toBe('类型')
    await open(w)
    expect(rows()).toEqual(['所有类型 17 ✓', 'Anthropic 12', 'V Vertex AI 5', 'Service account 3', 'API Key 2', 'C Claude relay 0'])
    // The plugin's manifest icon, resolved below its asset base.
    expect(options()[1].querySelector('img')?.getAttribute('src')).toBe('/plugin-ui/anthropic/1/assets/anthropic.svg')
    // The search box takes the focus once the menu is open.
    await new Promise((r) => setTimeout(r))
    expect(document.activeElement?.getAttribute('data-testid')).toBe('account-type-search')
  })

  it('picks a plugin or one of its types into plugin_key / type, shows it on the chip and checks it', async () => {
    const { w, filters } = render()
    await flushPromises()
    await open(w)
    options().find((b) => b.dataset.value === 'vertex')!.click()
    await flushPromises()
    expect(filters).toMatchObject({ plugin_key: 'vertex', type: '' })
    expect(menu()).toBeNull()
    expect(w.get('[data-testid="account-type-filter-value"]').text()).toBe('Vertex AI')
    await open(w)
    expect(rows()[2]).toBe('V Vertex AI 5 ✓')
    options().find((b) => b.dataset.value === 'vertex/vertex_sa')!.click()
    await flushPromises()
    expect(filters).toMatchObject({ plugin_key: 'vertex', type: 'vertex_sa' })
    expect(w.get('[data-testid="account-type-filter-value"]').text()).toBe('Vertex AI · Service account')
  })

  it('filters the options by the search text, keeping a plugin with a matching type, and Enter picks the first', async () => {
    const { w, filters } = render()
    await flushPromises()
    await open(w)
    await search('vert')
    expect(rows()).toEqual(['V Vertex AI 5', 'Service account 3', 'API Key 2'])
    await search('service')
    expect(rows()).toEqual(['V Vertex AI 5', 'Service account 3'])
    await search('nothing-like-it')
    expect(rows()).toEqual([])
    expect(menu()?.textContent).toContain('没有匹配的类型')
    await search('relay')
    expect(rows()).toEqual(['C Claude relay 0'])
    document.querySelector<HTMLInputElement>('[data-testid="account-type-search"]')!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter' }))
    await flushPromises()
    expect(filters).toMatchObject({ plugin_key: 'relay', type: '' })
  })

  it('clears the pick from "Clear filter", which is disabled while nothing is picked', async () => {
    const { w, filters } = render('vertex/vertex_apikey')
    await flushPromises()
    expect(w.get('[data-testid="account-type-filter-value"]').text()).toBe('Vertex AI · API Key')
    await open(w)
    document.querySelector<HTMLButtonElement>('[data-testid="account-type-clear"]')!.click()
    await flushPromises()
    expect(filters).toMatchObject({ plugin_key: '', type: '' })
    expect(w.find('[data-testid="account-type-filter-value"]').exists()).toBe(false)
    await open(w)
    expect(document.querySelector<HTMLButtonElement>('[data-testid="account-type-clear"]')!.disabled).toBe(true)
  })

  it('counts follow the other filters but not the type filter itself', async () => {
    serve((query) => (query.status === 'disabled' ? { items: [{ plugin_key: 'vertex', type: 'vertex_sa', count: 1 }], total: 1 } : COUNTS))
    const { w, filters, loads } = render()
    await flushPromises()
    // Picking a type asks with the same query (the type is not sent) and keeps every count.
    await open(w)
    options().find((b) => b.dataset.value === 'anthropic')!.click()
    loads.value++
    await flushPromises()
    const queries = mocks.get.mock.calls.filter(([path]) => path === '/accounts/type-counts').map(([, q]) => q)
    expect(queries.at(-1)).toEqual({})
    await open(w)
    expect(rows()).toEqual(['所有类型 17', 'Anthropic 12 ✓', 'V Vertex AI 5', 'Service account 3', 'API Key 2', 'C Claude relay 0'])
    // Another filter changes the counts (the list reloads, and so do they).
    filters.status = 'disabled'
    loads.value++
    await flushPromises()
    expect(rows()).toEqual(['所有类型 1', 'Anthropic 0 ✓', 'V Vertex AI 1', 'Service account 1', 'API Key 0', 'C Claude relay 0'])
  })
})

describe('useAccountTypeCounts', () => {
  beforeEach(() => vi.clearAllMocks())

  it('sends every filter set except plugin_key and type', () => {
    expect(typeCountsQuery({ q: 'pro', status: '', plugin_key: 'codex', type: 'codex_oauth', group_id: '3' })).toEqual({ q: 'pro', group_id: '3' })
  })

  it('drops the answer of an older request and shows no counts after a failed one', async () => {
    let answer: (v: TypeCounts) => void = () => {}
    mocks.get.mockImplementationOnce(() => new Promise((r) => (answer = r)))
    mocks.get.mockResolvedValueOnce({ items: [{ plugin_key: 'a', type: 'x', count: 4 }], total: 4 })
    const loads = ref(0)
    let counts!: ReturnType<typeof useAccountTypeCounts>
    mount(defineComponent({ setup: () => ((counts = useAccountTypeCounts(reactive({}), loads)), () => null) }))
    loads.value++
    await flushPromises()
    answer({ items: [{ plugin_key: 'a', type: 'x', count: 99 }], total: 99 })
    await flushPromises()
    expect([counts.count('a'), counts.count('a/x'), counts.count('b'), counts.total.value]).toEqual([4, 4, 0, 4])
    mocks.get.mockRejectedValueOnce(new Error('503'))
    loads.value++
    await flushPromises()
    expect([counts.count('a'), counts.total.value]).toEqual([undefined, undefined])
  })
})

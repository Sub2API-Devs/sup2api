import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createAccountsList, type AccountsPage, type AccountsQuery } from './createAccountsList'

type Page = AccountsPage<number>

describe('createAccountsList', () => {
  const fetchOverview = vi.fn<(silent: boolean) => Promise<{ total: number }>>()
  const fetchAccounts = vi.fn<(query: AccountsQuery, silent: boolean) => Promise<Page>>()
  const create = () => createAccountsList({ fetchOverview, fetchAccounts })
  const lastQuery = () => fetchAccounts.mock.calls.at(-1)?.[0]

  beforeEach(() => {
    fetchOverview.mockReset().mockResolvedValue({ total: 1 })
    fetchAccounts.mockReset().mockResolvedValue({ items: [7], total: 1 })
  })

  it('loads counters and rows, showing progress only when asked by the user', async () => {
    const list = create()
    expect(list.stats.value).toBeNull()
    const loading = list.load()
    expect(list.loading.value).toBe(true)
    await loading
    expect([list.loading.value, list.stats.value, list.accounts.value, list.total.value]).toEqual([false, { total: 1 }, [7], 1])
    const silent = list.load(true)
    expect(list.loading.value).toBe(false)
    await silent
    expect(fetchAccounts.mock.calls.map(([, quiet]) => quiet)).toEqual([false, true])
  })

  it('searches only once the text is submitted, whatever reloads the list meanwhile', async () => {
    const list = create()
    list.filters.page = 4
    list.searchInput.value = ' half a na'
    await list.load(true)
    expect(lastQuery()).toMatchObject({ search: '', page: 4 })
    list.filters.status = 'error'
    await list.applyFilters()
    expect(lastQuery()).toMatchObject({ search: '', status: 'error', page: 1 })
    list.searchInput.value = ' name '
    await list.submitSearch()
    expect(lastQuery()).toMatchObject({ search: 'name', status: 'error', page: 1 })
  })

  it('calls the rows filtered only once they are', async () => {
    const list = create()
    await list.load()
    list.filters.plan_type = 'pro'
    expect(list.filtered.value).toBe(false)
    await list.applyFilters()
    expect(list.filtered.value).toBe(true)
  })

  it('drops a slow answer superseded by a newer query', async () => {
    let answerSlow!: (page: Page) => void
    fetchAccounts.mockReturnValueOnce(new Promise((resolve) => (answerSlow = resolve)))
    const list = create()
    const slow = list.load(true)
    fetchAccounts.mockResolvedValue({ items: [], total: 0 })
    await list.applyFilters()
    answerSlow({ items: [7], total: 1 })
    await slow
    expect([list.accounts.value, list.loading.value]).toEqual([[], false])
  })

  it('falls back to the last page when the current one became empty', async () => {
    fetchAccounts.mockImplementation(async ({ page }) => ({ items: page === 2 ? [7] : [], total: 21 }))
    const list = create()
    list.filters.page = 5
    await list.load()
    expect([list.filters.page, list.accounts.value, list.loading.value]).toEqual([2, [7], false])
  })

  it('keeps the rows of a failed reload and tells that it failed', async () => {
    const list = create()
    await list.load()
    fetchAccounts.mockRejectedValueOnce(new Error('down'))
    await list.load()
    expect([list.accounts.value, list.loadFailed.value, list.loading.value]).toEqual([[7], true, false])
    await list.load()
    expect(list.loadFailed.value).toBe(false)
  })
})

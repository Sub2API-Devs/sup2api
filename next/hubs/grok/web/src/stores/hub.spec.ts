import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchAccounts, fetchOverview, revealAccountKey, rotateAccountKey } from '@/api/hub'
import type { AccountsPage, OverviewStats } from '@/api/types'
import { makeAccount } from '@/testing/accounts'
import { createHubStore } from './hub'

vi.mock('@/api/hub', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/hub')>()),
  fetchAccounts: vi.fn(),
  fetchOverview: vi.fn(),
  revealAccountKey: vi.fn(),
  rotateAccountKey: vi.fn()
}))

const row = makeAccount()
const page = (items = [row], total = items.length): AccountsPage => ({ items, total, page: 1, page_size: 20 })
const stats: OverviewStats = { total_accounts: 1, active: 1, active_sessions: 2, rate_limited: 0, auth_expired: 0, error: 0 }

describe('stores/hub', () => {
  beforeEach(() => {
    vi.mocked(fetchOverview).mockReset().mockResolvedValue(stats)
    vi.mocked(fetchAccounts).mockReset().mockResolvedValue(page())
    vi.mocked(rotateAccountKey).mockReset().mockResolvedValue('gkh_ak_new')
    vi.mocked(revealAccountKey).mockReset().mockResolvedValue('gkh_ak_now')
  })

  it('loads rows and counters and knows whether they were filtered', async () => {
    const store = createHubStore()
    const loading = store.loadDashboard()
    expect(store.loading.value).toBe(true)
    await loading
    expect([store.loading.value, store.total.value, store.stats.value, store.filtered.value]).toEqual([false, 1, stats, false])
    store.filters.page = 4
    store.filters.status = 'error'
    expect(store.filtered.value).toBe(false)
    await store.applyFilterChange()
    expect([store.filters.page, store.filtered.value]).toEqual([1, true])
  })

  it('drops a slow answer superseded by a newer query', async () => {
    let answerSlow!: (value: AccountsPage) => void
    vi.mocked(fetchAccounts).mockReturnValueOnce(new Promise((resolve) => (answerSlow = resolve)))
    const store = createHubStore()
    const slow = store.loadDashboard(true)
    vi.mocked(fetchAccounts).mockResolvedValue(page([]))
    await store.applyFilterChange()
    answerSlow(page())
    await slow
    expect(store.accounts.value).toEqual([])
  })

  it('falls back to the last page when the current one became empty', async () => {
    vi.mocked(fetchAccounts).mockImplementation(async (query) => page(query.page === 2 ? [row] : [], 21))
    const store = createHubStore()
    store.filters.page = 5
    await store.loadDashboard()
    expect([store.filters.page, store.accounts.value.length]).toEqual([2, 1])
  })

  it('shows a key once and forgets it when the dialog closes', async () => {
    const store = createHubStore()
    await store.showKey(row)
    expect(store.keyDialog).toMatchObject({ visible: true, rotated: false, apiKey: 'gkh_ak_now', account: { id: 7 } })
    store.closeKeyDialog()
    expect(store.keyDialog).toMatchObject({ visible: false, apiKey: '', account: null })
    await store.rotateKey(row)
    expect(store.keyDialog).toMatchObject({ visible: true, rotated: true, apiKey: 'gkh_ak_new' })
    expect(fetchAccounts).toHaveBeenCalledTimes(1)
  })

  it('frees the row again after a failure', async () => {
    vi.mocked(rotateAccountKey).mockRejectedValue(new Error('down'))
    const store = createHubStore()
    const rotating = store.rotateKey(row)
    expect(store.busyMap['rotate:7']).toBe(true)
    await expect(rotating).rejects.toThrow('down')
    expect(store.busyMap['rotate:7']).toBe(false)
    expect(store.keyDialog.visible).toBe(false)
  })
})

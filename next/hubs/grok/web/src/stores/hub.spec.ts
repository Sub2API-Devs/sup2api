import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchAccounts, fetchOverview, revealAccountKey, rotateAccountKey } from '@/api/hub'
import type { OverviewStats } from '@/api/types'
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
const stats: OverviewStats = { total_accounts: 1, active: 1, active_sessions: 2, rate_limited: 0, auth_expired: 0, error: 0 }

describe('stores/hub', () => {
  beforeEach(() => {
    vi.mocked(fetchOverview).mockReset().mockResolvedValue(stats)
    vi.mocked(fetchAccounts).mockReset().mockResolvedValue({ items: [row], total: 1 })
    vi.mocked(rotateAccountKey).mockReset().mockResolvedValue('gkh_ak_new')
    vi.mocked(revealAccountKey).mockReset().mockResolvedValue('gkh_ak_now')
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

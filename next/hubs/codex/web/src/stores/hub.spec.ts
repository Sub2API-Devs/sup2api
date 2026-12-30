import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fetchAccounts, fetchOverview, rotateAccountKey } from '@/api/hub'
import { makeAccount } from '@/testing/accounts'
import { createHubStore } from './hub'

vi.mock('@/api/hub', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/api/hub')>()),
  fetchAccounts: vi.fn(),
  fetchOverview: vi.fn(),
  rotateAccountKey: vi.fn()
}))

const account = makeAccount({ id: 42 })

// Loading, filters and pagination are those of web-kit's createAccountsList and tested there.
describe('stores/hub', () => {
  beforeEach(() => {
    vi.mocked(fetchOverview).mockReset().mockResolvedValue({ total_accounts: 1, active: 1, telemetry_online: 0, rate_limited: 0, auth_expired: 0, error: 0 })
    vi.mocked(fetchAccounts).mockReset().mockResolvedValue({ items: [account], total: 1 })
    vi.mocked(rotateAccountKey).mockReset().mockResolvedValue({ account_api_key: 'cxh_ak_rotated', key_prefix: 'cxh_ak_rotat' })
  })

  it('shows a rotated key once and forgets it when the dialog closes', async () => {
    const store = createHubStore()
    const rotating = store.rotateKey(account)
    expect(store.busyMap['rotate:42']).toBe(true)
    await rotating
    expect(store.busyMap['rotate:42']).toBe(false)
    expect(store.rotatedKeyDialog).toMatchObject({ visible: true, apiKey: 'cxh_ak_rotated', account: { id: 42 } })
    expect(store.accounts.value).toHaveLength(1)
    store.closeRotatedKeyDialog()
    expect(store.rotatedKeyDialog).toEqual({ visible: false, apiKey: '', account: null })
  })

  it('frees the row again after a failure', async () => {
    vi.mocked(rotateAccountKey).mockRejectedValue(new Error('down'))
    const store = createHubStore()
    await expect(store.rotateKey(account)).rejects.toThrow('down')
    expect([store.busyMap['rotate:42'], store.rotatedKeyDialog.visible]).toEqual([false, false])
  })
})

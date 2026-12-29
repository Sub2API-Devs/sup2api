import { isSilentError, listAll } from '@sub2api/host'
import { isLegacyAccount } from './flow'
import { importLegacyAccount, useGrokBuildHost } from './host'

export interface SyncFailure {
  id: number
  name: string
  error: unknown
}

export interface SyncProgress {
  phase: 'scan' | 'import'
  done: number
  total: number
}

export interface SyncResult {
  imported: number
  skipped: number
  failures: SyncFailure[]
}

interface AccountRow {
  id: number
  name?: string
  credentials?: Record<string, unknown>
}

const SCAN_BATCH = 8

/**
 * Moves every account whose tokens are still stored here to Grok Hub. The
 * account list carries no credentials, so each account is read by itself.
 * Imports run one after the other, so that the hub is not flooded. The hub
 * tells accounts apart by their agent_id: two accounts of one xAI login each
 * get their own.
 */
export async function syncLegacyAccounts(onProgress: (p: SyncProgress) => void): Promise<SyncResult> {
  const { api, plugin } = useGrokBuildHost()
  const accounts = await listAll<AccountRow>(api, '/accounts', { query: { plugin_key: plugin.key } })
  const result: SyncResult = { imported: 0, skipped: 0, failures: [] }
  const legacy: AccountRow[] = []
  const fail = (a: AccountRow, error: unknown) => {
    if (isSilentError(error)) throw error
    result.failures.push({ id: a.id, name: a.name ?? '', error })
  }

  for (let i = 0; i < accounts.length; i += SCAN_BATCH) {
    onProgress({ phase: 'scan', done: i, total: accounts.length })
    const batch = accounts.slice(i, i + SCAN_BATCH)
    const read = await Promise.allSettled(batch.map((a) => api.get<AccountRow>(`/accounts/${a.id}`)))
    read.forEach((r, n) => {
      if (r.status === 'rejected') fail(batch[n], r.reason)
      else if (isLegacyAccount(r.value.credentials)) legacy.push(batch[n])
      else result.skipped++
    })
  }

  for (const [i, a] of legacy.entries()) {
    onProgress({ phase: 'import', done: i, total: legacy.length })
    try {
      const { account_api_key, remote_account_id } = await importLegacyAccount(a.id)
      await api.patch(`/accounts/${a.id}`, { credentials: { account_api_key, remote_account_id } })
      result.imported++
    } catch (e) {
      fail(a, e)
    }
  }
  return result
}

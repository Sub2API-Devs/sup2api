import { reactive, ref } from 'vue'
import { fetchAccounts, fetchOverview, revealAccountKey, rotateAccountKey } from '@/api/hub'
import type { AccountsQuery, GrokAccount, OverviewStats } from '@/api/types'

export type RowAction = 'test' | 'usage' | 'reveal' | 'rotate'

const emptyStats = (): OverviewStats => ({
  total_accounts: 0,
  active: 0,
  active_sessions: 0,
  rate_limited: 0,
  auth_expired: 0,
  error: 0
})

export const busyKey = (action: RowAction, id: number): string => `${action}:${id}`

/** State of the accounts page. */
export function createHubStore() {
  const loading = ref(false)
  const stats = ref<OverviewStats>(emptyStats())
  const filters = reactive<Required<AccountsQuery>>({ search: '', status: 'all', plan_type: 'all', page: 1, page_size: 20 })
  const accounts = ref<GrokAccount[]>([])
  const total = ref(0)
  /** Whether the loaded rows came from a search or filter (not merely one being typed). */
  const filtered = ref(false)
  const busyMap = reactive<Record<string, boolean>>({})
  const keyDialog = reactive({ visible: false, rotated: false, account: null as GrokAccount | null, apiKey: '' })

  let latestRequest = 0

  /** Loads the current page; a response superseded by a newer request is dropped. */
  async function loadDashboard(silent = false): Promise<void> {
    const request = ++latestRequest
    if (!silent) loading.value = true
    const queryFiltered = Boolean(filters.search.trim()) || filters.status !== 'all' || filters.plan_type !== 'all'
    try {
      const [overview, page] = await Promise.all([fetchOverview(silent), fetchAccounts(filters, silent)])
      if (request !== latestRequest) return
      const lastPage = Math.max(1, Math.ceil(page.total / filters.page_size))
      if (page.items.length === 0 && filters.page > lastPage) {
        filters.page = lastPage
        await loadDashboard(silent)
        return
      }
      stats.value = overview
      accounts.value = page.items
      total.value = page.total
      filtered.value = queryFiltered
    } catch {
      // Shown by apiRequest
    } finally {
      if (request === latestRequest) loading.value = false
    }
  }

  async function applyFilterChange(): Promise<void> {
    filters.page = 1
    await loadDashboard()
  }

  /** Marks one action of a row as running while the task lasts. */
  async function withBusy<T>(action: RowAction, id: number, task: () => Promise<T>): Promise<T> {
    const key = busyKey(action, id)
    busyMap[key] = true
    try {
      return await task()
    } finally {
      busyMap[key] = false
    }
  }

  function openKeyDialog(account: GrokAccount, apiKey: string, rotated: boolean): void {
    Object.assign(keyDialog, { visible: Boolean(apiKey), rotated, account, apiKey })
  }

  /** Forgets the key as soon as its dialog closes. */
  function closeKeyDialog(): void {
    Object.assign(keyDialog, { visible: false, account: null, apiKey: '' })
  }

  const revealKey = (row: GrokAccount): Promise<string> =>
    withBusy('reveal', row.id, async () => row.account_api_key || (await revealAccountKey(row.id)))

  async function showKey(row: GrokAccount): Promise<void> {
    openKeyDialog(row, await revealKey(row), false)
  }

  async function rotateKey(row: GrokAccount): Promise<void> {
    openKeyDialog(row, await withBusy('rotate', row.id, () => rotateAccountKey(row.id)), true)
    await loadDashboard(true)
  }

  return {
    loading,
    stats,
    filters,
    accounts,
    total,
    filtered,
    busyMap,
    keyDialog,
    loadDashboard,
    applyFilterChange,
    withBusy,
    closeKeyDialog,
    revealKey,
    showKey,
    rotateKey
  }
}

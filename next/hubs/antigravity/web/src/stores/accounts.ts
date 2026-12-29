import { reactive, ref } from 'vue'
import { fetchAccounts, fetchOverview } from '@/api/hub'
import type { AccountsQuery, HubAccount, OverviewStats } from '@/api/types'

/** The accounts page's list, filters and counters. */
export function createAccountsStore() {
  const loading = ref(false)
  const loadFailed = ref(false)
  /** Null until the first answer. */
  const stats = ref<OverviewStats | null>(null)
  const accounts = ref<HubAccount[]>([])
  const total = ref(0)
  /** Whether the loaded rows came from a search or filter (not merely one being typed). */
  const filtered = ref(false)
  const filters = reactive<AccountsQuery>({ search: '', status: '', plan_type: '', page: 1, page_size: 20 })

  let latestRequest = 0

  /** Loads the current page; a response superseded by a newer request is dropped. */
  async function load(silent = false): Promise<void> {
    const request = ++latestRequest
    if (!silent) loading.value = true
    const query = { ...filters }
    try {
      const [overview, page] = await Promise.all([fetchOverview(silent), fetchAccounts(query, silent)])
      if (request !== latestRequest) return
      const lastPage = Math.max(1, Math.ceil(page.total / query.page_size))
      if (page.items.length === 0 && query.page > lastPage) {
        filters.page = lastPage
        await load(silent)
        return
      }
      stats.value = overview
      accounts.value = page.items
      total.value = page.total
      filtered.value = Boolean(query.search.trim() || query.status || query.plan_type)
      loadFailed.value = false
    } catch {
      // The message was shown by apiRequest; rows already loaded stay.
      if (request === latestRequest) loadFailed.value = true
    } finally {
      if (request === latestRequest) loading.value = false
    }
  }

  function applyFilters(): Promise<void> {
    filters.page = 1
    return load()
  }

  return { loading, loadFailed, stats, accounts, total, filtered, filters, load, applyFilters }
}

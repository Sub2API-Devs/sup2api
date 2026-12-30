import { reactive, ref, type Ref } from 'vue'

export interface AccountsQuery {
  search: string
  /** Empty for any. */
  status: string
  /** Empty for any. */
  plan_type: string
  page: number
  page_size: number
}

export interface AccountsPage<Row> {
  items: Row[]
  total: number
}

export interface AccountsListOptions<Row, Stats> {
  fetchOverview: (silent: boolean) => Promise<Stats>
  fetchAccounts: (query: AccountsQuery, silent: boolean) => Promise<AccountsPage<Row>>
}

/** The accounts page's counters, rows, filters and pagination. */
export function createAccountsList<Row, Stats>({ fetchOverview, fetchAccounts }: AccountsListOptions<Row, Stats>) {
  const loading = ref(false)
  const loadFailed = ref(false)
  /** Null until the first answer. */
  const stats = ref(null) as Ref<Stats | null>
  const accounts = ref([]) as Ref<Row[]>
  const total = ref(0)
  /** Whether the loaded rows came from a search or filter. */
  const filtered = ref(false)
  /** What the list shows. */
  const filters = reactive<AccountsQuery>({ search: '', status: '', plan_type: '', page: 1, page_size: 20 })
  /** What is being typed. It filters nothing until submitSearch, so an automatic reload keeps the shown list. */
  const searchInput = ref('')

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
      filtered.value = Boolean(query.search || query.status || query.plan_type)
      loadFailed.value = false
    } catch {
      // The message was shown by apiRequest; rows already loaded stay.
      if (request === latestRequest) loadFailed.value = true
    } finally {
      if (request === latestRequest) loading.value = false
    }
  }

  /** Reloads from the first page after a filter or the page size changed. */
  function applyFilters(): Promise<void> {
    filters.page = 1
    return load()
  }

  function submitSearch(): Promise<void> {
    filters.search = searchInput.value.trim()
    return applyFilters()
  }

  return { loading, loadFailed, stats, accounts, total, filtered, filters, searchInput, load, applyFilters, submitSearch }
}

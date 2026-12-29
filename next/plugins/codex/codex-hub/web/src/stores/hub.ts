import { reactive, ref } from 'vue'
import { fetchAccounts, fetchOverview, rotateAccountKey } from '@/api/hub'
import type { GptAccount, OverviewStats } from '@/api/types'

export interface HubAccountFilters {
  search: string
  status: string
  plan_type: string
  page: number
  page_size: number
}

export interface RotatedKeyDialogState {
  visible: boolean
  account: GptAccount | null
  apiKey: string
}

export function createEmptyOverviewStats(): OverviewStats {
  return {
    total_accounts: 0,
    active: 0,
    telemetry_online: 0,
    rate_limited: 0,
    auth_expired: 0,
    error: 0,
    disabled: 0
  }
}

export function createHubStore() {
  const loading = ref(false)
  const overviewLoading = ref(false)
  const stats = ref<OverviewStats>(createEmptyOverviewStats())

  const filters = reactive<HubAccountFilters>({
    search: '',
    status: 'all',
    plan_type: 'all',
    page: 1,
    page_size: 20
  })

  const accounts = ref<GptAccount[]>([])
  const total = ref(0)
  /** Whether the loaded rows came from a search or filter (not merely one being typed). */
  const filtered = ref(false)
  const busyMap = reactive<Record<string, boolean>>({})

  const rotatedKeyDialog = reactive<RotatedKeyDialogState>({
    visible: false,
    account: null,
    apiKey: ''
  })

  let latestRequest = 0

  /** Loads the current page; a response superseded by a newer request is dropped. */
  async function loadDashboard(silent = false): Promise<void> {
    const request = ++latestRequest
    if (!silent) {
      loading.value = true
      overviewLoading.value = true
    }
    const queryFiltered =
      Boolean(filters.search.trim()) || filters.status !== 'all' || filters.plan_type !== 'all'
    try {
      const [ov, pageRes] = await Promise.all([
        fetchOverview(silent),
        fetchAccounts(filters, silent)
      ])
      if (request !== latestRequest) return
      const lastPage = Math.max(1, Math.ceil(pageRes.total / filters.page_size))
      if (pageRes.items.length === 0 && filters.page > lastPage) {
        filters.page = lastPage
        await loadDashboard(silent)
        return
      }
      stats.value = ov
      accounts.value = pageRes.items
      total.value = pageRes.total
      filtered.value = queryFiltered
    } catch {
      // Errors surfaced by apiRequest
    } finally {
      if (request === latestRequest) {
        loading.value = false
        overviewLoading.value = false
      }
    }
  }

  async function applyFilterChange(): Promise<void> {
    filters.page = 1
    await loadDashboard(false)
  }

  async function setPage(page: number): Promise<void> {
    filters.page = Math.max(1, page)
    await loadDashboard(false)
  }

  async function setPageSize(pageSize: number): Promise<void> {
    filters.page_size = pageSize
    filters.page = 1
    await loadDashboard(false)
  }

  function revealKey(account: GptAccount | null, apiKey: string): void {
    rotatedKeyDialog.account = account
    rotatedKeyDialog.apiKey = apiKey
    rotatedKeyDialog.visible = Boolean(apiKey)
  }

  function closeRotatedKeyDialog(): void {
    rotatedKeyDialog.visible = false
    rotatedKeyDialog.apiKey = ''
    rotatedKeyDialog.account = null
  }

  async function rotateKey(row: GptAccount): Promise<string> {
    const busyKey = `rotate:${row.id}`
    busyMap[busyKey] = true
    try {
      const res = await rotateAccountKey(row.id)
      revealKey(row, res.account_api_key)
      await loadDashboard(true)
      return res.account_api_key
    } finally {
      busyMap[busyKey] = false
    }
  }

  return {
    loading,
    overviewLoading,
    stats,
    filters,
    accounts,
    total,
    filtered,
    busyMap,
    rotatedKeyDialog,
    loadDashboard,
    applyFilterChange,
    setPage,
    setPageSize,
    revealKey,
    closeRotatedKeyDialog,
    rotateKey
  }
}

import { getCurrentScope, onScopeDispose, reactive, ref, watch, type Ref } from 'vue'
import type { ApiClient, PageInfo, Query } from './http'
import { bindListUrl, type UrlStateOptions } from './urlState'

export interface UseListOptions {
  /** Initial page size (20). */
  pageSize?: number
  /** Load on creation (true). */
  immediate?: boolean
  /** Called with the error of a failed load (the `error` ref is set either way). */
  onError?: (e: unknown) => void
  /**
   * Synchronize `filters`, `page` and `page_size` bidirectionally with the
   * current route's URL query parameters via `HostContext.router` (UI 4.4).
   * Automatically disabled inside modals / drawers (`OverlaySurface`).
   */
  url?: boolean | UrlStateOptions
}

export interface UseListResult<T> {
  items: Ref<T[]>
  loading: Ref<boolean>
  error: Ref<unknown>
  page: Ref<number>
  pageSize: Ref<number>
  total: Ref<number>
  filters: Record<string, any>
  reload: () => Promise<void>
}

/**
 * Paginated list state for a GET list endpoint.
 *   const list = useList<Event>(host.pluginApi, '/events', { q: '', status: '' })
 *   list.items, list.loading, list.page, list.pageSize, list.total, list.reload()
 * Changing page / pageSize reloads; changing a filter resets to page 1 and
 * reloads (debounced 250 ms). Stale responses are dropped (only the latest
 * load may write the state).
 */
export function useList<T>(
  client: ApiClient,
  path: string | (() => string),
  initialFilters: Record<string, any> = {},
  opts: UseListOptions = {}
): UseListResult<T> {
  const defaultPageSize = opts.pageSize ?? 20
  const items = ref<T[]>([]) as Ref<T[]>
  const loading = ref(false)
  const error = ref<unknown>(null)
  const page = ref(1)
  const pageSize = ref(defaultPageSize)
  const total = ref(0)
  const defaults = { ...initialFilters }
  const filters = reactive({ ...defaults })
  let seq = 0
  let timer: ReturnType<typeof setTimeout> | undefined

  async function reload() {
    const my = ++seq
    loading.value = true
    error.value = null
    try {
      const q: Query = { page: page.value, page_size: pageSize.value }
      for (const [k, v] of Object.entries(filters)) q[k] = v as any
      const res = await client.list<T>(typeof path === 'function' ? path() : path, q)
      if (my !== seq) return
      items.value = res.items
      const p: PageInfo = res.page
      total.value = p.total ?? res.items.length
    } catch (e) {
      if (my !== seq) return
      error.value = e
      opts.onError?.(e)
    } finally {
      if (my === seq) loading.value = false
    }
  }

  const urlOpts = opts.url === true ? {} : opts.url || null
  const urlSync = urlOpts
    ? bindListUrl({
        filters,
        defaults,
        page,
        pageSize,
        defaultPageSize,
        opts: urlOpts,
        onExternalChange: () => {
          clearTimeout(timer)
          void reload()
        }
      })
    : null

  watch([page, pageSize], () => {
    if (urlSync?.isApplyingRoute()) return
    urlSync?.syncNow()
    void reload()
  })
  watch(
    () => ({ ...filters }),
    () => {
      if (urlSync?.isApplyingRoute()) return
      clearTimeout(timer)
      timer = setTimeout(() => {
        if (page.value !== 1) page.value = 1
        else {
          urlSync?.syncNow()
          void reload()
        }
      }, 250)
    },
    { deep: true, flush: 'sync' }
  )

  if (getCurrentScope()) onScopeDispose(() => clearTimeout(timer))
  if (opts.immediate !== false) void reload()

  return { items, loading, error, page, pageSize, total, filters, reload }
}

import { getCurrentScope, onScopeDispose, reactive, ref, watch, type Ref } from 'vue'
import type { ApiClient, Query } from './http'
import { bindListUrl, debouncer, type ListUrlOptions } from './urlState'

export interface UseListOptions<F extends Record<string, any> = Record<string, any>> {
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
   * `debounce` (250 ms) also sets the filter reload delay.
   */
  url?: boolean | ListUrlOptions<F>
}

export interface UseListResult<T, F extends Record<string, any> = Record<string, any>> {
  items: Ref<T[]>
  loading: Ref<boolean>
  error: Ref<unknown>
  page: Ref<number>
  pageSize: Ref<number>
  total: Ref<number>
  filters: F
  reload: () => Promise<void>
}

/**
 * Paginated list state for a GET list endpoint.
 *   const list = useList<Event>(host.pluginApi, '/events', { q: '', status: '' })
 *   list.items, list.loading, list.page, list.pageSize, list.total, list.reload()
 * Changing page / pageSize reloads; changing a filter resets to page 1 and
 * reloads (debounced 250 ms). Stale responses are dropped (only the latest
 * load may write the state). A page past the last one (rows deleted since)
 * gives way to the last page.
 */
export function useList<T, F extends Record<string, any> = Record<string, any>>(
  client: ApiClient,
  path: string | (() => string),
  initialFilters: F = {} as F,
  opts: UseListOptions<F> = {}
): UseListResult<T, F> {
  const defaultPageSize = opts.pageSize ?? 20
  const items = ref<T[]>([]) as Ref<T[]>
  const loading = ref(false)
  const error = ref<unknown>(null)
  const page = ref(1)
  const pageSize = ref(defaultPageSize)
  const total = ref(0)
  const defaults = { ...initialFilters }
  const filters = reactive({ ...defaults }) as F
  const urlOpts = opts.url === true ? {} : opts.url || null
  const delay = urlOpts?.debounce ?? 250
  let seq = 0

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
      total.value = res.page.total ?? res.items.length
      const last = Math.ceil(total.value / pageSize.value)
      if (!res.items.length && last >= 1 && page.value > last) {
        page.value = last
        urlSync?.syncNow('replace')
      }
    } catch (e) {
      if (my !== seq) return
      error.value = e
      opts.onError?.(e)
    } finally {
      if (my === seq) loading.value = false
    }
  }

  const filterReload = debouncer(() => {
    if (page.value !== 1) page.value = 1
    else {
      urlSync?.syncNow('replace')
      void reload()
    }
  })

  const urlSync = urlOpts
    ? bindListUrl({
        filters,
        defaults,
        page,
        pageSize,
        defaultPageSize,
        opts: urlOpts,
        onExternalChange: () => {
          filterReload.cancel()
          void reload()
        }
      })
    : null

  watch([page, pageSize], ([, size], [, oldSize]) => {
    if (urlSync?.isApplyingRoute()) return
    // A page-only move pushes a history entry; a page size change replaces.
    urlSync?.syncNow(size !== oldSize ? 'replace' : undefined)
    void reload()
  })
  // Sync flush so `isApplyingRoute` covers the writes of an applied URL change.
  watch(
    () => ({ ...filters }),
    () => urlSync?.isApplyingRoute() || filterReload.run(delay),
    { deep: true, flush: 'sync' }
  )

  if (getCurrentScope()) onScopeDispose(filterReload.cancel)
  if (opts.immediate !== false) void reload()

  return { items, loading, error, page, pageSize, total, filters, reload }
}

import { computed, type WritableComputedRef } from 'vue'
import { api, useList as useHostList, type UseListOptions, type UseListResult } from '@sub2api/host'
import { notifyError } from '@/utils/errors'

/**
 * Paginated list state for a GET list endpoint (console flavour of
 * `@sub2api/host`'s useList: bound to the console `api` client, failed loads
 * show the error toast).
 *   const list = useList<User>('/users', { q: '', status: '' })
 *   list.items, list.loading, list.page, list.pageSize, list.total, list.reload()
 * Changing a filter resets to page 1 and reloads (debounced for text).
 * A page left without rows while others have some gives way to the last page.
 */
export function useList<T, F extends Record<string, any> = Record<string, any>>(
  path: string | (() => string),
  initialFilters: F = {} as F,
  opts: Omit<UseListOptions<F>, 'onError'> = {}
): UseListResult<T, F> {
  return useHostList<T, F>(api, path, initialFilters, { ...opts, url: opts.url ?? true, onError: notifyError })
}

/**
 * How many list filters are set (not '', null, undefined or false), leaving
 * out the keys in `ignore` — for the Filters button badge on a phone
 * (SPageHeader `filters-active-count`, SFilterBar `active-count`), the ones
 * kept in sight beside the button: the search box `q` by default.
 */
export function activeFilterCount(filters: Record<string, unknown>, ignore: readonly string[] = ['q']): number {
  return Object.entries(filters).filter(([key, value]) => !ignore.includes(key) && value !== '' && value != null && value !== false).length
}

/** A list filter switch: `key=true` while on, unset while off (?mine=true, ?direct=true). */
export function filterFlag(filters: Record<string, unknown>, key: string): WritableComputedRef<boolean> {
  return computed({
    get: () => filters[key] === 'true',
    set: (v: boolean) => {
      filters[key] = v ? 'true' : ''
    }
  })
}

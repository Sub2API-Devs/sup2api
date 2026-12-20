import { getCurrentInstance, getCurrentScope, inject, nextTick, onScopeDispose, reactive, watch, type Ref } from 'vue'
import * as vueRouter from 'vue-router'
import type { LocationQuery, RouteLocationNormalizedLoaded, Router } from 'vue-router'
import { peekHost } from './index'

/**
 * Global Vue injection symbol marking whether the component tree is on the main
 * page surface (true, default) or inside an overlay dialog/drawer/sheet (false,
 * provided by @sub2api/ui's OverlaySurface). Using Symbol.for keeps @sub2api/ui
 * and @sub2api/host decoupled without a package dependency between them.
 */
export const URL_SCOPE_KEY = Symbol.for('sub2api.urlScope')

export interface UrlStateOptions {
  /** Query parameter prefix (default "", e.g. "ledger_" -> ?ledger_kind=topup). */
  prefix?: string
  /** State keys kept in memory only and never read from or written to the URL. */
  omit?: readonly string[]
  /**
   * Additional dynamic state keys synchronized with the URL whose default value
   * when absent from `defaults` is `undefined` (omitted from the state object
   * until set).
   */
  keys?: readonly string[]
  /** Debounce milliseconds before router.replace on state changes (default 250; 0 flushes on microtask). */
  debounce?: number
  /**
   * Optional sanitizer / validator for incoming URL query parameters. Receives
   * the present owned string parameters (with `prefix` stripped) and returns
   * the subset of values to apply over `defaults`.
   */
  parse?: (raw: Record<string, string>) => Partial<Record<string, any>>
  /**
   * Optional canonical defaults when `useList`'s `initialFilters` already merged
   * URL/link presets or dynamic tab overrides (function re-evaluates on write/read).
   */
  defaults?: Record<string, any> | (() => Record<string, any>)
  /** Explicit router instance (defaults to HostContext.router). */
  router?: Router
}

const claimedByRouter = new WeakMap<object, Map<string, Set<string>>>()

function inUrlScope(): boolean {
  return getCurrentInstance() ? inject<boolean>(URL_SCOPE_KEY, true) !== false : true
}

interface RouteAdapter {
  owner: object
  path: () => string
  query: () => LocationQuery
  replace?: (query: Record<string, any>) => unknown
}

function fromRouter(r: Router | null | undefined): RouteAdapter | null {
  if (!r || !r.currentRoute?.value) return null
  return {
    owner: r,
    path: () => r.currentRoute.value.path,
    query: () => r.currentRoute.value.query,
    replace: typeof r.replace === 'function' ? q => r.replace({ query: q }) : undefined
  }
}

function resolveRoute(explicit?: Router): RouteAdapter | null {
  const direct = fromRouter(explicit ?? peekHost()?.router)
  if (direct) return direct
  if (!getCurrentInstance()) return null
  const vr = vueRouter as Partial<typeof vueRouter>
  if ('routerKey' in vr && vr.routerKey) {
    const r = inject<Router | null>(vr.routerKey, null)
    const viaRouter = fromRouter(r)
    if (viaRouter) return viaRouter
    const route = 'routeLocationKey' in vr && vr.routeLocationKey ? inject<RouteLocationNormalizedLoaded | null>(vr.routeLocationKey, null) : null
    if (route && route.query) {
      return {
        owner: r ?? route,
        path: () => route.path ?? '/',
        query: () => route.query,
        replace: typeof r?.replace === 'function' ? q => r.replace({ query: q }) : undefined
      }
    }
    return null
  }
  const r = 'useRouter' in vr && typeof vr.useRouter === 'function' ? vr.useRouter() : undefined
  const viaRouter = fromRouter(r)
  if (viaRouter) return viaRouter
  const route = 'useRoute' in vr && typeof vr.useRoute === 'function' ? vr.useRoute() : undefined
  if (route && route.query) {
    return {
      owner: r ?? route,
      path: () => route.path ?? '/',
      query: () => route.query,
      replace: typeof r?.replace === 'function' ? q => r!.replace({ query: q }) : undefined
    }
  }
  return null
}

/**
 * Claims `queryKeys` on `routePath` for the lifetime of the active Vue effect
 * scope. Returns false when another mounted list on the same route already owns
 * any of those keys, preventing embedded sub-lists or drawers from colliding
 * with the primary page table. Outside an effect scope (plain unit tests),
 * claims are not held across calls.
 */
function claimRouteKeys(owner: object, routePath: string, queryKeys: string[]): boolean {
  const scope = getCurrentScope()
  if (!scope || !queryKeys.length) return true
  let byPath = claimedByRouter.get(owner)
  if (!byPath) {
    byPath = new Map()
    claimedByRouter.set(owner, byPath)
  }
  let active = byPath.get(routePath)
  if (!active) {
    active = new Set()
    byPath.set(routePath, active)
  }
  if (queryKeys.some(k => active!.has(k))) return false
  for (const k of queryKeys) active.add(k)
  onScopeDispose(() => {
    for (const k of queryKeys) active!.delete(k)
    if (!active!.size) byPath!.delete(routePath)
  })
  return true
}

function firstStr(v: unknown): string | undefined {
  const item = Array.isArray(v) ? v[0] : v
  return typeof item === 'string' ? item : undefined
}

function coerceValue(raw: string, def: unknown): unknown {
  if (typeof def === 'number') {
    if (raw.trim() === '') return def
    const n = Number(raw)
    return Number.isFinite(n) ? n : def
  }
  if (typeof def === 'boolean') {
    if (raw === 'true' || raw === '1') return true
    if (raw === 'false' || raw === '0' || raw === '') return false
    return def
  }
  return raw
}

function isDefaultValue(val: unknown, def: unknown): boolean {
  if (val === def) return true
  if (val === undefined || val === null) return def === '' || def === undefined || def === null || def === false
  if (val === '') return def === '' || def === undefined || def === null
  if (val === false && (def === '' || def === undefined || def === null)) return true
  if (def !== '' && def !== null && def !== undefined && typeof def !== 'boolean' && String(val) === String(def)) return true
  return false
}

function readFiltersFromQuery<T extends Record<string, any>>(
  query: LocationQuery,
  base: T,
  keys: string[],
  prefix: string,
  parse?: UrlStateOptions['parse']
): Record<string, any> {
  const next: Record<string, any> = {}
  for (const k of keys) {
    if (k in base) next[k] = base[k]
  }
  if (parse) {
    const raw: Record<string, string> = {}
    for (const k of keys) {
      const s = firstStr(query[prefix + k])
      if (s !== undefined && s !== '') raw[k] = s
    }
    const sanitized = parse(raw)
    for (const k of keys) {
      if (k in sanitized && sanitized[k] !== undefined) next[k] = sanitized[k]
    }
    return next
  }
  for (const k of keys) {
    const s = firstStr(query[prefix + k])
    if (s !== undefined) next[k] = coerceValue(s, base[k])
  }
  return next
}

function applyTrackedState(target: Record<string, any>, next: Record<string, any>, keys: string[]) {
  for (const k of keys) {
    if (k in next) target[k] = next[k]
    else if (k in target) delete target[k]
  }
}

function sameTrackedVal(cur: unknown, next: unknown, hasBase: boolean): boolean {
  if (cur === next) return true
  if (!hasBase && (cur === '' || cur === undefined) && (next === '' || next === undefined)) return true
  return false
}

function parsePositiveInt(raw: string | undefined, fallback: number, max?: number): number {
  if (raw === undefined || !/^\d+$/.test(raw)) return fallback
  const n = Number(raw)
  if (!Number.isSafeInteger(n) || n < 1 || (max !== undefined && n > max)) return fallback
  return n
}

/**
 * Reactive filter / table state bidirectionally synchronized with the current
 * route's URL query parameters via `HostContext.router` (`router.replace`).
 *
 * - Default values (matching `defaults`) are omitted so clean URLs stay clean.
 * - Unrelated query keys on the route (`?tab=`, `?edit=`, etc.) are preserved.
 * - Automatically falls back to pure in-memory `reactive` state inside modals /
 *   drawers (`OverlaySurface`), when another primary table on the same route
 *   already owns the same query keys, or in unit tests without a host router.
 */
export function useUrlState<T extends Record<string, any>>(defaults: T, opts: UrlStateOptions = {}): T {
  const base = { ...defaults }
  const state = reactive({ ...base }) as T
  if (!inUrlScope()) return state
  const route = resolveRoute(opts.router)
  if (!route) return state

  const prefix = opts.prefix ?? ''
  const omit = new Set(opts.omit ?? [])
  const allKeys = [...new Set([...Object.keys(base), ...(opts.keys ?? [])])]
  const keys = allKeys.filter(k => !omit.has(k))
  if (!keys.length) return state

  const routePath = route.path()
  const queryKeys = keys.map(k => prefix + k)
  if (!claimRouteKeys(route.owner, routePath, queryKeys)) return state

  // Synchronous initial hydration before callers trigger their first fetch.
  const initial = readFiltersFromQuery(route.query(), base, keys, prefix, opts.parse)
  applyTrackedState(state as Record<string, any>, initial, keys)

  let timer: ReturnType<typeof setTimeout> | undefined
  let applyingRoute = false
  const delay = opts.debounce ?? 250

  function syncNow() {
    clearTimeout(timer)
    if (!route!.replace || route!.path() !== routePath) return
    const nextQuery: Record<string, any> = { ...route!.query() }
    let changed = false
    for (const k of keys) {
      const qk = prefix + k
      const val = (state as Record<string, any>)[k]
      const want = isDefaultValue(val, base[k]) ? undefined : String(val)
      const cur = firstStr(nextQuery[qk])
      if (want === undefined) {
        if (qk in nextQuery) {
          delete nextQuery[qk]
          changed = true
        }
      } else if (cur !== want) {
        nextQuery[qk] = want
        changed = true
      }
    }
    if (changed) void Promise.resolve(route!.replace(nextQuery)).catch(() => {})
  }

  watch(
    () => keys.map(k => (state as Record<string, any>)[k]),
    () => {
      if (applyingRoute) return
      clearTimeout(timer)
      if (delay <= 0) void nextTick(syncNow)
      else timer = setTimeout(syncNow, delay)
    },
    { flush: 'sync' }
  )

  watch(
    () => [route.path(), route.query()] as const,
    ([path, query]) => {
      if (path !== routePath) return
      const incoming = readFiltersFromQuery(query, base, keys, prefix, opts.parse)
      if (!keys.some(k => !sameTrackedVal((state as Record<string, any>)[k], incoming[k], k in base))) return
      clearTimeout(timer)
      applyingRoute = true
      applyTrackedState(state as Record<string, any>, incoming, keys)
      void nextTick(() => {
        applyingRoute = false
      })
    }
  )

  if (getCurrentScope()) onScopeDispose(() => clearTimeout(timer))
  return state
}

export interface ListUrlBinding {
  syncNow: () => void
  isApplyingRoute: () => boolean
}

/** Internal URL binding shared by `useList` when `opts.url` is enabled. */
export function bindListUrl(args: {
  filters: Record<string, any>
  defaults: Record<string, any>
  page: Ref<number>
  pageSize: Ref<number>
  defaultPageSize: number
  opts: UrlStateOptions
  onExternalChange: () => void
}): ListUrlBinding | null {
  if (!inUrlScope()) return null
  const route = resolveRoute(args.opts.router)
  if (!route) return null

  const getDefaults = () => (typeof args.opts.defaults === 'function' ? args.opts.defaults() : (args.opts.defaults ?? args.defaults))
  const base0 = getDefaults()
  const prefix = args.opts.prefix ?? ''
  const omit = new Set(args.opts.omit ?? [])
  const allKeys = [...new Set([...Object.keys(base0), ...(args.opts.keys ?? [])])]
  const filterKeys = allKeys.filter(k => !omit.has(k) && k !== 'page' && k !== 'page_size')
  const trackPage = !omit.has('page')
  const trackPageSize = !omit.has('page_size')
  const pageKey = prefix + 'page'
  const sizeKey = prefix + 'page_size'

  const ownedQueryKeys = [
    ...filterKeys.map(k => prefix + k),
    ...(trackPage ? [pageKey] : []),
    ...(trackPageSize ? [sizeKey] : [])
  ]
  const routePath = route.path()
  if (!claimRouteKeys(route.owner, routePath, ownedQueryKeys)) return null

  const q0 = route.query()
  const initialFilters = readFiltersFromQuery(q0, base0, filterKeys, prefix, args.opts.parse)
  applyTrackedState(args.filters, initialFilters, filterKeys)
  if (trackPage) args.page.value = parsePositiveInt(firstStr(q0[pageKey]), 1)
  if (trackPageSize) args.pageSize.value = parsePositiveInt(firstStr(q0[sizeKey]), args.defaultPageSize, 500)

  let applyingRoute = false

  function syncNow() {
    if (!route!.replace || route!.path() !== routePath) return
    const curDefaults = getDefaults()
    const nextQuery: Record<string, any> = { ...route!.query() }
    let changed = false

    const setParam = (qk: string, want: string | undefined) => {
      const cur = firstStr(nextQuery[qk])
      if (want === undefined) {
        if (qk in nextQuery) {
          delete nextQuery[qk]
          changed = true
        }
      } else if (cur !== want) {
        nextQuery[qk] = want
        changed = true
      }
    }

    for (const k of filterKeys) {
      const val = args.filters[k]
      setParam(prefix + k, isDefaultValue(val, curDefaults[k]) ? undefined : String(val))
    }
    if (trackPage) setParam(pageKey, args.page.value > 1 ? String(args.page.value) : undefined)
    if (trackPageSize) setParam(sizeKey, args.pageSize.value !== args.defaultPageSize ? String(args.pageSize.value) : undefined)

    if (changed) void Promise.resolve(route!.replace(nextQuery)).catch(() => {})
  }

  watch(
    () => [route.path(), route.query()] as const,
    ([path, query]) => {
      if (path !== routePath) return
      const curDefaults = getDefaults()
      const nextFilters = readFiltersFromQuery(query, curDefaults, filterKeys, prefix, args.opts.parse)
      const nextPage = trackPage ? parsePositiveInt(firstStr(query[pageKey]), 1) : args.page.value
      const nextSize = trackPageSize ? parsePositiveInt(firstStr(query[sizeKey]), args.defaultPageSize, 500) : args.pageSize.value
      const filtersDiff = filterKeys.some(k => !sameTrackedVal(args.filters[k], nextFilters[k], k in curDefaults))
      const pageDiff = args.page.value !== nextPage || args.pageSize.value !== nextSize
      if (!filtersDiff && !pageDiff) return

      applyingRoute = true
      applyTrackedState(args.filters, nextFilters, filterKeys)
      args.page.value = nextPage
      args.pageSize.value = nextSize
      args.onExternalChange()
      void nextTick(() => {
        applyingRoute = false
      })
    }
  )

  return {
    syncNow,
    isApplyingRoute: () => applyingRoute
  }
}

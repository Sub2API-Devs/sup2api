import { getCurrentInstance, getCurrentScope, inject, nextTick, onScopeDispose, reactive, watch, type Ref } from 'vue'
import * as vueRouter from 'vue-router'
import type { LocationQuery, RouteLocationNormalizedLoaded, Router } from 'vue-router'
import { peekHost } from './context'

/**
 * Vue injection key marking whether the component tree is on the main page
 * surface (true, default) or inside an overlay dialog / drawer / sheet (false,
 * provided by @sub2api/ui's OverlaySurface). Lists there stay in memory.
 */
export const URL_SCOPE_KEY = Symbol.for('sub2api.urlScope')

/** Largest `page_size` read from the URL; the server pagination caps at the same value. */
export const MAX_PAGE_SIZE = 200

export type NavMode = 'push' | 'replace'

export interface UrlStateOptions<T extends Record<string, any> = Record<string, any>> {
  /** Query parameter prefix (default "", e.g. "ledger_" -> ?ledger_kind=topup). */
  prefix?: string
  /** State keys kept in memory only and never read from or written to the URL. */
  omit?: readonly (keyof T & string)[]
  /** Additional dynamic keys synchronized with the URL (absent from the state until set). */
  keys?: readonly string[]
  /** Debounce milliseconds before writing state changes to the URL (default 250; <= 0 flushes on a microtask). */
  debounce?: number
  /**
   * Validator of incoming URL parameters. Receives the present owned strings
   * (prefix stripped, '' kept) and returns overrides: a returned value wins, a
   * returned `undefined` rejects the key (the default stays), and keys it does
   * not return go through the built-in coercion (numbers, booleans, `page`,
   * `page_size`).
   */
  parse?: (raw: Record<string, string>) => Partial<T> & Record<string, unknown>
  /** Explicit router instance (defaults to HostContext.router). */
  router?: Router
  /** Called once after a URL change made elsewhere (Back / Forward, a link) was applied to the state. */
  onExternalChange?: () => void
}

export interface ListUrlOptions<F extends Record<string, any> = Record<string, any>> extends Omit<UrlStateOptions<F>, 'onExternalChange'> {
  /**
   * Canonical defaults (omitted from the URL) when `useList`'s `initialFilters`
   * already carry link presets or tab overrides; a function is re-evaluated on
   * every read and write.
   */
  defaults?: Partial<F> | (() => Record<string, any>)
}

/** Decimal integer within [min (1), max], else undefined. */
export function urlInt(raw: string | undefined, opts: { min?: number; max?: number } = {}): number | undefined {
  if (raw === undefined || !/^-?\d+$/.test(raw)) return undefined
  const n = Number(raw)
  if (!Number.isSafeInteger(n) || n < (opts.min ?? 1) || (opts.max !== undefined && n > opts.max)) return undefined
  return n
}

/** A positive integer id kept as a string: canonical digits, '' as is, else undefined. */
export function urlId(raw: string | undefined): string | undefined {
  if (raw === '') return ''
  const n = urlInt(raw)
  return n === undefined ? undefined : String(n)
}

/** `raw` when it is one of `allowed`, else `fallback`. */
export function urlEnum<const V extends string>(raw: string | undefined, allowed: readonly V[], fallback?: V): V | undefined {
  return raw !== undefined && (allowed as readonly string[]).includes(raw) ? (raw as V) : fallback
}

// ---------------------------------------------------------------------------
// Value coding

const PAGE_LIMITS = new Map<string, { max?: number }>([
  ['page', {}],
  ['page_size', { max: MAX_PAGE_SIZE }]
])

function firstStr(v: unknown): string | undefined {
  const item = Array.isArray(v) ? v[0] : v
  return typeof item === 'string' ? item : undefined
}

function coerceKey(key: string, raw: string | undefined, def: unknown): unknown {
  if (raw === undefined) return def
  if (typeof def === 'number') {
    const limits = PAGE_LIMITS.get(key)
    if (limits) return urlInt(raw, limits) ?? def
    const n = raw.trim() === '' ? NaN : Number(raw)
    return Number.isFinite(n) ? n : def
  }
  if (typeof def === 'boolean') {
    if (raw === 'true' || raw === '1') return true
    if (raw === 'false' || raw === '0' || raw === '') return false
    return def
  }
  return raw
}

/** Canonical form of a state value: nullish, '' and false all mean "unset". */
const canon = (v: unknown): string => (v == null || v === false ? '' : String(v))
const sameVal = (a: unknown, b: unknown) => canon(a) === canon(b)

/** URL string of `val`, or undefined when it equals the default (kept out of the URL). */
function encodeValue(val: unknown, def: unknown): string | undefined {
  if (sameVal(val, def)) return undefined
  return val == null ? '' : String(val)
}

function encodeState(state: Record<string, any>, defaults: Record<string, any>, keys: readonly string[]) {
  const out: Record<string, string | undefined> = {}
  for (const k of keys) out[k] = encodeValue(state[k], defaults[k])
  return out
}

function decodeState(
  raw: Record<string, string>,
  base: Record<string, any>,
  keys: readonly string[],
  parse?: (raw: Record<string, string>) => Record<string, unknown>
): Record<string, any> {
  const parsed = parse?.(raw) ?? {}
  const next: Record<string, any> = {}
  for (const k of keys) {
    if (Object.prototype.hasOwnProperty.call(parsed, k)) {
      if (parsed[k] !== undefined) next[k] = parsed[k]
      else if (k in base) next[k] = base[k]
    } else if (k in raw || k in base) {
      next[k] = coerceKey(k, raw[k], base[k])
    }
  }
  return next
}

/** Assigns the keys of `next` that differ from `target` (missing ones are deleted); true when any changed. */
function assignChanged(target: Record<string, any>, next: Record<string, any>, keys: readonly string[]): boolean {
  let changed = false
  for (const k of keys) {
    if (k in next ? sameVal(target[k], next[k]) : !(k in target)) continue
    changed = true
    if (k in next) target[k] = next[k]
    else delete target[k]
  }
  return changed
}

/** Debounced call: `run(delay)` restarts the wait (<= 0 runs on the next microtask); repeated runs coalesce. */
export function debouncer(fn: () => void) {
  let timer: ReturnType<typeof setTimeout> | undefined
  let token = 0
  const cancel = () => {
    clearTimeout(timer)
    token++
  }
  const run = (delay: number) => {
    cancel()
    if (delay > 0) timer = setTimeout(fn, delay)
    else {
      const mine = token
      void Promise.resolve().then(() => mine === token && fn())
    }
  }
  return { run, cancel }
}

// ---------------------------------------------------------------------------
// Router access

interface RouteAdapter {
  owner: object
  path: () => string
  query: () => LocationQuery
  push?: (query: Record<string, any>) => unknown
  replace?: (query: Record<string, any>) => unknown
}

function navigators(r: Partial<Router> | null | undefined): Pick<RouteAdapter, 'push' | 'replace'> {
  const replace = typeof r?.replace === 'function' ? (query: Record<string, any>) => r.replace!({ query }) : undefined
  return { push: typeof r?.push === 'function' ? query => r.push!({ query }) : replace, replace }
}

function fromRouter(r: Router | null | undefined): RouteAdapter | null {
  if (!r?.currentRoute?.value) return null
  return { owner: r, path: () => r.currentRoute.value.path, query: () => r.currentRoute.value.query, ...navigators(r) }
}

/** A vue-router export, or undefined when a spec mocks vue-router without it. */
function routerExport<K extends keyof typeof vueRouter>(key: K): (typeof vueRouter)[K] | undefined {
  return key in vueRouter ? vueRouter[key] : undefined
}

function resolveRoute(explicit?: Router): RouteAdapter | null {
  const direct = fromRouter(explicit ?? peekHost()?.router)
  if (direct || !getCurrentInstance()) return direct
  const rKey = routerExport('routerKey')
  const lKey = routerExport('routeLocationKey')
  const r = rKey ? inject<Router | null>(rKey, null) : routerExport('useRouter')?.()
  const viaRouter = fromRouter(r)
  if (viaRouter) return viaRouter
  const route = lKey ? inject<RouteLocationNormalizedLoaded | null>(lKey, null) : routerExport('useRoute')?.()
  return route?.query ? { owner: r ?? route, path: () => route.path ?? '/', query: () => route.query, ...navigators(r) } : null
}

function inUrlScope(): boolean {
  return getCurrentInstance() ? inject<boolean>(URL_SCOPE_KEY, true) !== false : true
}

function isDev(): boolean {
  const env = (import.meta as { env?: { DEV?: boolean } }).env
  if (typeof env?.DEV === 'boolean') return env.DEV
  return (globalThis as { process?: { env?: Record<string, string | undefined> } }).process?.env?.NODE_ENV !== 'production'
}

const claimedByRouter = new WeakMap<object, Map<string, Set<string>>>()

/**
 * Claims `queryKeys` on `routePath` for the lifetime of the active effect
 * scope. Returns false when another mounted list on the same route already
 * owns any of them (the newcomer then stays in memory). Outside an effect
 * scope (plain unit tests), claims are not held.
 */
function claimRouteKeys(owner: object, routePath: string, queryKeys: readonly string[]): boolean {
  if (!getCurrentScope()) return true
  let byPath = claimedByRouter.get(owner)
  if (!byPath) claimedByRouter.set(owner, (byPath = new Map()))
  let active = byPath.get(routePath)
  if (!active) byPath.set(routePath, (active = new Set()))
  const taken = queryKeys.filter(k => active.has(k))
  if (taken.length) {
    if (isDev()) console.warn(`[@sub2api/host] URL query keys ${taken.join(', ')} on ${routePath} are already synchronized by another list; this one stays in memory (use a prefix).`)
    return false
  }
  for (const k of queryKeys) active.add(k)
  onScopeDispose(() => {
    for (const k of queryKeys) active.delete(k)
    if (!active.size) byPath.delete(routePath)
  })
  return true
}

// ---------------------------------------------------------------------------
// Per-router navigation state: one merged navigation per microtask, writes
// stacked on the navigation still in flight, no writes while leaving the route.

interface Target {
  path: string
  query: LocationQuery
  /** The route location seen by beforeEach, matched again in afterEach. */
  nav?: unknown
}

interface Batch {
  route: RouteAdapter
  patch: Record<string, string | undefined>
  mode: NavMode
}

interface RouterSyncState {
  /** The navigation in flight (ours, or any seen by beforeEach). */
  inflight: Target | null
  queue: Map<string, Batch>
  scheduled: boolean
  leaveListeners: Set<(path: string) => void>
  stopGuards?: () => void
}

const syncByRouter = new WeakMap<object, RouterSyncState>()

function routerState(owner: object): RouterSyncState {
  let st = syncByRouter.get(owner)
  if (!st) syncByRouter.set(owner, (st = { inflight: null, queue: new Map(), scheduled: false, leaveListeners: new Set() }))
  return st
}

const isLeaving = (st: RouterSyncState, routePath: string) => !!st.inflight && st.inflight.path !== routePath

/** Tracks navigations of a real router (beforeEach / afterEach / onError) while any sync instance lives. */
function trackNavigation(st: RouterSyncState, owner: object, onLeave: (path: string) => void) {
  const r = owner as Partial<Router>
  if (typeof r.beforeEach !== 'function' || typeof r.afterEach !== 'function' || !getCurrentScope()) return
  st.leaveListeners.add(onLeave)
  if (!st.stopGuards) {
    const offs = [
      r.beforeEach(to => {
        st.inflight = { path: to.path, query: to.query, nav: to }
        for (const l of st.leaveListeners) l(to.path)
      }),
      r.afterEach(to => {
        if (st.inflight?.nav === to) st.inflight = null
      }),
      r.onError?.(() => {
        st.inflight = null
      })
    ]
    st.stopGuards = () => offs.forEach(off => off?.())
  }
  onScopeDispose(() => {
    st.leaveListeners.delete(onLeave)
    if (st.leaveListeners.size) return
    st.stopGuards?.()
    st.stopGuards = undefined
  })
}

function patchQuery(base: LocationQuery, patch: Record<string, string | undefined>): Record<string, any> | null {
  const next: Record<string, any> = { ...base }
  let changed = false
  for (const [qk, want] of Object.entries(patch)) {
    if (want === undefined ? !(qk in next) : firstStr(next[qk]) === want) continue
    changed = true
    if (want === undefined) delete next[qk]
    else next[qk] = want
  }
  return changed ? next : null
}

function flushQueue(st: RouterSyncState) {
  st.scheduled = false
  const batches = [...st.queue]
  st.queue.clear()
  for (const [path, { route, patch, mode }] of batches) {
    const base = st.inflight ?? { path: route.path(), query: route.query() }
    if (base.path !== path) continue
    const query = patchQuery(base.query, patch)
    if (!query) continue
    const mine: Target = { path, query }
    st.inflight = mine
    const nav = mode === 'push' ? route.push?.(query) : route.replace?.(query)
    void Promise.resolve(nav)
      .catch(() => {})
      .finally(() => {
        if (st.inflight === mine) st.inflight = null
      })
  }
}

function submit(st: RouterSyncState, route: RouteAdapter, path: string, patch: Record<string, string | undefined>, mode: NavMode) {
  const batch = st.queue.get(path)
  if (batch) {
    Object.assign(batch.patch, patch)
    if (mode === 'replace') batch.mode = 'replace'
    batch.route = route
  } else st.queue.set(path, { route, patch: { ...patch }, mode })
  if (st.scheduled) return
  st.scheduled = true
  void Promise.resolve().then(() => flushQueue(st))
}

// ---------------------------------------------------------------------------
// The sync kernel

interface QuerySyncSpec {
  router?: Router
  prefix: string
  /** State keys (unprefixed) owned in the URL. */
  keys: readonly string[]
  /** Current state as URL strings by state key (undefined = absent). */
  encode: () => Record<string, string | undefined>
  /** Writes present URL strings (by state key) into the state; true when it changed. */
  apply: (raw: Record<string, string>) => boolean
  /** Runs after an external URL change was applied and the applying window closed. */
  onExternal?: () => void
}

export interface QuerySync {
  /** Writes the state to the URL after `delay` (debounced). */
  schedule: (delay: number) => void
  /** Writes the state now; `mode` defaults to push for a page-only change, replace otherwise. */
  syncNow: (mode?: NavMode) => void
  /** True while a URL change made elsewhere is being applied to the state. */
  isApplying: () => boolean
}

/**
 * The single URL <-> state primitive behind `useUrlState` and `useList`.
 * Hydrates the state synchronously, then:
 * - reacts only when its own query keys change in the URL (a snapshot of what
 *   it last read or wrote), so other code navigating on the same route never
 *   rolls back the state or drops a pending write;
 * - submits patches of its own keys to a per-router queue merged into one
 *   navigation per microtask and stacked on the navigation still in flight;
 * - never navigates while the router is leaving the route;
 * - re-writes the URL after applying an external change when a watcher
 *   derived another value meanwhile.
 * Returns null when the URL is out of reach (overlay, no router, key clash).
 */
export function createQuerySync(spec: QuerySyncSpec): QuerySync | null {
  if (!spec.keys.length || !inUrlScope()) return null
  const route = resolveRoute(spec.router)
  if (!route) return null
  const routePath = route.path()
  const qk = (k: string) => spec.prefix + k
  const queryKeys = spec.keys.map(qk)
  if (!claimRouteKeys(route.owner, routePath, queryKeys)) return null

  const st = routerState(route.owner)
  const pageKey = qk('page')
  const read = (query: LocationQuery) => Object.fromEntries(queryKeys.map(k => [k, firstStr(query[k])]))
  const rawOf = (owned: Record<string, string | undefined>) => {
    const raw: Record<string, string> = {}
    for (const k of spec.keys) {
      const s = owned[qk(k)]
      if (s !== undefined) raw[k] = s
    }
    return raw
  }
  const wanted = () => {
    const enc = spec.encode()
    return Object.fromEntries(spec.keys.map(k => [qk(k), enc[k]]))
  }

  let snap = read(route.query())
  spec.apply(rawOf(snap))
  let applying = false
  const syncNow = (mode?: NavMode) => {
    pending.cancel()
    if (!route.replace || route.path() !== routePath || isLeaving(st, routePath)) return
    const want = wanted()
    const changed = queryKeys.filter(k => want[k] !== snap[k])
    if (!changed.length) return
    snap = want
    submit(st, route, routePath, want, mode ?? (changed.every(k => k === pageKey) ? 'push' : 'replace'))
  }
  const pending = debouncer(() => syncNow())

  watch(
    () => [route.path(), route.query()] as const,
    ([path, query]) => {
      if (path !== routePath) return
      const owned = read(query)
      if (queryKeys.every(k => owned[k] === snap[k])) return
      snap = owned
      pending.cancel()
      applying = true
      const changed = spec.apply(rawOf(owned))
      void nextTick(() => {
        applying = false
        syncNow('replace')
        if (changed) spec.onExternal?.()
      })
    }
  )

  trackNavigation(st, route.owner, path => path !== routePath && pending.cancel())
  if (getCurrentScope()) onScopeDispose(() => pending.cancel())
  return { schedule: pending.run, syncNow, isApplying: () => applying }
}

// ---------------------------------------------------------------------------
// Public wrappers

/**
 * Reactive filter / table state bidirectionally synchronized with the current
 * route's URL query parameters via `HostContext.router`.
 *
 * - Default values are omitted so clean URLs stay clean; unrelated query keys
 *   (`?tab=`, `?edit=`) are preserved.
 * - A change of `page` alone pushes a history entry; every other change replaces.
 * - Falls back to plain in-memory state inside modals / drawers
 *   (`OverlaySurface`), when another list on the same route already owns the
 *   same query keys, or without a router.
 */
export function useUrlState<T extends Record<string, any>>(defaults: T, opts: UrlStateOptions<T> = {}): T {
  const base: Record<string, any> = { ...defaults }
  const state = reactive({ ...base }) as Record<string, any>
  const omit = new Set<string>(opts.omit ?? [])
  const keys = [...new Set([...Object.keys(base), ...(opts.keys ?? [])])].filter(k => !omit.has(k))
  const sync = createQuerySync({
    router: opts.router,
    prefix: opts.prefix ?? '',
    keys,
    encode: () => encodeState(state, base, keys),
    apply: raw => assignChanged(state, decodeState(raw, base, keys, opts.parse), keys),
    onExternal: opts.onExternalChange
  })
  if (sync) {
    const delay = opts.debounce ?? 250
    watch(
      () => keys.map(k => state[k]),
      () => sync.isApplying() || sync.schedule(delay),
      { flush: 'sync' }
    )
  }
  return state as T
}

export interface ListUrlBinding {
  syncNow: (mode?: NavMode) => void
  isApplyingRoute: () => boolean
}

const PAGE_KEYS = ['page', 'page_size'] as const

/** Internal URL binding of `useList` when `opts.url` is enabled. */
export function bindListUrl(args: {
  filters: Record<string, any>
  defaults: Record<string, any>
  page: Ref<number>
  pageSize: Ref<number>
  defaultPageSize: number
  opts: ListUrlOptions<any>
  onExternalChange: () => void
}): ListUrlBinding | null {
  const { filters, page, pageSize, opts } = args
  const getDefaults = (): Record<string, any> => (typeof opts.defaults === 'function' ? opts.defaults() : (opts.defaults ?? args.defaults))
  const omit = new Set<string>(opts.omit ?? [])
  const filterKeys = [...new Set([...Object.keys(getDefaults()), ...(opts.keys ?? [])])].filter(
    k => !omit.has(k) && !(PAGE_KEYS as readonly string[]).includes(k)
  )
  const pageKeys = PAGE_KEYS.filter(k => !omit.has(k))
  const pageDefaults = () => ({ page: 1, page_size: args.defaultPageSize })

  const sync = createQuerySync({
    router: opts.router,
    prefix: opts.prefix ?? '',
    keys: [...filterKeys, ...pageKeys],
    encode: () => ({
      ...encodeState(filters, getDefaults(), filterKeys),
      ...encodeState({ page: page.value, page_size: pageSize.value }, pageDefaults(), pageKeys)
    }),
    apply: raw => {
      const changed = assignChanged(filters, decodeState(raw, getDefaults(), filterKeys, opts.parse), filterKeys)
      const paging = { page, page_size: pageSize }
      let moved = false
      for (const k of pageKeys) {
        const v = coerceKey(k, raw[k], pageDefaults()[k]) as number
        moved ||= paging[k].value !== v
        paging[k].value = v
      }
      return changed || moved
    },
    onExternal: args.onExternalChange
  })
  return sync && { syncNow: sync.syncNow, isApplyingRoute: sync.isApplying }
}

// ---------------------------------------------------------------------------
// Draft filters

export interface DraftFiltersOptions<F extends Record<string, any>, D extends Record<string, any> = F> {
  /** Draft of the applied filters (default: a shallow copy). */
  toDraft?: (applied: F) => D
  /** Filters applied from the draft (default: a shallow copy). */
  fromDraft?: (draft: D) => Partial<F>
  /** Called after the draft was re-pulled from the applied filters. */
  onSync?: (draft: D, applied: F) => void
  /** Draft that `reset()` starts from (default: the draft at creation). */
  initial?: D | (() => D)
}

export interface DraftFilters<D extends Record<string, any>> {
  draft: D
  /** Projects `draft` into `applied`; returns `true` when at least one key in `applied` changed. */
  apply: () => boolean
  /** Resets `draft` (to initial draft snapshot merged with `overrides`) and applies immediately; returns `true` when `applied` changed. */
  reset: (overrides?: Partial<D>) => boolean
  /** Re-pulls `draft` from `applied`. */
  sync: () => void
}

/**
 * A filter form edited as a draft and applied on demand (search box + Search
 * button) over the applied filters (`list.filters`): URL hydration and
 * Back / Forward changes of `applied` flow back into the draft.
 */
export function useDraftFilters<F extends Record<string, any>, D extends Record<string, any> = F>(
  applied: F,
  opts: DraftFiltersOptions<F, D> = {}
): DraftFilters<D> {
  const toDraft = opts.toDraft ?? ((a: F) => ({ ...a }) as unknown as D)
  const fromDraft = opts.fromDraft ?? ((d: D) => ({ ...d }) as unknown as Partial<F>)
  const start = toDraft(applied)
  const initial = (): D => (typeof opts.initial === 'function' ? (opts.initial as () => D)() : { ...(opts.initial ?? start) })
  const draft = reactive({ ...start }) as D

  function sync() {
    Object.assign(draft, toDraft(applied))
    opts.onSync?.(draft, applied)
  }
  function apply(): boolean {
    let changed = false
    for (const [k, v] of Object.entries(fromDraft(draft))) {
      if (applied[k] === v) continue
      ;(applied as Record<string, any>)[k] = v
      changed = true
    }
    return changed
  }
  function reset(overrides: Partial<D> = {}): boolean {
    Object.assign(draft, initial(), overrides)
    return apply()
  }

  watch(() => ({ ...applied }), sync)
  return { draft, apply, reset, sync }
}

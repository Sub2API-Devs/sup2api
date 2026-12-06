// Scope of each protocol of an account, as the protocol card shows it: a
// protocol is closed, open for chosen models, or open for every model. It is
// a view of the three saved fields, which keep their form: `protocols` (own
// protocols open; null = all), `extra_protocols` (conversions for every
// model) and `model_protocols`. "Every model" means what a model without a
// rule gets holds the protocol and no rule of a listed model leaves it out.
// The "other models" entry (REST) is only written when an own protocol is
// for chosen models: the account must open it and the other models must not
// get it.
import { defaultProtocols, holds, REST, sameProtocols, type ModelRules, type ProtocolColumn, type ProtocolColumns } from './protocolBinding'

export type Scope = 'off' | 'some' | 'all'

/** The saved fields as the editor holds them. */
export interface ScopeState {
  protocols: string[] | null
  extra: string[]
  rules: ModelRules
}

const own = (c: ProtocolColumn) => c.via === 'native'
const without = (ids: readonly string[], c: ProtocolColumn) => ids.filter(id => id !== c.key)
const withCol = (ids: readonly string[], c: ProtocolColumn) => [...without(ids, c), c.key]
const NONE: ReadonlySet<string> = new Set()
const mapRules = (rules: ModelRules, f: (ids: string[]) => string[]): ModelRules => Object.fromEntries(Object.entries(rules).map(([m, ids]) => [m, f(ids)]))

/** What a model without a rule is served on: the REST rule, else the open own protocols and the extra ones. */
const baseProtocols = (cols: ProtocolColumns, s: ScopeState): string[] => s.rules[REST] ?? defaultProtocols(cols, s.protocols, s.extra)

/** The models the card names: the account's, then those that only have a rule. */
export const listedModels = (models: readonly string[], s: ScopeState) => [...new Set([...models, ...Object.keys(s.rules).filter(m => m !== REST)])]

/** The listed models served on the column. */
export function modelsServed(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, listed: readonly string[]): string[] {
  const base = baseProtocols(cols, s)
  return listed.filter(m => holds(s.rules[m] ?? base, c))
}

/** The scope of a protocol; `opened` keeps protocols set to "chosen models" that no model uses yet. */
export function scopeOf(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, listed: readonly string[], opened: ReadonlySet<string> = NONE): Scope {
  if (own(c) && !holds(s.protocols, c)) return 'off'
  const served = modelsServed(cols, s, c, listed)
  if (holds(baseProtocols(cols, s), c) && served.length === listed.length) return 'all'
  return own(c) || opened.has(c.key) || served.length ? 'some' : 'off'
}

/** Every model, as the flow writes it (flowJSON). */
export const ALL = '*'
/** The models a protocol serves in the flow: every one, or those listed. */
export type FlowModels = typeof ALL | string[]

/** What a column serves in the flow: every model, the listed ones it serves, or nothing (undefined). */
export function flowModels(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, listed: readonly string[], opened: ReadonlySet<string> = NONE): FlowModels | undefined {
  const scope = scopeOf(cols, s, c, listed, opened)
  if (scope === 'off') return undefined
  return scope === 'all' ? ALL : modelsServed(cols, s, c, listed)
}

/** Whether two columns serve the same models in the flow; undefined is closed. */
export const sameModels = (a: FlowModels | undefined, b: FlowModels | undefined) =>
  a === undefined || b === undefined || a === ALL || b === ALL ? a === b : a.length === b.length && a.every(x => b.includes(x))

/**
 * What an entry serves once its exit serves `next`
 * (DESIGN-2026-12-05-PROTOCOL-FLOW §3.7): the exit's models when it follows
 * the exit, else those of its own the exit still serves; none left closes it
 * (undefined).
 */
export function entryAfterExit(entry: FlowModels, follows: boolean, next: FlowModels): FlowModels | undefined {
  if (follows) return next
  const kept = entry === ALL ? next : next === ALL ? entry : entry.filter(m => next.includes(m))
  return kept.length ? kept : undefined
}

/** `protocols` with an own column opened or closed; all own ones open is saved as null. */
function ownWith(cols: ProtocolColumns, protocols: string[] | null, c: ProtocolColumn, open: boolean): string[] | null {
  const ids = protocols ?? cols.own.map(x => x.key)
  const next = open ? withCol(ids, c) : without(ids, c)
  return cols.own.every(x => holds(next, x)) ? null : next
}

/** The rules with REST set from the protocols open for every model, or dropped when it says no more than the default. */
function withRest(cols: ProtocolColumns, s: ScopeState, base: string[]): ScopeState {
  const rules: ModelRules = Object.fromEntries(Object.entries(s.rules).filter(([m]) => m !== REST))
  if (!sameProtocols(base, defaultProtocols(cols, s.protocols, s.extra))) rules[REST] = base
  return { ...s, rules }
}

/** Rules equal to what a model without one gets are dropped: they say nothing. */
function pruned(cols: ProtocolColumns, s: ScopeState): ScopeState {
  const base = baseProtocols(cols, s)
  return { ...s, rules: Object.fromEntries(Object.entries(s.rules).filter(([m, ids]) => m === REST || !sameProtocols(ids, base))) }
}

/** The model rules for a scope: every model gets an open-for-all protocol; closing takes it out of all, and a rule left empty goes. */
function scopedRules(rules: ModelRules, c: ProtocolColumn, scope: Scope): ModelRules {
  if (scope === 'all') return mapRules(rules, ids => withCol(ids, c))
  if (scope === 'some') return rules
  return Object.fromEntries(Object.entries(mapRules(rules, ids => without(ids, c))).filter(([, ids]) => ids.length))
}

/** The saved fields with a protocol set to a scope; models keep what they had until they are chosen. */
export function withScope(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, scope: Scope): ScopeState {
  const base = baseProtocols(cols, s)
  const protocols = own(c) ? ownWith(cols, s.protocols, c, scope !== 'off') : s.protocols
  const extra = own(c) || scope !== 'all' ? without(s.extra, c) : withCol(s.extra, c)
  const next = { protocols, extra, rules: scopedRules(s.rules, c, scope) }
  return pruned(cols, withRest(cols, next, scope === 'all' ? withCol(base, c) : without(base, c)))
}

/**
 * The rules with a model served on the column or not; a model without a
 * rule starts from what the other models get, and a rule back at that is
 * dropped.
 */
export function withCell(cols: ProtocolColumns, s: ScopeState, model: string, c: ProtocolColumn, on: boolean): ScopeState {
  const ids = s.rules[model] ?? baseProtocols(cols, s)
  return pruned(cols, { ...s, rules: { ...s.rules, [model]: on ? withCol(ids, c) : without(ids, c) } })
}

/** The rules with exactly these of the listed models served on the column: those served so far and not chosen lose it, the others chosen get it. */
export function withServedModels(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, models: readonly string[], listed: readonly string[]): ScopeState {
  const has = modelsServed(cols, s, c, [...new Set([...listed, ...models])])
  const off = has.filter(m => !models.includes(m)).reduce((next, m) => withCell(cols, next, m, c, false), s)
  return models.filter(m => !has.includes(m)).reduce((next, m) => withCell(cols, next, m, c, true), off)
}

/**
 * The only open exit (own protocol) when it serves chosen models only: the
 * models not chosen are left no protocol at all, so it is not allowed
 * (DESIGN-2026-12-05-PROTOCOL-FLOW §3.4).
 */
export function limitedOnlyExit(cols: ProtocolColumns, s: ScopeState, listed: readonly string[]): ProtocolColumn | undefined {
  const open = cols.own.filter(c => scopeOf(cols, s, c, listed) !== 'off')
  return open.length === 1 && scopeOf(cols, s, open[0], listed) === 'some' ? open[0] : undefined
}

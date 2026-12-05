// Scope of each protocol of an account (prototype of the merged protocol
// card): a protocol is closed, open for chosen models, or open for every
// model. It is a view of the three saved fields, which keep their form:
// `protocols` (own protocols open; null = all), `extra_protocols`
// (conversions for every model) and `model_protocols`. The "other models"
// entry (REST) is no row of its own any more: the protocols open for every
// model are what a model without a rule gets, and REST is only written when
// an own protocol is open for chosen models (the account must open it, and
// the other models must not get it).
import { columnState, defaultProtocols, REST, sameProtocols, toggleCell, toggleColumn, type ModelRules, type ProtocolColumn, type ProtocolColumns } from './protocolBinding'

export type Scope = 'off' | 'some' | 'all'

/** The saved fields as the editor holds them. */
export interface ScopeState {
  protocols: string[] | null
  extra: string[]
  rules: ModelRules
}

const own = (c: ProtocolColumn) => c.via === 'native'
const holds = (ids: readonly string[] | null, c: ProtocolColumn) => columnState(ids, c) !== 'off'
const without = (ids: readonly string[], c: ProtocolColumn) => ids.filter(id => !c.ids.includes(id))
const withCol = (ids: readonly string[], c: ProtocolColumn) => toggleColumn(without(ids, c), c)

/** What a model without a rule is served on: the REST rule, else the open own protocols and the extra ones. */
export const baseProtocols = (cols: ProtocolColumns, s: ScopeState): string[] => s.rules[REST] ?? defaultProtocols(cols, s.protocols, s.extra)

/** The scope of a protocol; `opened` keeps conversions set to "chosen models" that no model uses yet. */
export function scopeOf(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, opened: ReadonlySet<string>): Scope {
  if (own(c) && !holds(s.protocols, c)) return 'off'
  if (holds(baseProtocols(cols, s), c)) return 'all'
  if (own(c) || opened.has(c.key)) return 'some'
  return Object.entries(s.rules).some(([m, ids]) => m !== REST && holds(ids, c)) ? 'some' : 'off'
}


/** `protocols` with an own column opened or closed; all own ones open is saved as null. */
function ownWith(cols: ProtocolColumns, protocols: string[] | null, c: ProtocolColumn, open: boolean): string[] | null {
  const ids = protocols ?? cols.own.flatMap(x => x.ids)
  const next = open ? withCol(ids, c) : without(ids, c)
  return cols.own.every(x => columnState(next, x) === 'on') ? null : next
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

/** The saved fields with a protocol set to a scope. */
export function withScope(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, scope: Scope): ScopeState {
  const base = baseProtocols(cols, s)
  const protocols = own(c) ? ownWith(cols, s.protocols, c, scope !== 'off') : s.protocols
  const extra = own(c) || scope !== 'all' ? without(s.extra, c) : withCol(s.extra, c)
  // Closing takes the protocol out of every rule; a rule left with nothing goes back to what the other models get.
  const rules = scope === 'off' ? Object.fromEntries(Object.entries(s.rules).map(([m, ids]) => [m, without(ids, c)]).filter(([, ids]) => ids.length)) : s.rules
  const next = { protocols, extra, rules }
  return pruned(cols, withRest(cols, next, scope === 'all' ? withCol(base, c) : without(base, c)))
}

/** The rules with a model's cell switched; a rule back at what the other models get is dropped. */
export function withCell(cols: ProtocolColumns, s: ScopeState, model: string, c: ProtocolColumn): ScopeState {
  return pruned(cols, { ...s, rules: toggleCell(s.rules, model, c, baseProtocols(cols, s)) })
}

/** The models with a rule serving the column (REST aside). */
export function modelsServed(s: ScopeState, c: ProtocolColumn): string[] {
  return Object.entries(s.rules).filter(([m, ids]) => m !== REST && holds(ids, c)).map(([m]) => m)
}

/** The rules with exactly these models served on a column open for chosen models. */
export function withServedModels(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, models: readonly string[]): ScopeState {
  const has = modelsServed(s, c)
  const flips = [...has.filter(m => !models.includes(m)), ...models.filter(m => !has.includes(m))]
  return flips.reduce((next, m) => withCell(cols, next, m, c), s)
}

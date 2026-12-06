// The JSON view of the protocol card (DESIGN-2026-12-05-PROTOCOL-FLOW §4),
// written as the flow draws it: one entry per exit (an own protocol the
// account opens) with the models it serves and the entries converted into it
// through the common protocol, each with the models it serves: the same as
// its exit's follows the exit (protocolScope.sameModels), others are its own.
// Models are always a list in the text, ["*"] for every model; the document
// holds them as the flow does (ALL), the text's form only at its edges
// (parseFlow, flowText). It is a view of the three saved fields
// (protocolScope), which keep their form: reading it back changes only the
// columns whose models the text changed, so what the flow cannot say (ids no
// column shows, rules of models off the list) stays as it was. Pure.
import { allColumns, exitOf, type ProtocolColumn, type ProtocolColumns } from './protocolBinding'
import { ALL, flowModels, limitedOnlyExit, listedModels, sameModels, withScope, withServedModels, type FlowModels, type Scope, type ScopeState } from './protocolScope'

export interface FlowExitEntry<M = FlowModels> {
  /**
   * The models served ([] when the exit is open but serves none of the
   * listed models); absent for a closed exit some entry is still converted into.
   */
  models?: M
  /** Each open entry converted into the exit, by key, with the models it serves (never none). */
  from?: Record<string, M>
}
export type FlowDoc<M = FlowModels> = Record<string, FlowExitEntry<M>>
export type FlowProblem = { problem: 'json' | 'shape' | 'onlyExit' } | { problem: 'unknown'; protocol: string }

/** Whether a parse gave a problem: an exit's value is an object, never a string. */
export const isFlowProblem = (v: object): v is FlowProblem => typeof (v as { problem?: unknown }).problem === 'string'

const isOwnKey = (cols: ProtocolColumns, key: string) => cols.own.some(c => c.key === key)
/** The exit a column is converted into: the key of its own column, else the target as the server gives it. */
const exitKey = (cols: ProtocolColumns, c: ProtocolColumn) => exitOf(cols, c)?.key ?? c.target ?? ''

/** The exit an entry is listed under; one the flow lacks is a closed own exit (no models) or a target no own column has (every model). */
function exitIn(cols: ProtocolColumns, doc: FlowDoc, c: ProtocolColumn): FlowExitEntry {
  const key = exitKey(cols, c)
  return (doc[key] ??= isOwnKey(cols, key) ? {} : { models: ALL })
}

/** The flow form of the saved fields; `models` is the account's model list. */
export function toFlow(cols: ProtocolColumns, s: ScopeState, models: readonly string[]): FlowDoc {
  const listed = listedModels(models, s)
  const doc: FlowDoc = {}
  for (const exit of cols.own) {
    const m = flowModels(cols, s, exit, listed)
    if (m) doc[exit.key] = { models: m }
  }
  for (const c of cols.cross) {
    const m = flowModels(cols, s, c, listed)
    if (m) (exitIn(cols, doc, c).from ??= {})[c.key] = m
  }
  return doc
}

const isObject = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v)
/** No field but these: a misspelt one would otherwise be dropped unseen. */
const only = (v: Record<string, unknown>, keys: readonly string[]) => Object.keys(v).every(k => keys.includes(k))
/** The text's every model: "*" stands alone. */
const isAllList = (v: readonly unknown[]) => v.length === 1 && v[0] === ALL
/** Models as the text writes them: ["*"], or names, non-empty, none twice, never "*". */
const isModels = (v: unknown): v is string[] =>
  Array.isArray(v) && (isAllList(v) || (new Set(v).size === v.length && v.every(x => typeof x === 'string' && x !== '' && x !== ALL)))
/** An entry's own models: an empty list would say nothing but close it, which leaving it out says. */
const isEntryModels = (v: unknown): v is string[] => isModels(v) && v.length > 0
const isSources = (v: unknown): v is Record<string, string[]> => isObject(v) && Object.entries(v).every(([k, m]) => k !== '' && isEntryModels(m))
/** A closed exit is written only for the entries still converted into it. */
const isClosedFrom = (v: unknown) => isSources(v) && Object.keys(v).length > 0
const isExit = (v: unknown): v is FlowExitEntry<string[]> =>
  isObject(v) && only(v, ['models', 'from']) && (v.from === undefined || isSources(v.from)) && (isModels(v.models) || (v.models === undefined && isClosedFrom(v.from)))

const mapValues = <A, B>(o: Record<string, A>, f: (a: A) => B): Record<string, B> => Object.fromEntries(Object.entries(o).map(([k, v]) => [k, f(v)]))
/** The document with every models value (each exit's and each entry's) mapped by `f`: between the flow's form and the text's. */
const mapModels = <A, B>(doc: FlowDoc<A>, f: (m: A) => B): FlowDoc<B> =>
  mapValues(doc, ({ models, from }) => ({ ...(models !== undefined && { models: f(models) }), ...(from && { from: mapValues(from, f) }) }))

/** Reads the JSON view's text; an empty text closes every exit. */
export function parseFlow(text: string): FlowDoc | FlowProblem {
  let v: unknown
  try {
    v = text.trim() ? JSON.parse(text) : {}
  } catch {
    return { problem: 'json' }
  }
  if (!isObject(v) || !Object.values(v).every(isExit)) return { problem: 'shape' }
  return mapModels(v as FlowDoc<string[]>, m => (isAllList(m) ? ALL : m))
}

/** Every column the flow opens, by key, with the models it serves; an entry must be one converted into the exit it is listed under. */
function wanted(cols: ProtocolColumns, doc: FlowDoc): Map<string, FlowModels> | FlowProblem {
  const out = new Map<string, FlowModels>()
  for (const [key, exit] of Object.entries(doc)) {
    if (!isOwnKey(cols, key) && !cols.cross.some(c => exitKey(cols, c) === key)) return { problem: 'unknown', protocol: key }
    if (isOwnKey(cols, key) && exit.models) out.set(key, exit.models)
    for (const [name, models] of Object.entries(exit.from ?? {})) {
      if (!cols.cross.some(c => c.key === name && exitKey(cols, c) === key)) return { problem: 'unknown', protocol: name }
      out.set(name, models)
    }
  }
  return out
}

/** One column set as the flow says: absent is closed. */
function setColumn(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, m: FlowModels | undefined, models: readonly string[]): ScopeState {
  const scope: Scope = m === undefined ? 'off' : m === ALL ? 'all' : 'some'
  const next = withScope(cols, s, c, scope)
  return Array.isArray(m) ? withServedModels(cols, next, c, m, listedModels(models, next)) : next
}

/**
 * The saved fields the flow stands for: `was` with the columns whose models
 * the flow changes set as it says; `models` is the account's model list. The
 * flow may not leave the only open exit serving chosen models unless it
 * already did (old data, whose models can still be edited, as on the card).
 */
export function fromFlow(cols: ProtocolColumns, doc: FlowDoc, was: ScopeState, models: readonly string[]): ScopeState | FlowProblem {
  const want = wanted(cols, doc)
  if (!(want instanceof Map)) return want
  const listed = listedModels(models, was)
  const changed = allColumns(cols).filter(c => !sameModels(want.get(c.key), flowModels(cols, was, c, listed)))
  const s = changed.reduce((acc, c) => setColumn(cols, acc, c, want.get(c.key), models), was)
  const limited = limitedOnlyExit(cols, s, listedModels(models, s))
  return limited && limitedOnlyExit(cols, was, listed) !== limited ? { problem: 'onlyExit' } : s
}

/** Lines are kept under this width where a value may share one. */
const WIDTH = 100
const isBlock = (v: unknown): v is object => !!v && typeof v === 'object'

/** A value on one line, spaced like the laid-out text. */
function inline(v: unknown): string {
  if (Array.isArray(v)) return `[${v.map(inline).join(', ')}]`
  if (isBlock(v)) return `{${Object.entries(v).map(([k, x]) => `${JSON.stringify(k)}: ${inline(x)}`).join(', ')}}`
  return JSON.stringify(v)
}

/** `v` after `head` (its line's indent and key) and before `tail` (its comma): on that line when it fits below the exits, else one item a line. */
function laid(v: unknown, head: string, pad: string, depth: number, tail = ''): string {
  const line = head + inline(v) + tail
  if (!isBlock(v) || (depth > 1 && line.length <= WIDTH)) return line
  const inner = `${pad}  `
  const items: [string, unknown][] = Array.isArray(v) ? v.map(x => [inner, x]) : Object.entries(v).map(([k, x]) => [`${inner}${JSON.stringify(k)}: `, x])
  const lines = items.map(([h, x], i) => laid(x, h, inner, depth + 1, i < items.length - 1 ? ',' : ''))
  const [open, close] = Array.isArray(v) ? ['[', ']'] : ['{', '}']
  return lines.length ? `${head}${open}\n${lines.join('\n')}\n${pad}${close}${tail}` : line
}

/** The JSON view's text: the document and each exit laid out, a list or the entries on one line while it fits. */
export const flowText = (doc: FlowDoc) => laid(mapModels(doc, m => (m === ALL ? [ALL] : m)), '', '', 0)

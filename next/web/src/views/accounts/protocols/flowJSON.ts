// The JSON view of the protocol card (DESIGN-2026-12-05-PROTOCOL-FLOW §4),
// written as the flow draws it: one entry per exit (an own protocol the
// account opens) with the models it serves and the entries converted into it
// through the common protocol. An entry served for other models than its
// exit's names them. A merged column is named by its first id. It is a view
// of the three saved fields (protocolScope), which keep their form: reading
// it back changes only the columns whose models the text changed, so what
// the flow cannot say (ids no column shows, rules of models off the list)
// stays as it was. Pure.
import { allColumns, exitOf, type ProtocolColumn, type ProtocolColumns } from './protocolBinding'
import { limitedOnlyExit, listedModels, modelsServed, scopeOf, withScope, withServedModels, type Scope, type ScopeState } from './protocolScope'

/** Every model. */
const ALL = '*'
type FlowModels = typeof ALL | string[]
/** An entry converted into an exit: its key when it serves the exit's models, else with its own. */
type FlowSource = string | { protocol: string; models: FlowModels }
export interface FlowExitEntry {
  /**
   * The models served ([] when the exit is open but serves none of the
   * listed models); absent for a closed exit some entry is still converted
   * into, whose entries then each name their models.
   */
  models?: FlowModels
  from?: FlowSource[]
}
export type FlowDoc = Record<string, FlowExitEntry>
export type FlowProblem = { problem: 'json' | 'shape' | 'onlyExit' } | { problem: 'unknown'; protocol: string }

/** Whether a parse gave a problem: an exit's value is an object, never a string. */
export const isFlowProblem = (v: object): v is FlowProblem => typeof (v as { problem?: unknown }).problem === 'string'

const isOwnKey = (cols: ProtocolColumns, key: string) => cols.own.some(c => c.key === key)
/** The exit a column is converted into: the key of its own column, else the target as the server gives it. */
const exitKey = (cols: ProtocolColumns, c: ProtocolColumn) => exitOf(cols, c)?.key ?? c.target ?? ''
/** Whether two columns' models differ; undefined is closed. */
const differ = (a: FlowModels | undefined, b: FlowModels | undefined) =>
  a === undefined || b === undefined || a === ALL || b === ALL ? a !== b : a.length !== b.length || a.some(x => !b.includes(x))

/** What a column serves in the flow: every model, the listed ones it serves, or nothing (undefined). */
function modelsIn(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, listed: readonly string[]): FlowModels | undefined {
  const scope = scopeOf(cols, s, c, listed)
  if (scope === 'off') return undefined
  return scope === 'all' ? ALL : modelsServed(cols, s, c, listed)
}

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
    const m = modelsIn(cols, s, exit, listed)
    if (m) doc[exit.key] = { models: m }
  }
  for (const c of cols.cross) {
    const m = modelsIn(cols, s, c, listed)
    if (!m) continue
    const exit = exitIn(cols, doc, c)
    ;(exit.from ??= []).push(exit.models && !differ(m, exit.models) ? c.key : { protocol: c.key, models: m })
  }
  return doc
}

const isObject = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v)
/** No field but these: a misspelt one would otherwise be dropped unseen. */
const only = (v: Record<string, unknown>, keys: readonly string[]) => Object.keys(v).every(k => keys.includes(k))
/** Model names; "*" stands for every model on its own, never inside a list. */
/** Model names: non-empty, none twice, never "*" (which stands alone). */
const isNames = (v: unknown): v is string[] => Array.isArray(v) && new Set(v).size === v.length && v.every(x => typeof x === 'string' && x !== '' && x !== ALL)
const isModels = (v: unknown): v is FlowModels => v === ALL || isNames(v)
/** An entry's own models: an empty list would say nothing but close it, which leaving it out says. */
const isEntryModels = (v: unknown): v is FlowModels => v === ALL || (isNames(v) && v.length > 0)
const isSource = (v: unknown): v is FlowSource =>
  (typeof v === 'string' && v !== '') || (isObject(v) && only(v, ['protocol', 'models']) && typeof v.protocol === 'string' && isEntryModels(v.models))
const isSources = (v: unknown): v is FlowSource[] => Array.isArray(v) && v.every(isSource)
/** A closed exit lists the entries still converted into it, each with its models: there are none of the exit's to follow. */
const isClosedFrom = (v: unknown) => isSources(v) && v.length > 0 && v.every(isObject)
const isExit = (v: unknown): v is FlowExitEntry =>
  isObject(v) && only(v, ['models', 'from']) && (v.from === undefined || isSources(v.from)) && (isModels(v.models) || (v.models === undefined && isClosedFrom(v.from)))

/** Reads the JSON view's text; an empty text closes every exit. */
export function parseFlow(text: string): FlowDoc | FlowProblem {
  let v: unknown
  try {
    v = text.trim() ? JSON.parse(text) : {}
  } catch {
    return { problem: 'json' }
  }
  return isObject(v) && Object.values(v).every(isExit) ? (v as FlowDoc) : { problem: 'shape' }
}

/** Every column the flow opens, by key, with the models it serves; an entry must be one converted into the exit it is listed under. */
function wanted(cols: ProtocolColumns, doc: FlowDoc): Map<string, FlowModels> | FlowProblem {
  const out = new Map<string, FlowModels>()
  for (const [key, exit] of Object.entries(doc)) {
    if (!isOwnKey(cols, key) && !cols.cross.some(c => exitKey(cols, c) === key)) return { problem: 'unknown', protocol: key }
    if (isOwnKey(cols, key) && exit.models) out.set(key, exit.models)
    for (const src of exit.from ?? []) {
      const [name, models] = typeof src === 'string' ? [src, exit.models] : [src.protocol, src.models]
      if (!cols.cross.some(c => c.key === name && exitKey(cols, c) === key)) return { problem: 'unknown', protocol: name }
      if (models) out.set(name, models)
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
  const changed = allColumns(cols).filter(c => differ(want.get(c.key), modelsIn(cols, was, c, listed)))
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

/** `v` after `head` (its line's indent and key): on that line when it fits below the exits, else one item a line. */
function laid(v: unknown, head: string, pad: string, depth: number): string {
  const line = head + inline(v)
  if (!isBlock(v) || (depth > 1 && line.length <= WIDTH)) return line
  const inner = `${pad}  `
  const items = Array.isArray(v)
    ? v.map(x => laid(x, inner, inner, depth + 1))
    : Object.entries(v).map(([k, x]) => laid(x, `${inner}${JSON.stringify(k)}: `, inner, depth + 1))
  const [open, close] = Array.isArray(v) ? ['[', ']'] : ['{', '}']
  return items.length ? `${head}${open}\n${items.join(',\n')}\n${pad}${close}` : line
}

/** The JSON view's text: the document and each exit laid out, a list or an entry on one line while it fits. */
export const flowText = (doc: FlowDoc) => laid(doc, '', '', 0)

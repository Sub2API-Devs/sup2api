// The JSON view of the protocol card (DESIGN-2026-12-05-PROTOCOL-FLOW §4),
// written as the flow draws it: one entry per exit (an own protocol the
// account opens) with the models it serves and the entries converted into it
// through the common protocol. An entry served for other models than its
// exit's names them. A merged column is named by its first id. It is a view
// of the three saved fields (protocolScope), which keep their form; ids no
// column shows pass through unchanged. Pure.
import { allColumns, type ProtocolColumn, type ProtocolColumns } from './protocolBinding'
import { baseProtocols, listedModels, modelsServed, scopeOf, withScope, withServedModels, type Scope, type ScopeState } from './protocolScope'

/** Every model. */
const ALL = '*'
export type FlowModels = typeof ALL | string[]
/** An entry converted into an exit: its key when it serves the exit's models, else with its own. */
export type FlowSource = string | { protocol: string; models: FlowModels }
export interface FlowExit {
  /** The models served; none for a closed exit some entry is still converted into. */
  models: FlowModels
  from?: FlowSource[]
}
export type FlowDoc = Record<string, FlowExit>
export type FlowProblem = { problem: 'json' | 'shape' } | { problem: 'unknown'; protocol: string }

/** Whether a parse gave a problem: an exit's value is an object, never a string. */
export const isFlowProblem = (v: object): v is FlowProblem => typeof (v as { problem?: unknown }).problem === 'string'

const NONE: ReadonlySet<string> = new Set()
const isOwnKey = (cols: ProtocolColumns, key: string) => cols.own.some(c => c.key === key)
/** The exit a column is converted into: the key of the own column holding its target, else the target as the server gives it. */
const exitKey = (cols: ProtocolColumns, c: ProtocolColumn) => cols.own.find(n => !!c.target && n.ids.includes(c.target))?.key ?? c.target ?? ''
const sameModels = (a: FlowModels, b: FlowModels) => (a === ALL || b === ALL ? a === b : a.length === b.length && a.every(x => b.includes(x)))

/** What a column serves in the flow: every model, the listed ones it serves, or nothing (null). */
function modelsIn(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, listed: readonly string[]): FlowModels | null {
  const scope = scopeOf(cols, s, c, listed, NONE)
  if (scope === 'off') return null
  return scope === 'all' ? ALL : modelsServed(cols, s, c, listed)
}

/** The exit an entry is listed under; one the flow lacks is a closed own exit (no model) or a target no own column has. */
function exitOf(cols: ProtocolColumns, doc: FlowDoc, c: ProtocolColumn): FlowExit {
  const key = exitKey(cols, c)
  return (doc[key] ??= { models: isOwnKey(cols, key) ? [] : ALL })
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
    const exit = exitOf(cols, doc, c)
    ;(exit.from ??= []).push(sameModels(m, exit.models) ? c.key : { protocol: c.key, models: m })
  }
  return doc
}

const isObject = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v)
/** No field but these: a misspelt one would otherwise be dropped unseen. */
const only = (v: Record<string, unknown>, keys: readonly string[]) => Object.keys(v).every(k => keys.includes(k))
/** Model names; "*" stands for every model on its own, never inside a list. */
const isNames = (v: unknown): v is string[] => Array.isArray(v) && v.every(x => typeof x === 'string' && x !== '' && x !== ALL)
const isModels = (v: unknown): v is FlowModels => v === ALL || isNames(v)
const isSource = (v: unknown): v is FlowSource =>
  (typeof v === 'string' && v !== '') || (isObject(v) && only(v, ['protocol', 'models']) && typeof v.protocol === 'string' && isModels(v.models))
const isExit = (v: unknown): v is FlowExit =>
  isObject(v) && only(v, ['models', 'from']) && isModels(v.models) && (v.from === undefined || (Array.isArray(v.from) && v.from.every(isSource)))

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
    if (isOwnKey(cols, key)) out.set(key, exit.models)
    for (const src of exit.from ?? []) {
      const name = typeof src === 'string' ? src : src.protocol
      if (!cols.cross.some(c => c.key === name && exitKey(cols, c) === key)) return { problem: 'unknown', protocol: name }
      out.set(name, typeof src === 'string' ? exit.models : src.models)
    }
  }
  return out
}

/** One column set as the flow says: absent or serving no model is closed. */
function setColumn(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, m: FlowModels | undefined, models: readonly string[]): ScopeState {
  const scope: Scope = m === ALL ? 'all' : m?.length ? 'some' : 'off'
  const next = withScope(cols, s, c, scope)
  return scope === 'some' ? withServedModels(cols, next, c, m as string[], listedModels(models, next)) : next
}

/**
 * The fields with the ids no column shows put back as `was` had them: an own
 * protocol the type no longer declares, an extra one no conversion serves, a
 * rule's unknown protocol. The card lists them to be removed; a model whose
 * rule had one keeps a rule, of what it is now served on and those ids.
 */
function withHidden(cols: ProtocolColumns, s: ScopeState, was: ScopeState): ScopeState {
  const shown = new Set(allColumns(cols).flatMap(c => c.ids))
  const hidden = (ids: readonly string[]) => ids.filter(id => !shown.has(id))
  const lost = hidden(was.protocols ?? [])
  const protocols = lost.length ? [...(s.protocols ?? cols.own.flatMap(c => c.ids)), ...lost] : s.protocols
  const base = baseProtocols(cols, s)
  const kept = Object.entries(was.rules).filter(([, ids]) => hidden(ids).length)
  const rules = { ...s.rules, ...Object.fromEntries(kept.map(([m, ids]) => [m, [...(s.rules[m] ?? base), ...hidden(ids)]])) }
  return { protocols, extra: [...s.extra, ...hidden(was.extra)], rules }
}

/** The saved fields the flow stands for; `was` gives the ids no column shows, `models` is the account's model list. */
export function fromFlow(cols: ProtocolColumns, doc: FlowDoc, was: ScopeState, models: readonly string[]): ScopeState | FlowProblem {
  const want = wanted(cols, doc)
  if (!(want instanceof Map)) return want
  const open: ScopeState = { protocols: null, extra: [], rules: {} }
  const s = allColumns(cols).reduce((acc, c) => setColumn(cols, acc, c, want.get(c.key), models), open)
  return withHidden(cols, s, was)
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

// The JSON view of the protocol card, written as the flow draws it: one
// entry per exit (an own protocol the account opens) with the models it
// serves and the protocols converted into it. An entry converted for other
// models than its exit's names them. It is a view of the three saved fields
// (protocolScope), which keep their form. Pure.
import type { ProtocolColumn, ProtocolColumns } from './protocolBinding'
import { listedModels, modelsServed, scopeOf, withScope, withServedModels, type Scope, type ScopeState } from './protocolScope'

export const ALL = '*'
export type FlowModels = typeof ALL | string[]
export type FlowSource = string | { protocol: string; models: string[] }
export interface FlowExit {
  models: FlowModels
  from?: FlowSource[]
}
export type FlowDoc = Record<string, FlowExit>
export type FlowProblem = { problem: 'json' | 'shape' } | { problem: 'unknown'; protocol: string }

/** Whether a parse gave a problem: an exit's value is an object, never a string. */
export const isFlowProblem = (v: object): v is FlowProblem => typeof (v as { problem?: unknown }).problem === 'string'

const NONE: ReadonlySet<string> = new Set()
const targetKey = (cols: ProtocolColumns, c: ProtocolColumn) => cols.own.find(n => !!c.target && n.ids.includes(c.target))?.key ?? c.target ?? ''
const same = (a: readonly string[], b: readonly string[]) => a.length === b.length && a.every(x => b.includes(x))

/** What a column serves in the flow: every model, the listed ones it serves, or nothing. */
function modelsIn(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, listed: readonly string[]): FlowModels | null {
  const scope = scopeOf(cols, s, c, listed, NONE)
  if (scope === 'off') return null
  return scope === 'all' ? ALL : modelsServed(cols, s, c, listed)
}

/** The flow form of the saved fields; `models` is the account's model list. */
export function toFlow(cols: ProtocolColumns, s: ScopeState, models: readonly string[]): FlowDoc {
  const listed = listedModels(models, s)
  const doc: FlowDoc = {}
  for (const exit of cols.own) {
    const m = modelsIn(cols, s, exit, listed)
    if (m) doc[exit.key] = { models: m, from: [] }
  }
  for (const c of cols.cross) {
    const m = modelsIn(cols, s, c, listed)
    if (!m) continue
    const exit = (doc[targetKey(cols, c)] ??= { models: ALL, from: [] })
    const follows = m === ALL ? exit.models === ALL : exit.models !== ALL && same(m, exit.models)
    exit.from!.push(follows ? c.key : { protocol: c.key, models: m as string[] })
  }
  return doc
}

const isNames = (v: unknown): v is string[] => Array.isArray(v) && v.every(x => typeof x === 'string' && x !== '')
const isModels = (v: unknown): v is FlowModels => v === ALL || isNames(v)
const isSource = (v: unknown): v is FlowSource =>
  (typeof v === 'string' && v !== '') || (!!v && typeof v === 'object' && typeof (v as { protocol?: unknown }).protocol === 'string' && isNames((v as { models?: unknown }).models))
const isExit = (v: unknown): v is FlowExit =>
  !!v && typeof v === 'object' && !Array.isArray(v) && isModels((v as FlowExit).models) && ((v as FlowExit).from === undefined || (Array.isArray((v as FlowExit).from) && (v as FlowExit).from!.every(isSource)))

/** Reads the JSON view's text; an empty text closes every exit. */
export function parseFlow(text: string): FlowDoc | FlowProblem {
  let v: unknown
  try {
    v = text.trim() ? JSON.parse(text) : {}
  } catch {
    return { problem: 'json' }
  }
  if (!v || typeof v !== 'object' || Array.isArray(v) || !Object.values(v).every(isExit)) return { problem: 'shape' }
  return v as FlowDoc
}

/** Every column the flow names, with the models it serves; an exit's sources follow its models unless they name theirs. */
function wanted(cols: ProtocolColumns, doc: FlowDoc): Map<string, FlowModels> | FlowProblem {
  const out = new Map<string, FlowModels>()
  const known = (key: string) => [...cols.own, ...cols.cross].some(c => c.key === key)
  for (const [key, exit] of Object.entries(doc)) {
    if (cols.own.some(c => c.key === key)) out.set(key, exit.models)
    else if (!cols.cross.some(c => targetKey(cols, c) === key)) return { problem: 'unknown', protocol: key }
    for (const src of exit.from ?? []) {
      const name = typeof src === 'string' ? src : src.protocol
      if (!cols.cross.some(c => c.key === name)) return { problem: 'unknown', protocol: known(name) ? key : name }
      out.set(name, typeof src === 'string' ? exit.models : src.models)
    }
  }
  return out
}

/** One column set as the flow says. */
function setColumn(cols: ProtocolColumns, s: ScopeState, c: ProtocolColumn, m: FlowModels | undefined, models: readonly string[]): ScopeState {
  const scope: Scope = m === undefined ? 'off' : m === ALL ? 'all' : 'some'
  const next = withScope(cols, s, c, scope)
  return scope === 'some' ? withServedModels(cols, next, c, m as string[], listedModels(models, next)) : next
}

/**
 * The saved fields the flow stands for. Ids no column shows (an own
 * protocol the type no longer declares, an extra one no conversion serves)
 * are kept as they were: the card lists them to be removed.
 */
export function fromFlow(cols: ProtocolColumns, doc: FlowDoc, was: ScopeState, models: readonly string[]): ScopeState | FlowProblem {
  const want = wanted(cols, doc)
  if (!(want instanceof Map)) return want
  const start: ScopeState = { protocols: null, extra: [], rules: {} }
  const s = [...cols.own, ...cols.cross].reduce((acc, c) => setColumn(cols, acc, c, want.get(c.key), models), start)
  const shown = new Set([...cols.own, ...cols.cross].flatMap(c => c.ids))
  const keep = (ids: readonly string[]) => ids.filter(id => !shown.has(id))
  const protocols = s.protocols && was.protocols ? [...s.protocols, ...keep(was.protocols)] : s.protocols
  return { ...s, protocols, extra: [...s.extra, ...keep(was.extra)] }
}

/** The JSON view's text. */
export const flowText = (doc: FlowDoc) => JSON.stringify(doc, null, 2).replace(/\[\n\s+("[^"\n]*"(,\n\s+"[^"\n]*")*)\n\s+\]/g, (_, list: string) => `[${list.replace(/,\n\s+/g, ', ')}]`)

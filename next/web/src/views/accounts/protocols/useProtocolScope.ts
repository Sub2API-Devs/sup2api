// The protocol card's state over the protocol editor: the scope of each
// protocol and the models it serves, written back into the editor's three
// fields (protocolScope). An entry converted into an exit follows the exit's
// models or keeps models of its own (useEntryScope); an exit carries the
// entries converted into it along (useExitScope).
import { computed, ref, type Ref } from 'vue'
import { exitOf, type ProtocolColumn, type ProtocolColumns } from './protocolBinding'
import { ALL, entryAfterExit, flowModels, limitedOnlyExit, listedModels, modelsServed, sameModels, scopeOf as scopeIn, withScope, withServedModels, type FlowModels, type Scope } from './protocolScope'
import type { ProtocolEditor } from './useProtocolEdit'

/** One protocol's scope and models, as the entry and exit operations read and set them. */
interface ColumnScope {
  columns: Readonly<Ref<ProtocolColumns>>
  scopeOf: (c: ProtocolColumn) => Scope
  isOn: (c: ProtocolColumn) => boolean
  served: (c: ProtocolColumn) => string[]
  /** What a column serves in the flow (protocolScope.flowModels). */
  modelsOf: (c: ProtocolColumn) => FlowModels | undefined
  /** Sets a scope; going to "chosen models", the column serves `keep` (by default the models it serves so far). */
  setScope: (c: ProtocolColumn, scope: Scope, keep?: readonly string[]) => void
  setModels: (c: ProtocolColumn, list: readonly string[]) => void
  /** The only open exit when it serves chosen models only (protocolScope.limitedOnlyExit). */
  limitedOnlyExit: () => ProtocolColumn | undefined
}

/** Adds a key to a set held in a ref, or takes it out. */
function mark(set: Ref<Set<string>>, key: string, on: boolean) {
  const next = new Set(set.value)
  if (on) next.add(key)
  else next.delete(key)
  set.value = next
}

/** An entry against its exit: it follows the exit's models unless set to models of its own (DESIGN-2026-12-05-PROTOCOL-FLOW §3.3, §3.7). */
function useEntryScope({ columns, scopeOf, served, modelsOf, setScope, setModels }: ColumnScope, models: () => readonly string[]) {
  /** Entries set to models of their own while the form is open, though those may be the exit's. */
  const pinned = ref(new Set<string>())
  /** The models of an entry's exit; every model for one with no open exit. */
  const exitModels = (c: ProtocolColumn) => { const exit = exitOf(columns.value, c); return (exit && modelsOf(exit)) ?? ALL }
  /** Sets what a column serves in the flow: closed (undefined), every model or the listed ones. */
  const setFlowModels = (c: ProtocolColumn, m: FlowModels | undefined) => (m === undefined ? setScope(c, 'off') : m === ALL ? setScope(c, 'all') : setScope(c, 'some', m))
  /** Ticks an entry, following its exit's models, or unticks it. */
  function tickEntry(c: ProtocolColumn, on: boolean) {
    mark(pinned, c.key, false)
    setFlowModels(c, on ? exitModels(c) : undefined)
  }
  /** Sets an entry to these models of its own; choosing none closes it, as leaving it out of the JSON does. */
  function setEntryModels(c: ProtocolColumn, list: readonly string[]) {
    if (!list.length) return tickEntry(c, false)
    mark(pinned, c.key, true)
    setModels(c, list)
  }
  return {
    tickEntry, setEntryModels, setFlowModels,
    /** Whether an entry serves its exit's models and was not set to its own. */
    follows: (c: ProtocolColumn) => !pinned.value.has(c.key) && sameModels(modelsOf(c), exitModels(c)),
    /** The models an entry may serve: its exit's chosen ones, else the account's. */
    entryChoices: (c: ProtocolColumn) => { const exit = exitOf(columns.value, c); return exit && scopeOf(exit) === 'some' ? served(exit) : [...models()] },
    /** Sets an entry to models of its own, starting from those it serves. */
    pinEntry: (c: ProtocolColumn) => { mark(pinned, c.key, true); setScope(c, 'some') }
  }
}

type EntryScope = ReturnType<typeof useEntryScope>

/** What an exit does to the entries converted into it: they are closed with it, and follow its models or keep those of theirs it still serves. */
function useExitScope({ columns, scopeOf, isOn, served, modelsOf, setScope, setModels, limitedOnlyExit }: ColumnScope, { follows, setFlowModels }: EntryScope) {
  /** Everything converted into an exit. */
  const into = (exit: ProtocolColumn) => columns.value.cross.filter(c => exitOf(columns.value, c) === exit)
  /** Whether no other exit is open: limiting this one to chosen models would leave the other models no protocol at all. */
  const onlyExit = (exit: ProtocolColumn) => columns.value.own.every(n => n === exit || !isOn(n))
  /** Sets an exit with `set` to serve `next` (undefined: closed); the entries ticked into it go along (protocolScope.entryAfterExit). */
  function moveExit(exit: ProtocolColumn, next: FlowModels | undefined, set: () => void) {
    const after = into(exit).filter(isOn).map(c => [c, next && entryAfterExit(modelsOf(c) ?? ALL, follows(c), next)] as const)
    set()
    after.forEach(([c, m]) => setFlowModels(c, m))
  }
  /** Sets an exit's scope. The only exit is not limited to chosen models, nor left so by closing the others. */
  function setExit(exit: ProtocolColumn, scope: Scope) {
    if (scope === 'some' && onlyExit(exit) && scopeOf(exit) !== 'some') return
    moveExit(exit, scope === 'off' ? undefined : scope === 'all' ? ALL : served(exit), () => setScope(exit, scope))
    const left = scope === 'off' && limitedOnlyExit()
    if (left) setExit(left, 'all')
  }
  return {
    into, onlyExit, setExit,
    /** The models of an exit; the entries ticked into it go along. */
    setExitModels: (exit: ProtocolColumn, list: readonly string[]) => moveExit(exit, [...list], () => setModels(exit, list))
  }
}

/** @param models the account's model list */
export function useProtocolScope(editor: ProtocolEditor, models: () => readonly string[]) {
  const { columns, state, setState } = editor
  /** Protocols set to "chosen models" that no model uses yet: kept while the form is open. */
  const opened = ref(new Set<string>())
  const listed = computed(() => listedModels(models(), state()))
  const scopeOf = (c: ProtocolColumn): Scope => scopeIn(columns.value, state(), c, listed.value, opened.value)
  const served = (c: ProtocolColumn) => modelsServed(columns.value, state(), c, listed.value)
  const setModels = (c: ProtocolColumn, list: readonly string[]) => setState(withServedModels(columns.value, state(), c, list, listed.value))
  function setScope(c: ProtocolColumn, scope: Scope, keep: readonly string[] = served(c)) {
    mark(opened, c.key, scope === 'some')
    setState(withScope(columns.value, state(), c, scope))
    if (scope === 'some') setModels(c, keep)
  }
  const column: ColumnScope = {
    columns, scopeOf, served, setScope, setModels,
    isOn: c => scopeOf(c) !== 'off',
    modelsOf: c => flowModels(columns.value, state(), c, listed.value, opened.value),
    limitedOnlyExit: () => limitedOnlyExit(columns.value, state(), listed.value)
  }
  const entries = useEntryScope(column, models)
  /** Conversions whose upstream protocol is no exit of the type. */
  const orphans = computed(() => columns.value.cross.filter(c => !exitOf(columns.value, c)))
  return { scopeOf, isOn: column.isOn, served, orphans, ...entries, ...useExitScope(column, entries) }
}

export type ProtocolScope = ReturnType<typeof useProtocolScope>

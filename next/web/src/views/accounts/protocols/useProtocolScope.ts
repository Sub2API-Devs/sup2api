// The protocol card's state over the protocol editor: the scope of each
// protocol and the models it serves, written back into the editor's three
// fields (protocolScope). An exit (own protocol) carries the entries
// converted into it along (useExitScope).
import { computed, ref, type Ref } from 'vue'
import { exitOf, type ProtocolColumn, type ProtocolColumns } from './protocolBinding'
import { limitedOnlyExit, listedModels, modelsServed, scopeOf as scopeIn, withScope, withServedModels, type Scope } from './protocolScope'
import type { ProtocolEditor } from './useProtocolEdit'

/** One protocol's scope and models, as the exit operations read and set them. */
interface ColumnScope {
  columns: Readonly<Ref<ProtocolColumns>>
  scopeOf: (c: ProtocolColumn) => Scope
  isOn: (c: ProtocolColumn) => boolean
  served: (c: ProtocolColumn) => string[]
  /** Sets a scope; going to "chosen models", the column serves `keep` (by default the models it serves so far). */
  setScope: (c: ProtocolColumn, scope: Scope, keep?: readonly string[]) => void
  setModels: (c: ProtocolColumn, list: readonly string[]) => void
  /** The only open exit when it serves chosen models only (protocolScope.limitedOnlyExit). */
  limitedOnlyExit: () => ProtocolColumn | undefined
}

/** What an exit does to the entries converted into it: they are closed with it and serve its models. */
function useExitScope({ columns, scopeOf, isOn, served, setScope, setModels, limitedOnlyExit }: ColumnScope) {
  /** Everything converted into an exit. */
  const into = (exit: ProtocolColumn) => columns.value.cross.filter(c => exitOf(columns.value, c) === exit)
  /** The exit and the ticked entries converted into it. */
  const withTicked = (exit: ProtocolColumn) => [exit, ...into(exit).filter(isOn)]
  /** Whether no other exit is open: limiting this one to chosen models would leave the other models no protocol at all. */
  const onlyExit = (exit: ProtocolColumn) => columns.value.own.every(n => n === exit || !isOn(n))

  /** Sets an exit's scope; what is converted into it follows. The only exit is not limited to chosen models, nor left so by closing the others. */
  function setExit(exit: ProtocolColumn, scope: Scope) {
    if (scope === 'some' && onlyExit(exit) && scopeOf(exit) !== 'some') return
    const keep = served(exit)
    withTicked(exit).forEach(c => setScope(c, scope, keep))
    const left = scope === 'off' && limitedOnlyExit()
    if (left) setExit(left, 'all')
  }
  /** Ticks an entry converted into an exit: it serves the exit's models. */
  function tickEntry(c: ProtocolColumn, on: boolean) {
    if (!on) return setScope(c, 'off')
    const exit = exitOf(columns.value, c)
    if (exit && scopeOf(exit) === 'some') setScope(c, 'some', served(exit))
    else setScope(c, 'all')
  }
  return {
    into, onlyExit, setExit, tickEntry,
    /** The models of an exit, for it and what is converted into it. */
    setExitModels: (exit: ProtocolColumn, list: readonly string[]) => withTicked(exit).forEach(c => setModels(c, list))
  }
}

/** @param models the account's model list */
export function useProtocolScope(editor: ProtocolEditor, models: () => readonly string[]) {
  const { columns, state, setState } = editor
  /** Protocols set to "chosen models" that no model uses yet: kept while the form is open. */
  const opened = ref(new Set<string>())
  const listed = computed(() => listedModels(models(), state()))
  const scopeOf = (c: ProtocolColumn): Scope => scopeIn(columns.value, state(), c, listed.value, opened.value)
  const isOn = (c: ProtocolColumn) => scopeOf(c) !== 'off'
  const served = (c: ProtocolColumn) => modelsServed(columns.value, state(), c, listed.value)
  const setModels = (c: ProtocolColumn, list: readonly string[]) => setState(withServedModels(columns.value, state(), c, list, listed.value))
  function setScope(c: ProtocolColumn, scope: Scope, keep: readonly string[] = served(c)) {
    const next = new Set(opened.value)
    if (scope === 'some') next.add(c.key)
    else next.delete(c.key)
    opened.value = next
    setState(withScope(columns.value, state(), c, scope))
    if (scope === 'some') setModels(c, keep)
  }
  const exits = useExitScope({ columns, scopeOf, isOn, served, setScope, setModels, limitedOnlyExit: () => limitedOnlyExit(columns.value, state(), listed.value) })
  /** Conversions whose upstream protocol is no exit of the type. */
  const orphans = computed(() => columns.value.cross.filter(c => !exitOf(columns.value, c)))
  return { scopeOf, isOn, served, orphans, ...exits }
}

export type ProtocolScope = ReturnType<typeof useProtocolScope>

// The protocol card's state over the protocol editor: the scope
// of each protocol and the models it serves, written back into the editor's
// three fields.
import { computed, ref } from 'vue'
import type { ProtocolColumn } from './protocolBinding'
import { listedModels, modelsServed, scopeOf as scopeIn, withScope, withServedModels, type Scope, type ScopeState } from './protocolScope'
import type { ProtocolEditor } from './useProtocolEdit'

/** @param models the account's model list */
export function useProtocolScope(editor: ProtocolEditor, models: () => readonly string[]) {
  const { columns, protocols, extra, rules } = editor
  /** Protocols set to "chosen models" that no model uses yet: kept while the form is open. */
  const opened = ref(new Set<string>())
  const state = (): ScopeState => ({ protocols: protocols.value, extra: extra.value, rules: rules.value })
  const listed = computed(() => listedModels(models(), state()))
  const scopeOf = (c: ProtocolColumn): Scope => scopeIn(columns.value, state(), c, listed.value, opened.value)
  const served = (c: ProtocolColumn) => modelsServed(columns.value, state(), c, listed.value)

  const targetOf = (c: ProtocolColumn) => columns.value.own.find(n => !!c.target && n.ids.includes(c.target))
  /** Everything converted into a native protocol. */
  const into = (native: ProtocolColumn) => columns.value.cross.filter(c => targetOf(c) === native)
  /** Conversions whose upstream protocol is no native protocol of the type. */
  const orphans = computed(() => columns.value.cross.filter(c => !targetOf(c)))
  /**
   * Whether no other exit is open: limiting this one to chosen models would
   * leave the other models no protocol at all (DESIGN-2026-12-05-PROTOCOL-FLOW §3.4).
   */
  const onlyExit = (exit: ProtocolColumn) => columns.value.own.every(n => n === exit || scopeOf(n) === 'off')

  function commit(next: ScopeState) {
    editor.setOwn(next.protocols)
    extra.value = next.extra
    rules.value = next.rules
  }
  const setModels = (c: ProtocolColumn, list: readonly string[]) => commit(withServedModels(columns.value, state(), c, list, listed.value))

  /** Sets a scope; going to "chosen models", the models served so far stay chosen; closing a native protocol closes what converts into it. */
  function setScope(c: ProtocolColumn, scope: Scope) {
    if (scope === 'off' && c.via === 'native') into(c).forEach(x => scopeOf(x) !== 'off' && setScope(x, 'off'))
    const keep = served(c)
    const next = new Set(opened.value)
    if (scope === 'some') next.add(c.key)
    else next.delete(c.key)
    opened.value = next
    commit(withScope(columns.value, state(), c, scope))
    if (scope === 'some') setModels(c, keep)
  }

  /** The ticked protocols converted into an exit. */
  const ticked = (exit: ProtocolColumn) => into(exit).filter(c => scopeOf(c) !== 'off')
  /** Sets an exit's scope; what is converted into it follows. The only exit is not limited to chosen models. */
  function setExit(exit: ProtocolColumn, scope: Scope) {
    if (scope === 'off') return setScope(exit, 'off')
    if (scope === 'some' && onlyExit(exit) && scopeOf(exit) !== 'some') return
    const followers = ticked(exit)
    setScope(exit, scope)
    followers.forEach(c => setScope(c, scope))
    if (scope === 'some') followers.forEach(c => setModels(c, served(exit)))
  }
  /** The models of an exit, for it and what is converted into it. */
  function setExitModels(exit: ProtocolColumn, list: readonly string[]) {
    const followers = ticked(exit)
    setModels(exit, list)
    followers.forEach(c => setModels(c, list))
  }
  /** Ticks an entry converted into an exit: it serves the exit's models. */
  function tickEntry(c: ProtocolColumn, on: boolean) {
    if (!on) return setScope(c, 'off')
    const exit = targetOf(c)
    const some = !!exit && scopeOf(exit) === 'some'
    setScope(c, some ? 'some' : 'all')
    if (exit && some) setModels(c, served(exit))
  }

  return { scopeOf, served, into, orphans, onlyExit, setExit, setExitModels, tickEntry }
}

export type ProtocolScope = ReturnType<typeof useProtocolScope>

// The protocol card's state over the protocol editor (prototype): the scope
// of each protocol and the models a conversion is open for, written back
// into the editor's three fields.
import { computed, ref } from 'vue'
import type { ProtocolColumn } from './protocolBinding'
import { modelsServed, scopeOf as scopeIn, withScope, withServedModels, type Scope, type ScopeState } from './protocolScope'
import type { ProtocolEditor } from './useProtocolEdit'

export function useProtocolScope(editor: ProtocolEditor) {
  const { columns, protocols, extra, rules } = editor
  /** Conversions set to "chosen models" that no model uses yet: kept while the form is open. */
  const opened = ref(new Set<string>())
  const state = (): ScopeState => ({ protocols: protocols.value, extra: extra.value, rules: rules.value })
  const scopeOf = (c: ProtocolColumn): Scope => scopeIn(columns.value, state(), c, opened.value)
  /** The conversions open, in the server's order, and those that can still be added. */
  const conversions = computed(() => columns.value.cross.filter(c => scopeOf(c) !== 'off'))
  const addable = computed(() => columns.value.cross.filter(c => scopeOf(c) === 'off'))

  function commit(next: ScopeState) {
    editor.setOwn(next.protocols)
    extra.value = next.extra
    rules.value = next.rules
  }
  function setScope(c: ProtocolColumn, scope: Scope) {
    const keep = new Set(opened.value)
    if (scope === 'some') keep.add(c.key)
    else keep.delete(c.key)
    opened.value = keep
    commit(withScope(columns.value, state(), c, scope))
  }
  const models = (c: ProtocolColumn) => modelsServed(state(), c)
  const setModels = (c: ProtocolColumn, list: readonly string[]) => commit(withServedModels(columns.value, state(), c, list))

  return { scopeOf, conversions, addable, setScope, models, setModels }
}

export type ProtocolScope = ReturnType<typeof useProtocolScope>

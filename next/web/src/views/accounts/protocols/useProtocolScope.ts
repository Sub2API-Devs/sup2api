// The merged protocol card's state over the protocol editor (prototype): the
// scope of each protocol, the columns of the model matrix, and the edits,
// written back into the editor's three fields.
import { computed, ref } from 'vue'
import { withoutModels, type ProtocolColumn } from './protocolBinding'
import { baseProtocols, scopeOf as scopeIn, servedCount, shownColumns, withCell, withScope, type Scope, type ScopeState } from './protocolScope'
import type { ProtocolEditor } from './useProtocolEdit'

export function useProtocolScope(editor: ProtocolEditor, models: () => readonly string[]) {
  const { columns, protocols, extra, rules } = editor
  /** Conversions set to "chosen models" that no model uses yet: kept open while the form is. */
  const opened = ref(new Set<string>())
  const state = (): ScopeState => ({ protocols: protocols.value, extra: extra.value, rules: rules.value })
  const base = computed(() => baseProtocols(columns.value, state()))
  const shown = computed(() => shownColumns(columns.value, state(), opened.value))

  const scopeOf = (c: ProtocolColumn): Scope => scopeIn(columns.value, state(), c, opened.value)
  const served = (c: ProtocolColumn) => servedCount(models(), state(), base.value, c)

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
  const toggle = (model: string, c: ProtocolColumn) => commit(withCell(columns.value, state(), model, c))
  const reset = (list: readonly string[]) => (rules.value = withoutModels(rules.value, list))

  return { base, shown, scopeOf, served, setScope, toggle, reset }
}

export type ProtocolScope = ReturnType<typeof useProtocolScope>

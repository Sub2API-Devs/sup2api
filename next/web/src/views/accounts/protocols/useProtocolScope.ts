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
  /** A conversion carrying something else than its upstream protocol (images through Responses): the account gains a capability. */
  const extends_ = (c: ProtocolColumn) => { const n = targetOf(c); return !!n && !!c.domain && !!n.domain && c.domain !== n.domain }
  /** Everything converted into a native protocol. */
  const into = (native: ProtocolColumn) => columns.value.cross.filter(c => targetOf(c) === native)
  /** The conversions listed under a native protocol: those of its own kind. */
  const sourcesOf = (native: ProtocolColumn) => into(native).filter(c => !extends_(c))
  /** Capabilities served through a native protocol, listed beside the native ones. */
  const capabilities = computed(() => columns.value.cross.filter(extends_))
  /** Conversions whose upstream protocol is no native protocol of the type. */
  const orphans = computed(() => columns.value.cross.filter(c => !targetOf(c)))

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

  return { listed, scopeOf, served, targetOf, sourcesOf, capabilities, orphans, setScope, setModels }
}

export type ProtocolScope = ReturnType<typeof useProtocolScope>

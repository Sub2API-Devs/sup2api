// State of the protocol editor: the protocol card of the account editor
// (DESIGN-2026-12-05-PROTOCOL-FLOW) and the protocol fields of the bulk edit
// (design #25 §UB.1.3). It holds the three saved fields: the own protocols
// the account opens (all / chosen), the extra protocols it opens through a
// conversion, and the protocols of chosen models; with the checks and the
// summary of them and the card's JSON view (useFlowText). The rules and
// checks themselves are in protocolBinding.
import { computed, ref, watch, type Ref } from 'vue'
import type { Account, AccountType } from '@/api/types'
import {
  bindingIssues, bindingSummary, conversionInUse, defaultProtocols, modelProtocolRules, protocolColumns,
  rulesByModel, sameProtocols, staleExtras, suggestedExtras, toggleColumn, type ModelRules, type ProtocolBinding, type ProtocolColumn, type ProtocolColumns, type TypeProtocols
} from './protocolBinding'
import type { ScopeState } from './protocolScope'
import { learnProtocolLabels } from './protocolLabels'
import { useFlowText } from './useFlowText'

export type { ProtocolView } from './useFlowText'

export type ProtocolMode = 'all' | 'custom'
type Saved = Pick<Account, 'protocols' | 'model_protocols' | 'extra_protocols'> | null | undefined

/** The own protocols the account opens: every one (null), or those chosen. */
function useOwnProtocols(columns: Readonly<Ref<ProtocolColumns>>) {
  const mode = ref<ProtocolMode>('all')
  /** The own protocols ticked under "chosen"; kept while the mode is "all", null until it was ever chosen. */
  const chosen = ref<string[] | null>(null)
  const protocols = computed(() => (mode.value === 'all' ? null : (chosen.value ?? [])))
  const editChosen = (f: (ids: string[]) => string[]) => {
    if (mode.value === 'custom') chosen.value = f(chosen.value ?? [])
  }
  /** Sets the own protocols open: null for every one (and those the type adds later). */
  function setOwn(ids: string[] | null) {
    mode.value = ids === null ? 'all' : 'custom'
    if (ids !== null) chosen.value = [...ids]
  }
  return {
    mode, protocols, setOwn,
    /** "All" keeps what was ticked; "chosen" starts from every own protocol. */
    setMode: (next: ProtocolMode) => {
      if (next === 'custom') chosen.value ??= columns.value.own.flatMap(c => c.ids)
      mode.value = next
    },
    toggleOwn: (c: ProtocolColumn) => editChosen(ids => toggleColumn(ids, c)),
    /** Drops a chosen id that is no own protocol of the type (it has no row to untick). */
    removeOwn: (protocol: string) => editChosen(ids => ids.filter(id => id !== protocol)),
    /** Loads a saved value, forgetting what was chosen before. */
    loadOwn: (ids: string[] | null) => {
      chosen.value = null
      setOwn(ids)
    }
  }
}

/** The extra protocols the account opens for every model without a rule, and the plugin's suggestion of them. */
function useExtraProtocols(accountType: () => TypeProtocols, columns: Readonly<Ref<ProtocolColumns>>) {
  const extra = ref<string[]>([])
  /** How many of them a new account was given because the plugin suggests them; 0 for a saved account. */
  const prefilled = ref(0)
  const suggested = computed(() => suggestedExtras(accountType()))
  const resetExtraToSuggested = () => { extra.value = [...suggested.value] }
  return {
    extra, prefilled, resetExtraToSuggested,
    /** Ticked, but no conversion serves them now. */
    staleExtra: computed(() => staleExtras(extra.value, columns.value)),
    /** Whether the ticks differ from what the plugin suggests (stale ones aside: resetting drops them); never for a type whose plugin suggests nothing. */
    extraDiffers: computed(() => suggested.value.length > 0 && !sameProtocols(extra.value, suggested.value)),
    /** Drops a ticked id no conversion serves now (it has no row to untick). */
    removeExtra: (protocol: string) => {
      extra.value = extra.value.filter(id => id !== protocol)
    },
    /** Loads the saved ticks, or (null) those the plugin suggests for a new account. */
    loadExtra: (saved: string[] | null) => {
      prefilled.value = saved ? 0 : suggested.value.length
      extra.value = [...(saved ?? suggested.value)]
    },
    /** After a new account's type changed to one with the same protocols: ticks as the previous type suggested follow the new suggestion, changed ones stay and are no longer the plugin's. */
    followSuggestion: (previous: TypeProtocols) => {
      const untouched = sameProtocols(extra.value, suggestedExtras(previous))
      if (untouched) resetExtraToSuggested()
      prefilled.value = untouched ? suggested.value.length : 0
    }
  }
}

/** The checks, the summary and the saved form of the state. */
function bindingViews(accountType: () => TypeProtocols, columns: Readonly<Ref<ProtocolColumns>>, state: () => ScopeState) {
  return {
    defaults: computed(() => defaultProtocols(columns.value, state().protocols, state().extra)),
    /** Nothing is checked (or saved) for an account whose type is gone: its protocols are unknown. */
    issues: computed(() => (accountType() ? bindingIssues(state().protocols, state().rules, columns.value, state().extra) : [])),
    summary: computed(() => bindingSummary(state().protocols, state().rules, columns.value, state().extra)),
    conversionUsed: computed(() => conversionInUse(state().rules, columns.value, state().extra)),
    /** The three account fields as they are saved. */
    binding: (): ProtocolBinding => {
      const s = state()
      return { protocols: s.protocols && [...s.protocols], extra_protocols: [...s.extra], model_protocols: modelProtocolRules(s.rules, columns.value) }
    }
  }
}

/**
 * @param accountType the type whose declared and selectable protocols give the columns
 * @param models the account's model list, which the card and its JSON view name models from
 */
export function useProtocolEdit(accountType: () => AccountType | null | undefined, models: () => readonly string[] = () => []) {
  const columns = computed(() => protocolColumns(accountType()))
  // The names the server gives the protocols a conversion serves (a plugin's protocol has no other).
  watch(accountType, at => learnProtocolLabels(at?.selectable_protocols), { immediate: true })
  const { loadOwn, ...own } = useOwnProtocols(columns)
  const { loadExtra, ...extras } = useExtraProtocols(accountType, columns)
  const rules = ref<ModelRules>({})
  const state = (): ScopeState => ({ protocols: own.protocols.value, extra: extras.extra.value, rules: rules.value })
  function setState(s: ScopeState) {
    own.setOwn(s.protocols)
    extras.extra.value = s.extra
    rules.value = s.rules
  }
  const { resetView, ...flow } = useFlowText({ columns, models, state, setState })

  /**
   * Loads an account's fields, or the defaults of a new one: every declared
   * protocol, and the extra ones the plugin suggests. The suggestion is the
   * form's alone (an account created without the field opens none), and is
   * never applied to a saved account.
   */
  function setSaved(a?: Saved) {
    loadOwn(a?.protocols ?? null)
    loadExtra(a ? (a.extra_protocols ?? []) : null)
    rules.value = rulesByModel(a?.model_protocols)
    resetView()
  }

  return { columns, models: computed(models), rules, state, setState, setSaved, ...own, ...extras, ...bindingViews(accountType, columns, state), ...flow }
}

export type ProtocolEditor = ReturnType<typeof useProtocolEdit>

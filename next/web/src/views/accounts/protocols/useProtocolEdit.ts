// State of the protocol cards of the account editor and of the bulk edit
// (DESIGN-2026-11-17-PROTOCOL-BINDING §5.1; design #25 §UB.1.3): the declared
// protocols the account opens (all / chosen), the extra protocols it opens
// through a conversion, the protocols of chosen models, and the JSON view of
// the three, written by exit (flowJSON). The rules and checks themselves are
// in protocolBinding.
import { computed, ref, watch } from 'vue'
import type { Account, AccountType } from '@/api/types'
import {
  bindingIssues, bindingSummary, conversionInUse, defaultProtocols, modelProtocolRules, protocolColumns,
  rulesByModel, sameProtocols, staleExtras, suggestedExtras, toggleColumn, type ModelRules, type ProtocolBinding, type ProtocolColumn, type TypeProtocols
} from './protocolBinding'
import { flowText, fromFlow, isFlowProblem, parseFlow, toFlow, type FlowProblem } from './flowJSON'
import type { ScopeState } from './protocolScope'
import { learnProtocolLabels } from './protocolLabels'

export type ProtocolMode = 'all' | 'custom'
export type RulesView = 'visual' | 'json'

/**
 * @param accountType the type whose declared and selectable protocols give the columns
 * @param models the account's model list, which the JSON view names models from
 */
export function useProtocolEdit(accountType: () => AccountType | null | undefined, models: () => readonly string[] = () => []) {
  const columns = computed(() => protocolColumns(accountType()))
  // The names the server gives the protocols a conversion serves (a plugin's protocol has no other).
  watch(accountType, at => learnProtocolLabels(at?.selectable_protocols), { immediate: true })

  const mode = ref<ProtocolMode>('all')
  /** The own protocols ticked under "chosen"; kept while the mode is "all", null until it was ever chosen. */
  const chosen = ref<string[] | null>(null)
  const rules = ref<ModelRules>({})
  /** The extra protocols ticked: for every model without a rule. */
  const extra = ref<string[]>([])
  /** How many of them a new account was given because the plugin suggests them; 0 for a saved account. */
  const prefilled = ref(0)

  const protocols = computed(() => (mode.value === 'all' ? null : (chosen.value ?? [])))
  const defaults = computed(() => defaultProtocols(columns.value, protocols.value, extra.value))
  /** Nothing is checked (or saved) for an account whose type is gone: its protocols are unknown. */
  const issues = computed(() => (accountType() ? bindingIssues(protocols.value, rules.value, columns.value, extra.value) : []))
  const summary = computed(() => bindingSummary(protocols.value, rules.value, columns.value, extra.value))
  const conversionUsed = computed(() => conversionInUse(rules.value, columns.value, extra.value))
  const suggested = computed(() => suggestedExtras(accountType()))
  /** Ticked, but no conversion serves them now. */
  const staleExtra = computed(() => staleExtras(extra.value, columns.value))
  /** Whether the ticks differ from what the plugin suggests (stale ones aside: resetting drops them); never for a type whose plugin suggests nothing. */
  const extraDiffers = computed(() => suggested.value.length > 0 && !sameProtocols(extra.value, suggested.value))

  /** The three account fields as they are saved. */
  const binding = (): ProtocolBinding => ({ protocols: protocols.value && [...protocols.value], extra_protocols: [...extra.value], model_protocols: modelProtocolRules(rules.value, columns.value) })

  // ---------------------------------------------------------------- views of the protocols

  const view = ref<RulesView>('visual')
  const text = ref('')
  const textProblem = ref<FlowProblem | null>(null)
  const state = (): ScopeState => ({ protocols: protocols.value, extra: extra.value, rules: rules.value })
  const currentText = () => flowText(toFlow(columns.value, state(), models()))

  /**
   * Parses the JSON view (flowJSON) back into the state; false (and a
   * problem) when it cannot. A text left as it was shown changes nothing:
   * the state is not rewritten in the flow's terms only for being viewed.
   */
  function syncText(): boolean {
    if (text.value === currentText()) {
      textProblem.value = null
      return true
    }
    const doc = parseFlow(text.value)
    const parsed = isFlowProblem(doc) ? doc : fromFlow(columns.value, doc, state(), models())
    textProblem.value = isFlowProblem(parsed) ? parsed : null
    if (!isFlowProblem(parsed)) setState(parsed)
    return !textProblem.value
  }

  function setState(s: ScopeState) {
    setOwn(s.protocols)
    extra.value = s.extra
    rules.value = s.rules
  }

  /** Switches the view; the JSON view is left only once its text parses. */
  function setView(next: RulesView) {
    if (next === view.value || (view.value === 'json' && !syncText())) return
    if (next === 'json') text.value = currentText()
    view.value = next
  }

  // The JSON view holds the flow: what the protocol card changes while it is open is written into its text
  // (a text that parsed is rewritten in the flow's form). A text that did not parse is kept for the user to correct,
  // and replaces the state once it does.
  watch([protocols, extra, rules], () => view.value === 'json' && !textProblem.value && (text.value = currentText()), { flush: 'sync' })

  /** Commits the JSON view before a save; false when its text is invalid. */
  const commitPending = () => view.value !== 'json' || syncText()

  // ---------------------------------------------------------------- load and edit

  /**
   * Loads an account's fields, or the defaults of a new one: every declared
   * protocol, and the extra ones the plugin suggests. The suggestion is the
   * form's alone (an account created without the field opens none), and is
   * never applied to a saved account.
   */
  function setSaved(a?: Pick<Account, 'protocols' | 'model_protocols' | 'extra_protocols'> | null) {
    chosen.value = null
    prefilled.value = a ? 0 : suggested.value.length
    setState({ protocols: a?.protocols ?? null, extra: a ? [...(a.extra_protocols ?? [])] : [...suggested.value], rules: rulesByModel(a?.model_protocols) })
    textProblem.value = null
    view.value = 'visual'
  }

  /** "All" keeps what was ticked; "chosen" starts from every own protocol. */
  function setMode(next: ProtocolMode) {
    if (next === 'custom') chosen.value ??= columns.value.own.flatMap(c => c.ids)
    mode.value = next
  }

  function toggleOwn(c: ProtocolColumn) {
    if (mode.value === 'custom') chosen.value = toggleColumn(chosen.value ?? [], c)
  }

  /** Drops a chosen id that is no own protocol of the type (it has no row to untick). */
  function removeOwn(protocol: string) {
    if (mode.value === 'custom') chosen.value = (chosen.value ?? []).filter(id => id !== protocol)
  }

  /** Sets the own protocols open: null for every one (and those the type adds later). */
  function setOwn(ids: string[] | null) {
    mode.value = ids === null ? 'all' : 'custom'
    if (ids !== null) chosen.value = [...ids]
  }

  function toggleExtra(c: ProtocolColumn) {
    extra.value = toggleColumn(extra.value, c)
  }

  /** Drops a ticked id no conversion serves now (it has no row to untick). */
  function removeExtra(protocol: string) {
    extra.value = extra.value.filter(id => id !== protocol)
  }

  function resetExtraToSuggested() {
    extra.value = [...suggested.value]
  }

  /**
   * After the type of a new account changed to one offering the same
   * protocols: ticks left as the previous type suggested follow the new
   * type's suggestion; ticks the user changed stay, and are no longer
   * said to be the plugin's suggestion.
   */
  function followSuggestion(previous: TypeProtocols) {
    const untouched = sameProtocols(extra.value, suggestedExtras(previous))
    if (untouched) resetExtraToSuggested()
    prefilled.value = untouched ? suggested.value.length : 0
  }

  return {
    columns, mode, protocols, extra, prefilled, staleExtra, extraDiffers, rules, defaults, issues, summary, conversionUsed, view, text, textProblem,
    binding, setSaved, setMode, setOwn, toggleOwn, removeOwn, toggleExtra, removeExtra, resetExtraToSuggested, followSuggestion, setView, syncText, commitPending
  }
}

export type ProtocolEditor = ReturnType<typeof useProtocolEdit>

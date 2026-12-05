// State of the protocol cards of the account editor and of the bulk edit
// (DESIGN-2026-11-17-PROTOCOL-BINDING §5.1; design #25 §UB.1.3): the declared
// protocols the account opens (all / chosen), the extra protocols it opens
// through a conversion, the protocols of chosen models, and the JSON view of
// the three. The rules and checks themselves are in protocolBinding.
import { computed, ref, watch } from 'vue'
import { useViewport } from '@sub2api/ui'
import type { Account, AccountType } from '@/api/types'
import {
  bindingIssues, bindingJSON, bindingSummary, conversionInUse, defaultProtocols, modelProtocolRules, parseBinding, protocolColumns,
  rulesByModel, sameProtocols, staleExtras, suggestedExtras, toggleColumn, type BindingProblem, type ModelRules, type ProtocolBinding, type ProtocolColumn, type TypeProtocols
} from './protocolBinding'
import { learnProtocolLabels } from './protocolLabels'

export type ProtocolMode = 'all' | 'custom'
export type RulesView = 'matrix' | 'list' | 'json'

/**
 * @param accountType the type whose declared and selectable protocols give the columns
 * @param models the account's model list: the rows of the matrix
 */
export function useProtocolEdit(accountType: () => AccountType | null | undefined, models: () => readonly string[] = () => []) {
  const viewport = useViewport()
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

  // ---------------------------------------------------------------- views of the model rules

  /** The matrix needs rows and room: an account serving every model, or a phone, starts on the list. */
  const defaultView = (): RulesView => (models().length && !viewport.compact.value ? 'matrix' : 'list')
  const view = ref<RulesView>(defaultView())
  const text = ref('')
  const textProblem = ref<{ problem: BindingProblem; model?: string } | null>(null)

  function apply(b: ProtocolBinding) {
    mode.value = b.protocols === null ? 'all' : 'custom'
    if (b.protocols !== null) chosen.value = [...b.protocols]
    extra.value = [...b.extra_protocols]
    rules.value = rulesByModel(b.model_protocols)
  }

  /** Parses the JSON view back into the state; false (and a problem) when it cannot. */
  function syncText(): boolean {
    const parsed = parseBinding(text.value)
    textProblem.value = 'problem' in parsed ? parsed : null
    if (!('problem' in parsed)) apply(parsed)
    return !textProblem.value
  }

  /** Switches the view; the JSON view is left only once its text parses. */
  function setView(next: RulesView) {
    if (next === view.value || (view.value === 'json' && !syncText())) return
    if (next === 'json') text.value = bindingJSON(binding())
    view.value = next
  }

  // The JSON view holds the three fields: what the protocol cards above it change while it is open is written into its text
  // (a text that parsed is rewritten in the saved form). A text that did not parse is kept for the user to correct,
  // and replaces the state once it does.
  watch([protocols, extra, rules], () => view.value === 'json' && !textProblem.value && (text.value = bindingJSON(binding())), { flush: 'sync' })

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
    apply({ protocols: a?.protocols ?? null, extra_protocols: a ? (a.extra_protocols ?? []) : suggested.value, model_protocols: a?.model_protocols ?? [] })
    textProblem.value = null
    view.value = defaultView()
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

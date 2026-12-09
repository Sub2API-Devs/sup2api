// The extra protocols of an account (`extra_protocols`: protocols its type
// does not declare, opened through a conversion) as the list, the detail and
// the bulk edit need them beside the editor's own rules (protocolBinding). An extra protocol serves the models no entry of
// `model_protocols` covers; a model with an entry is served on the entry's
// protocols only. The server leaves a ticked protocol no model is served on
// out of served_protocols, so what the rules cover is worked out here, by
// the server's rule (account.protocolBinding.servedProtocols). Pure.
import type { Account, AccountType } from '@/api/types'
import { REST, rulesByModel } from './protocolBinding'

type ExtraAccount = Partial<Pick<Account, 'models' | 'extra_protocols' | 'model_protocols'>>
type ExtraType = Pick<AccountType, 'selectable_protocols'> | null | undefined

/**
 * How a ticked protocol stands: `open` (some model is served on it), `stale`
 * (no conversion serves it with the type now; kept, and served again once one
 * does) or `covered` (the model rules keep every model off it).
 */
export type ExtraStatus = 'open' | 'stale' | 'covered'

export interface ExtraState {
  protocol: string
  status: ExtraStatus
}

/** The state of each ticked protocol of an account, in their order. */
export function extraStates(a: ExtraAccount, at: ExtraType): ExtraState[] {
  const rules = rulesByModel(a.model_protocols)
  const listed = a.models ?? []
  const named = Object.keys(rules).filter(m => m !== REST && (!listed.length || listed.includes(m)))
  /** Whether the account has models no rule names: always without a model list. */
  const others = !listed.length || listed.some(m => !Object.hasOwn(rules, m))
  /** Some model is served on the protocol: one without a rule (by the tick, or by the rule of the other models), or one whose rule names it. */
  const served = (p: string) => (others && (rules[REST]?.includes(p) ?? true)) || named.some(m => rules[m].includes(p))
  const status = (p: string): ExtraStatus => (!at?.selectable_protocols?.some(s => s.protocol === p) ? 'stale' : served(p) ? 'open' : 'covered')
  return (a.extra_protocols ?? []).map(protocol => ({ protocol, status: status(protocol) }))
}

/** The ticked protocols of the accounts that no conversion serves now, each once. */
export function staleExtrasOf(accounts: readonly ExtraAccount[], at: ExtraType): string[] {
  return [...new Set(accounts.flatMap(a => extraStates(a, at)).filter(s => s.status === 'stale').map(s => s.protocol))]
}

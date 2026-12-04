// The extra protocols of an account (`extra_protocols`: protocols its type
// does not declare, opened through a conversion) as the list, the detail and
// the bulk edit show them. An extra protocol serves the models no entry of
// `model_protocols` covers; a model with an entry is served on the entry's
// protocols only. The server leaves a ticked protocol no model is served on
// out of served_protocols, so what the rules cover is worked out here, by
// the server's rule (account.protocolBinding.servedProtocols). Pure.
import type { Account, AccountType, SelectableProtocol } from '@/api/types'
import { platformMarks, REST, rulesByModel, type PlatformMark } from './protocolBinding'

type ExtraAccount = Partial<Pick<Account, 'models' | 'protocols' | 'extra_protocols' | 'model_protocols'>>
type ExtraType = Pick<AccountType, 'platforms' | 'endpoints' | 'selectable_protocols'> | null | undefined

/**
 * How a ticked protocol stands: `open` (some model is served on it), `stale`
 * (no conversion serves it with the type now; kept, and served again once one
 * does) or `covered` (the model rules keep every model off it).
 */
export type ExtraStatus = 'open' | 'stale' | 'covered'

export interface ExtraState {
  protocol: string
  status: ExtraStatus
  /** The type's entry of the protocol; none for a stale one. */
  option?: SelectableProtocol
  /** The tick itself serves the models without a rule (else only rules naming the protocol do). */
  byDefault: boolean
  /** Models of the account a rule keeps off the protocol. */
  overridden: number
}

/** The state of each ticked protocol of an account, in their order. */
export function extraStates(a: ExtraAccount, at: ExtraType): ExtraState[] {
  const rules = rulesByModel(a.model_protocols)
  const listed = a.models ?? []
  const named = Object.keys(rules).filter(m => m !== REST && (!listed.length || listed.includes(m)))
  /** Models of the list no rule names; without a list there are always some, and they cannot be counted. */
  const unnamed = listed.filter(m => !(m in rules)).length
  const others = !listed.length || unnamed > 0
  return (a.extra_protocols ?? []).map(protocol => {
    const option = at?.selectable_protocols?.find(s => s.protocol === protocol)
    const off = named.filter(m => !rules[m].includes(protocol)).length
    const restOff = !!rules[REST] && !rules[REST].includes(protocol)
    const byDefault = others && !rules[REST]
    const served = byDefault || (others && !restOff) || off < named.length
    return { protocol, option, status: !option ? 'stale' : served ? 'open' : 'covered', byDefault: !!option && byDefault, overridden: off + (restOff ? unnamed : 0) }
  })
}

/** The ticked protocols of the accounts that no conversion serves now, each once. */
export function staleExtras(accounts: readonly ExtraAccount[], at: ExtraType): string[] {
  return [...new Set(accounts.flatMap(a => extraStates(a, at)).filter(s => s.status === 'stale').map(s => s.protocol))]
}

/** A platform mark with the extra protocols open on it for every model without a rule. */
export type AccountMark = PlatformMark & { extras: ExtraState[] }

/**
 * The platforms an account serves (platformMarks) with its extra protocols
 * counted in: each one open for the models without a rule joins the converted
 * mark of its platform, beside the protocols rules turn on for their models.
 */
export function accountMarks(a: ExtraAccount, at: ExtraType): AccountMark[] {
  const marks: AccountMark[] = platformMarks(a, at).map(m => ({ ...m, extras: [] }))
  for (const s of extraStates(a, at)) {
    if (s.status !== 'open' || !s.byDefault) continue
    const platform = s.option!.family
    let mark = marks.find(m => m.converted && m.platform === platform)
    if (!mark) marks.push((mark = { platform, converted: true, columns: [], total: 0, models: [], extras: [] }))
    mark.extras.push(s)
  }
  return marks
}

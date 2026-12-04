// Bulk edit of account core properties: the PATCH body for one account from
// the ticked fields. Group changes are relative to the account's own groups
// (add / remove) or replace them; the session cap applies with its window. An
// account a change would leave as it is gets no request (null). The two
// protocol fields (DESIGN-2026-11-17-PROTOCOL-BINDING §4) replace the
// account's own; the extra protocols replace, add to or remove from the
// account's own as the groups do (the server takes the whole list).
import type { Account } from '@/api/types'
import { sameModelProtocols, sameProtocols, type ProtocolBinding } from './protocols/protocolBinding'
import { windowOf } from './spmWindow'

/** How a picked list changes each account's own: it replaces it, is added to it or is taken out of it. */
export type ListMode = 'replace' | 'add' | 'remove'
export type GroupMode = ListMode
/** The protocol fields that replace the account's own. */
type ReplacedProtocols = Pick<ProtocolBinding, 'protocols' | 'model_protocols'>
export type NumberField = 'priority' | 'weight' | 'max_concurrency' | 'rpm_limit' | 'tpm_limit' | 'spm_limit'
export type BulkFields = Record<NumberField, number | null> & {
  /** Window of spm_limit, applied with it; null = the default. */
  spm_window_seconds: number | null
  group_ids: number[]
  groupMode: GroupMode
  proxy_id: number | null
  auto_disable: boolean
  /** The protocols picked for extra_protocols, applied as `extrasMode` says. */
  extras: string[]
  extrasMode: ListMode
} & ReplacedProtocols
export type BulkFlags = Record<NumberField | 'groups' | 'proxy' | 'auto_disable' | 'extras' | keyof ReplacedProtocols, boolean>

/** [min, max] the core accepts (account input validation). */
export const BULK_LIMITS = {
  priority: [0, 1_000_000],
  weight: [1, 1000],
  max_concurrency: [0, 100_000],
  rpm_limit: [0, 10_000_000],
  tpm_limit: [0, 1_000_000_000_000],
  spm_limit: [0, 10_000_000]
} as const

/** Same ids, in any order. */
export const sameSet = <T>(a: readonly T[], b: readonly T[]) => a.length === b.length && a.every((x) => b.includes(x))

/** An account's list after the change: its own values keep their order, added ones follow. */
export function changedList<T>(current: readonly T[], picked: readonly T[], mode: ListMode): T[] {
  if (mode === 'add') return [...current, ...picked.filter((x) => !current.includes(x))]
  if (mode === 'remove') return current.filter((x) => !picked.includes(x))
  return [...picked]
}

export function buildBulkPatch(a: Account, v: BulkFields, on: BulkFlags): Record<string, unknown> | null {
  const body: Record<string, unknown> = {}
  const num = (key: NumberField, current: number | undefined) => {
    if (on[key] && v[key] !== null && Number(v[key]) !== current) body[key] = Number(v[key])
  }
  num('priority', a.priority ?? 0)
  num('weight', a.weight ?? 1)
  num('max_concurrency', a.max_concurrency ?? 0)
  num('tpm_limit', a.tpm_limit ?? 0)
  num('rpm_limit', a.rpm_limit ?? 0)
  num('spm_limit', a.spm_limit ?? 0)
  if (on.spm_limit && windowOf(v.spm_window_seconds) !== windowOf(a.spm_window_seconds)) body.spm_window_seconds = windowOf(v.spm_window_seconds)
  if (on.groups) {
    const current = a.group_ids ?? []
    const next = changedList(current, v.group_ids, v.groupMode)
    if (!sameSet(current, next)) body.group_ids = next
  }
  if (on.proxy && (a.proxy_id ?? null) !== v.proxy_id) body.proxy_id = v.proxy_id
  if (on.auto_disable && (a.auto_disable ?? true) !== v.auto_disable) body.auto_disable = v.auto_disable
  if (on.protocols && !sameProtocols(a.protocols, v.protocols)) body.protocols = v.protocols
  if (on.model_protocols && !sameModelProtocols(a.model_protocols, v.model_protocols)) body.model_protocols = v.model_protocols
  if (on.extras) {
    const current = a.extra_protocols ?? []
    const next = changedList(current, v.extras, v.extrasMode)
    if (!sameSet(current, next)) body.extra_protocols = next
  }
  return Object.keys(body).length ? body : null
}

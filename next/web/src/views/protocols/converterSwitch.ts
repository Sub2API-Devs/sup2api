// Switching the provider of a protocol's inbound converter (design #25
// §UB.2.3): the confirmation, which for a built-in protocol first asks the
// server what the replacement touches (dry_run), then the PUT.
import { api, isApiError } from '@sub2api/host'
import { confirm, toast } from '@sub2api/ui'
import type { ConverterImpact, ConverterSwitchRequest, ProtocolInfo } from '@/api/types'
import { lt } from '@/i18n'
import { notifyError } from '@/utils/errors'
import { currentProvider, switchKind, type SwitchKind } from './protocols'

type T = (key: string, named?: Record<string, unknown>) => string

/** What the confirmation names: the protocol and a provider's display name. */
export interface SwitchNames {
  protocol: string
  provider: (id: string) => string
}

/** The server refused: the protocol turned out to be built in, and replacing it was not confirmed. */
export const UNCONFIRMED = 'builtin_replace_unconfirmed'

const path = (protocol: string) => `/protocols/${encodeURIComponent(protocol)}/converters/inbound`

/** The body of the switch; only the replacement of a built-in converter carries the second confirmation. */
export const switchBody = (kind: SwitchKind, provider: string): ConverterSwitchRequest => (kind === 'builtin' ? { provider, confirm_builtin: true } : { provider })

/** What replacing the protocol's inbound converter touches; nothing changes. */
export async function switchImpact(protocol: string, provider: string): Promise<ConverterImpact> {
  const body: ConverterSwitchRequest = { provider, dry_run: true }
  return (await api.put<{ impact: ConverterImpact }>(path(protocol), body)).impact
}

/** The confirmation of replacing a built-in converter: who reads the traffic, and what it touches. */
export function builtinMessage(t: T, protocol: string, impact: ConverterImpact): string {
  const none = t('protocols.switch.none')
  return t('protocols.switch.builtinBody', {
    protocol,
    endpoints: impact.endpoints.join(', ') || none,
    types: impact.account_types.map((a) => `${lt(a.label) || a.type} (${a.accounts})`).join(', ') || none,
    n: impact.accounts
  })
}

async function confirmed(t: T, p: ProtocolInfo, to: string, kind: SwitchKind, names: SwitchNames): Promise<boolean> {
  const protocol = names.protocol
  if (kind === 'restore') return confirm({ message: t('protocols.switch.restore', { owner: names.provider(to), protocol }) })
  if (kind === 'switch') {
    // Nobody provides the side now (its owner is gone and no choice stands): there is no "from" to name.
    const from = currentProvider(p)
    const message = from ? t('protocols.switch.confirm', { protocol, from: names.provider(from), to: names.provider(to) }) : t('protocols.switch.confirmFirst', { protocol, to: names.provider(to) })
    return confirm({ message })
  }
  const impact = await switchImpact(p.protocol, to)
  return confirm({ title: t('protocols.switch.builtinTitle'), message: builtinMessage(t, protocol, impact), danger: true, confirmText: t('protocols.switch.builtinConfirm') })
}

/**
 * Asks, then switches the inbound side of p to a provider. Answers 'done'
 * after the switch, 'stale' when the server's view of the protocol differs
 * (the caller reloads and the administrator confirms again), and 'none'
 * when nothing was asked of the server or it failed (the error is shown).
 */
export async function switchInbound(t: T, p: ProtocolInfo, to: string, names: SwitchNames): Promise<'done' | 'stale' | 'none'> {
  const kind = switchKind(p, to)
  try {
    if (!(await confirmed(t, p, to, kind, names))) return 'none'
    await api.put<ProtocolInfo>(path(p.protocol), switchBody(kind, to))
    toast(t('protocols.switch.done'), 'success')
    return 'done'
  } catch (e) {
    if (isApiError(e) && e.status === 409 && e.code === UNCONFIRMED) {
      toast(t('protocols.switch.stale'), 'warning')
      return 'stale'
    }
    notifyError(e)
    return 'none'
  }
}

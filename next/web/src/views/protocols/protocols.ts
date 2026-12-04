// The protocols and conversion page (design #25 §UB.2): what the list, the
// drawer and the switch read off a protocol of GET /protocols. Nothing here
// asks the server.
import type { ConverterCandidate, ConverterState, ProtocolEvent, ProtocolInfo } from '@/api/types'

/** The provider id of the core's built-in converters. */
export const CORE = 'core'

/** The drawer's tabs, the first one the default (?tab=). */
export const DRAWER_TABS = ['converters', 'accounts', 'events'] as const
export type DrawerTab = (typeof DRAWER_TABS)[number]

/** The tab an address names, the default for anything else. */
export const drawerTab = (raw: unknown): DrawerTab => DRAWER_TABS.find((x) => x === raw) ?? DRAWER_TABS[0]

/** The candidates of a side that are not in force. */
export const inactiveCount = (side: { candidates: ConverterCandidate[] }) => side.candidates.filter((c) => c.state === 'inactive').length

/** The accounts opening the protocol through a conversion. */
export const openingAccounts = (p: ProtocolInfo) => p.accounts.extra + p.accounts.model_rule

/** Nobody parses the protocol now, and an administrator can hand it to a candidate. */
export const activatable = (p: ProtocolInfo) => !p.inbound.active && p.inbound.candidates.some((c) => c.can_activate)

/** A plugin's converter is in force on the inbound side: its health counts. */
export const pluginServes = (p: ProtocolInfo) => !!p.inbound.active && p.inbound.active.provider !== CORE

/** The protocol wants an administrator's eye ("only those needing attention"). */
export function needsAttention(p: ProtocolInfo): boolean {
  return (
    !p.inbound.active ||
    p.inbound.active.state === 'replaced' ||
    inactiveCount(p.inbound) + inactiveCount(p.outbound) > 0 ||
    p.accounts.stale > 0 ||
    p.warnings.length > 0
  )
}

/** A protocol matches the search box (its id or its name) and the platform filter. */
export function matches(p: ProtocolInfo, name: string, q: string, platform: string | null): boolean {
  if (platform && p.platform !== platform) return false
  const kw = q.trim().toLowerCase()
  return !kw || p.protocol.toLowerCase().includes(kw) || name.toLowerCase().includes(kw)
}

/** A provider the inbound side can be handed to, as the drawer lists it. */
export interface InboundOption {
  provider: string
  version: string
  /** 'none': the owner, giving no converter of the side now. */
  state: ConverterState | 'none'
  reason: string
  /** The side may be switched to it. */
  selectable: boolean
}

/**
 * The providers of the inbound side: the one in force, then the candidates,
 * then the owner when it is neither (shown, not selectable: it has no
 * converter to switch to), each once.
 */
export function inboundOptions(p: ProtocolInfo): InboundOption[] {
  const { active, candidates } = p.inbound
  const out: InboundOption[] = []
  if (active) out.push({ provider: active.provider, version: active.version, state: active.state, reason: '', selectable: true })
  for (const c of candidates) {
    if (out.some((o) => o.provider === c.provider)) continue
    out.push({ provider: c.provider, version: c.version, state: 'inactive', reason: c.reason ?? '', selectable: !!c.can_activate })
  }
  // The owner giving no converter of the side is listed for the record only:
  // the server switches a side to a provider that has a converter of it.
  if (p.owner && !out.some((o) => o.provider === p.owner)) {
    out.push({ provider: p.owner, version: '', state: 'none', reason: '', selectable: false })
  }
  return out
}

/** The provider the inbound side is with now: the one in force, else the administrators' choice. */
export const currentProvider = (p: ProtocolInfo) => p.inbound.active?.provider ?? p.inbound.choice.provider

/**
 * What switching the inbound side to a provider is: giving it back to the
 * owner, replacing a built-in converter (confirmed twice, design §D.3), or
 * any other switch.
 */
export type SwitchKind = 'restore' | 'builtin' | 'switch'

export function switchKind(p: ProtocolInfo, to: string): SwitchKind {
  if (to === p.owner) return 'restore'
  return p.owner === CORE ? 'builtin' : 'switch'
}

/** The latest automatic revert of each protocol among events, newest first. */
export function reverts(events: ProtocolEvent[]): ProtocolEvent[] {
  const seen = new Set<string>()
  return events
    .filter((e) => e.action === 'revert')
    .sort((a, b) => b.id - a.id)
    .filter((e) => !seen.has(e.protocol) && !!seen.add(e.protocol))
}

/** How far back the page looks for reverts to tell about. */
export const REVERT_WINDOW_MS = 7 * 24 * 3600 * 1000

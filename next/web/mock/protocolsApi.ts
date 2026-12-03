// Mock handlers: the protocols and conversion page (GET /protocols, its
// matrix, the accounts opening a protocol, the converter events) and the
// switch of a protocol's inbound converter. The converters and their state
// are in protocols.ts; this file counts the accounts.
import type { ConverterImpact, ProtocolAccount } from '../src/api/types'
import { fail, on, paginate, type MockRequest } from './router'
import { caller, hasPerm } from './core'
import { accounts, typeOutOf } from './accounts'
import { invalid } from './common'
import { catalog, catalogEntry, endpointId, protocolEvents, protocolInfo, protocolMatrix, switchInbound, switchRefusal } from './protocols'

const denied = (req: MockRequest, permission: string) =>
  hasPerm(caller(req), permission) ? null : fail(403, 'permission_denied', `${permission} is required`, { permission })

type Side = 'inbound' | 'outbound'

/** How an account stands to a protocol on a side: opening it through a conversion (inbound), or of a type declaring it (outbound). */
function accountOn(a: any, protocol: string, side: Side): ProtocolAccount | null {
  const at = a.orphaned ? undefined : typeOutOf(a)
  if (!at) return null
  const row = { id: a.id, name: a.name, plugin_key: a.plugin_key, type: a.type, type_label: at.label }
  const declared = at.declared_protocols.some((d) => d.protocol === protocol)
  if (side === 'outbound') return declared ? { ...row, source: 'declared', models: null, stale: false } : null
  if (declared) return null
  if (a.extra_protocols?.includes(protocol)) return { ...row, source: 'extra', models: null, stale: !at.selectable_protocols.some((s) => s.protocol === protocol) }
  const models = (a.model_protocols ?? []).filter((r: any) => r.protocols.includes(protocol)).flatMap((r: any) => r.models).length
  return models ? { ...row, source: 'model_rule', models, stale: false } : null
}

const accountsOn = (protocol: string, side: Side) => accounts.map((a) => accountOn(a, protocol, side)).filter((a): a is ProtocolAccount => !!a)

function counts(protocol: string) {
  const rows = accountsOn(protocol, 'inbound')
  return { extra: rows.filter((a) => a.source === 'extra').length, model_rule: rows.filter((a) => a.source === 'model_rule').length, stale: rows.filter((a) => a.stale).length }
}

/** What replacing the inbound converter of a protocol touches: its endpoints (ids) and the accounts opening it, by account type. */
export function converterImpact(protocol: string): ConverterImpact {
  const rows = accountsOn(protocol, 'inbound')
  const types = new Map<string, ConverterImpact['account_types'][number]>()
  for (const a of rows) {
    const key = `${a.plugin_key}/${a.type}`
    const t = types.get(key) ?? { plugin_key: a.plugin_key, type: a.type, label: a.type_label ?? a.type, accounts: 0 }
    types.set(key, { ...t, accounts: t.accounts + 1 })
  }
  const endpoints = catalogEntry(protocol)?.platform.endpoints.filter((e) => e.protocol === protocol).map((e) => endpointId(e.path)) ?? []
  return { endpoints, accounts: rows.length, account_types: [...types.values()] }
}

const unknown = (protocol: string) => fail(404, 'not_found', `protocol ${protocol} not found`)

on('GET', '/protocols', (req) => denied(req, 'plugin:read') ?? { protocols: catalog().map((e) => protocolInfo(e, counts(e.protocol))) })
on('GET', '/protocols/matrix', (req) => denied(req, 'plugin:read') ?? protocolMatrix())

// Every protocol's events without ?protocol; ?since keeps the later ones.
on('GET', '/protocols/events', (req) => {
  const { protocol, since } = req.query
  return denied(req, 'plugin:read') ?? { items: protocolEvents.filter((e) => (!protocol || e.protocol === protocol) && (!since || e.at > since)) }
})

on('GET', '/protocols/:protocol/accounts', (req) => {
  const refused = denied(req, 'account:read')
  if (refused) return refused
  if (!catalogEntry(req.params.protocol)) return unknown(req.params.protocol)
  const rows = accountsOn(req.params.protocol, req.query.side === 'outbound' ? 'outbound' : 'inbound').filter((a) => req.query.stale !== 'true' || a.stale)
  const page = paginate(rows, req.query)
  return { items: page.data, total: page.page.total }
})

on('PUT', '/protocols/:protocol/converters/inbound', (req) => {
  const refused = denied(req, 'plugin:manage')
  if (refused) return refused
  const e = catalogEntry(req.params.protocol)
  if (!e) return unknown(req.params.protocol)
  const { provider, confirm_builtin, dry_run } = req.body || {}
  // A dry run only tells what the switch would touch.
  if (dry_run) return { impact: converterImpact(e.protocol) }
  const why = switchRefusal(e, provider, !!confirm_builtin)
  if (why === 'unknown_provider') return invalid('provider', 'no converter of this provider serves the protocol', 'not_found')
  if (why) return fail(409, why, 'replacing the converter of a built-in protocol must be confirmed (confirm_builtin)')
  switchInbound(e, provider, caller(req).email)
  return protocolInfo(e, counts(e.protocol))
})

// Mock of the protocol binding (docs/DESIGN-2026-11-17-PROTOCOL-BINDING.md):
// what an account type serves (the protocols it declares, those a conversion
// serves, count_tokens estimated locally), what an account and a group serve
// with their `protocols` / `extra_protocols` / `model_protocols`, and the
// field errors of the three. The rules, the field paths and the error codes
// mirror the core's (CONTRACTS §110.3, §110.6, §110.7); model ids are not
// checked and the grades are made up.
//
// The second half is the conversion model (protocol version 3): an account
// type declares the protocols it speaks, a converter serves each side of a
// protocol (the core's, or a plugin's), and an account opens protocols its
// type does not declare in `extra_protocols`. The routes are in
// protocolsApi.ts.
import type {
  AccountServedProtocol as Served,
  AccountTypeEndpoint as TypeEndpoint,
  ConverterCandidate,
  ConverterChoice,
  ConverterWarning,
  DeclaredProtocol,
  ModelProtocolRule as Rule,
  ProtocolEvent,
  ProtocolInfo,
  ProtocolMatrix,
  SelectableProtocol,
  ServedVia
} from '../src/api/types'
import { COUNT_TOKENS_FAMILY, REST } from '../src/views/accounts/protocols/protocolBinding'
import { activePlatforms, type MockPlatform } from './platforms'
import { now } from './router'

/** Protocols the core converts between. */
const TEXT = ['anthropic.messages', 'openai.chat', 'openai.responses', 'gemini.generate', 'gemini.stream_generate']

/** What each built-in protocol carries (core/protocol_info.go); a plugin's is chat. */
const DOMAINS: Record<string, string> = {
  'openai.responses_ws': 'chat',
  'openai.embeddings': 'embeddings',
  'gemini.embed': 'embeddings',
  'gemini.batch_embed': 'embeddings',
  'openai.images': 'images',
  'openai.images_edit': 'images',
  'anthropic.count_tokens': 'count_tokens',
  'gemini.count_tokens': 'count_tokens'
}
export const domainOf = (protocol: string) => DOMAINS[protocol] ?? 'chat'

/** The core's converter sides beyond the text ones (#26): WebSocket Responses, embeddings and images; some have an inbound side only. */
const CORE_SIDES: Record<Side, string[]> = {
  inbound: [...TEXT, 'openai.responses_ws', 'openai.embeddings', 'gemini.embed', 'gemini.batch_embed', 'openai.images', 'openai.images_edit'],
  outbound: [...TEXT, 'openai.embeddings', 'gemini.batch_embed']
}
/** Upstreams that answer with an image. */
const IMAGE_OUTPUT = ['openai.responses', 'gemini.generate', 'gemini.stream_generate']
/** A client protocol converts to an upstream one: the same task, an image request only to an upstream answering with images, never within one API. */
export function pairs(client: string, upstream: string): boolean {
  if (client === upstream || (client.startsWith('gemini.') && upstream.startsWith('gemini.') && domainOf(client) === domainOf(upstream))) return false
  if (domainOf(client) === 'images') return IMAGE_OUTPUT.includes(upstream)
  return domainOf(client) === domainOf(upstream) && domainOf(client) !== 'count_tokens'
}

/**
 * The endpoints of GET /account-types for a type supporting `supports`:
 * `subset` (protocols) narrows what it declares; the other text endpoints,
 * of its platforms and of the others, are converted to the first one it
 * declares, and their count_tokens estimated.
 */
export function typeEndpoints(supports: string[], subset?: string[]): TypeEndpoint[] {
  const all = activePlatforms().flatMap((p) => p.endpoints.map((e) => ({ method: e.method, path: e.path, protocol: e.protocol, platform: p.id })))
  const native = all.filter((e) => supports.includes(e.platform) && (!subset || subset.includes(e.protocol)))
  const out: TypeEndpoint[] = native.map((e) => ({ ...e, native: true, grade: 'native' }))
  const declared = new Set(native.map((e) => e.protocol))
  for (const e of all) {
    const target = native.find((n) => CORE_SIDES.outbound.includes(n.protocol) && pairs(e.protocol, n.protocol))?.protocol
    if (declared.has(e.protocol) || !target || !CORE_SIDES.inbound.includes(e.protocol)) continue
    out.push({ ...e, native: false, grade: supports.includes(e.platform) ? 'good' : 'fair', via: [e.protocol, target] })
  }
  const served = new Set(out.map((e) => e.protocol))
  for (const e of all) if (!served.has(e.protocol) && served.has(COUNT_TOKENS_FAMILY[e.protocol])) out.push({ ...e, native: false, grade: 'local' })
  return out.sort((a, b) => Number(b.native) - Number(a.native) || a.platform.localeCompare(b.platform) || a.path.localeCompare(b.path))
}

interface Binding {
  /** The account's model list; empty = every model. */
  models?: string[]
  protocols?: string[] | null
  extra_protocols?: string[]
  model_protocols?: Rule[]
}
type TypeView = { platforms: Array<{ id: string }>; endpoints: TypeEndpoint[]; declared_protocols?: DeclaredProtocol[]; selectable_protocols?: SelectableProtocol[] }

/** The protocols of a type, each once, with how the type serves it: it declares the protocol, or a conversion serves it. */
function typeProtocols(at: TypeView): Array<TypeEndpoint & { how: ServedVia }> {
  const seen = new Set<string>()
  return at.endpoints
    .filter((e) => !seen.has(e.protocol) && !!seen.add(e.protocol))
    .map((e) => ({ ...e, how: e.native ? 'native' : 'converted' }))
}

/** The protocols an account can be bound to: no count_tokens, no local estimate. */
const bindable = (at: TypeView) => typeProtocols(at).filter((e) => !(e.protocol in COUNT_TOKENS_FAMILY) && e.grade !== 'local')

/**
 * The models an account serves on a protocol of its type: null when it
 * serves on it the models no rule names (it has some: no model list, or one
 * with a model without a rule), else the models with a rule it serves on it;
 * undefined when it serves none. A count_tokens protocol follows its family.
 */
function modelsOn(a: Binding, protocol: string, own: boolean): string[] | null | undefined {
  const p = COUNT_TOKENS_FAMILY[protocol] ?? protocol
  const rules = a.model_protocols ?? []
  const named = new Map(rules.filter((r) => !r.models.includes(REST)).flatMap((r) => r.models.map((m): [string, string[]] => [m, r.protocols])))
  /** Whether a model with these rule protocols (undefined: no rule) is served on the protocol; one without a rule also on a ticked extra protocol. */
  const serves = (listed?: string[]) => (listed ? listed.includes(p) : own || !!a.extra_protocols?.includes(p)) && (!own || !a.protocols || a.protocols.includes(p))
  const others = !a.models?.length || a.models.some((m) => !named.has(m))
  if (others && serves(rules.find((r) => r.models.includes(REST))?.protocols)) return null
  const models = [...named].filter(([m, listed]) => (!a.models?.length || a.models.includes(m)) && serves(listed)).map(([m]) => m)
  return models.length ? models.sort() : undefined
}

/** served_protocols of GET /accounts/:id: the protocols of the type the account serves now, with the models of each. */
export function servedProtocols(a: Binding, at: TypeView): Served[] {
  const out: Served[] = []
  for (const e of typeProtocols(at)) {
    const models = modelsOn(a, e.protocol, e.how !== 'converted')
    if (models !== undefined) out.push({ protocol: e.protocol, via: e.how, grade: e.grade, hops: e.via, models, ...conversionOf(a, at, e.protocol) })
  }
  // Ticked, but nothing converts it now: kept on the account and shown as stale.
  for (const p of staleExtras(a, at)) out.push({ protocol: p, via: 'converted', grade: 'fair', models: null, source: 'extra', overridden_models: overridden(a, p), stale: true })
  return out
}

/** The models with a rule that leaves the protocol out. */
const overridden = (a: Binding, protocol: string) =>
  new Set((a.model_protocols ?? []).filter((r) => !r.protocols.includes(protocol)).flatMap((r) => r.models.filter((m) => m !== REST))).size

/** The extra protocols of an account its type cannot be served on now. */
const staleExtras = (a: Binding, at: TypeView) => (a.extra_protocols ?? []).filter((p) => !at.selectable_protocols?.some((s) => s.protocol === p))

/** Why and through whom an account serves a protocol its type does not declare; nothing for a declared one. */
function conversionOf(a: Binding, at: TypeView, protocol: string): Partial<Served> {
  const p = COUNT_TOKENS_FAMILY[protocol] ?? protocol
  const s = at.selectable_protocols?.find((x) => x.protocol === p)
  if (!s) return {}
  return { source: a.extra_protocols?.includes(p) ? 'extra' : 'model_rule', overridden_models: overridden(a, p), inbound_provider: s.inbound.provider, outbound_provider: s.outbound.provider, stale: false }
}

/** served_protocols of GET /groups/:id: each protocol with the number of member accounts serving it. */
export function groupServedProtocols(members: Served[][]): Array<{ protocol: string; accounts: number }> {
  const counts = new Map<string, number>()
  for (const served of members) for (const s of served) counts.set(s.protocol, (counts.get(s.protocol) ?? 0) + 1)
  return [...counts].map(([protocol, accounts]) => ({ protocol, accounts })).sort((a, b) => a.protocol.localeCompare(b.protocol))
}

type FieldError = { field: string; code: string; message: string }

/**
 * Field errors of `protocols` / `extra_protocols` / `model_protocols` (CONTRACTS §110.6), for the account the
 * request would leave. `kept` are the extra protocols the account has now: one of them is not refused as
 * unsupported, so a stale tick survives a save and works again when its converter is back.
 */
export function protocolFieldErrors(b: Binding, at: TypeView, kept: string[] = []): FieldError[] {
  const all = bindable(at)
  const cross = new Set(all.filter((e) => e.how === 'converted').map((e) => e.protocol))
  const out: FieldError[] = []
  const bad = (field: string, code: string, message: string) => out.push({ field, code, message })
  /** Refuses a protocol an account cannot be bound to; ownOnly also one the type does not declare. */
  const check = (field: string, p: string, ownOnly: boolean) => {
    if (p in COUNT_TOKENS_FAMILY) bad(field, 'invalid', 'a count_tokens protocol is not listed: it follows the generation protocol of its family')
    else if (!all.some((e) => e.protocol === p)) bad(field, 'unsupported', 'the account type does not serve this protocol')
    else if (ownOnly && cross.has(p)) bad(field, 'cross_platform', 'the account type does not declare this protocol: open it in extra_protocols, or per model in model_protocols')
  }
  ;(b.protocols ?? []).forEach((p, i) => check(`protocols[${i}]`, p, true))
  ;(b.extra_protocols ?? []).forEach((p, i) => {
    const field = `extra_protocols[${i}]`
    if (p in COUNT_TOKENS_FAMILY) bad(field, 'invalid', 'a count_tokens protocol is not listed: it follows the generation protocol of its family')
    else if (at.declared_protocols?.some((d) => d.protocol === p)) bad(field, 'native', 'the account type declares this protocol: it is not an extra one')
    else if (!kept.includes(p) && !at.selectable_protocols?.some((s) => s.protocol === p)) bad(field, 'unsupported', 'no converter serves this protocol for the account type')
  })
  const rules = b.model_protocols ?? []
  const owner = new Map<string, number>()
  rules.forEach((r, i) => {
    const field = `model_protocols[${i}]`
    const models: string[] = []
    ;(r.models ?? []).forEach((m, j) => {
      if (models.includes(m)) return
      if (owner.has(m) && owner.get(m) !== i) return bad(`${field}.models[${j}]`, 'duplicate', 'the model is already in another entry')
      owner.set(m, i)
      models.push(m)
    })
    if (!r.models?.length) bad(`${field}.models`, 'required', 'choose at least one model')
    else if (models.length > 1 && models.includes(REST)) bad(`${field}.models`, 'invalid', '* (the other models) must be alone in its entry')
    else if (models.length > 500) bad(`${field}.models`, 'too_many', 'at most 500 models per entry')
    if (!r.protocols?.length) bad(`${field}.protocols`, 'required', 'choose at least one protocol')
    ;(r.protocols ?? []).forEach((p, j) => check(`${field}.protocols[${j}]`, p, false))
  })
  if (rules.length > 50) bad('model_protocols', 'too_many', 'at most 50 entries')
  if (!out.length && b.protocols && !b.protocols.length && !b.extra_protocols?.length && !rules.some((r) => r.protocols?.some((p) => cross.has(p)))) {
    bad('protocols', 'no_protocol', 'the account serves no protocol: enable one of its own, an extra one, or a conversion for a model')
  }
  return out
}

// ------------------------------------------------------------------ converters

/** The core as the provider of a converter side and the owner of a built-in protocol. */
export const CORE = 'core'

type L = { en: string; zh: string }
const LABELS: Record<string, L> = {
  'anthropic.messages': { en: 'Anthropic Messages', zh: 'Anthropic Messages' },
  'openai.chat': { en: 'OpenAI Chat Completions', zh: 'OpenAI Chat Completions' },
  'openai.responses': { en: 'OpenAI Responses', zh: 'OpenAI Responses' },
  'gemini.generate': { en: 'Gemini generateContent', zh: 'Gemini generateContent' },
  'gemini.stream_generate': { en: 'Gemini streamGenerateContent', zh: 'Gemini streamGenerateContent' },
  'openai.responses_ws': { en: 'OpenAI Responses (WebSocket)', zh: 'OpenAI Responses (WebSocket)' },
  'openai.embeddings': { en: 'OpenAI Embeddings', zh: 'OpenAI Embeddings' },
  'openai.images': { en: 'OpenAI Images', zh: 'OpenAI Images' },
  'openai.images_edit': { en: 'OpenAI Images Edit', zh: 'OpenAI Images Edit' },
  'gemini.embed': { en: 'Gemini embedContent', zh: 'Gemini embedContent' },
  'gemini.batch_embed': { en: 'Gemini batchEmbedContents', zh: 'Gemini batchEmbedContents' },
  'acme.chat': { en: 'Acme Chat', zh: 'Acme 对话' }
}
/** The label of a protocol; one without a name of its own is labelled with its id. */
export const protocolLabel = (protocol: string): L => LABELS[protocol] ?? { en: protocol, zh: protocol }

/** What a conversion cannot carry, as its converter states it: by client protocol, then by target ('' = any). */
const LOSSY_HINTS: Record<string, Record<string, string[]>> = {
  'openai.chat': { 'openai.responses': ['stop/seed/penalty 等采样参数不支持', 'logprobs 不返回'], 'anthropic.messages': ['n > 1 不支持', 'logit_bias 被忽略'] },
  'anthropic.messages': { '': ['思考内容的签名跨平台不保留'] },
  'acme.chat': { '': ['工具调用只保留函数类工具', '图片输入被丢弃'] }
}
const lossyHints = (client: string, target: string) => LOSSY_HINTS[client]?.[target] ?? LOSSY_HINTS[client]?.[''] ?? []

interface ConverterPlugin {
  version: string
  enabled: boolean
  /** Protocols it parses requests and writes answers of. */
  inbound: string[]
  /** Protocols it builds requests and reads answers of. */
  outbound: string[]
}

/** The plugin converters, by plugin id. acme/codec: the owner of acme.chat, and a second inbound converter of openai.chat. */
export const converterPlugins = new Map<string, ConverterPlugin>([['_acme__codec', { version: '1.2.0', enabled: true, inbound: ['acme.chat', 'openai.chat'], outbound: [] }]])

/** The administrators' choices of an inbound provider, by protocol; none = the owner serves. */
const choices = new Map<string, ConverterChoice>()

/** The changes of a protocol's converter, newest first (GET /protocols/events). */
export const protocolEvents: ProtocolEvent[] = [
  { id: 2, at: now(-3600), action: 'revert', protocol: 'openai.chat', side: 'inbound', from: '_acme__codec', to: CORE, actor: null, reason: 'plugin_disabled' },
  { id: 1, at: now(-86400), action: 'switch', protocol: 'openai.chat', side: 'inbound', from: CORE, to: '_acme__codec', actor: 'admin@example.com' }
]
const logEvent = (e: Omit<ProtocolEvent, 'id' | 'at'>) => protocolEvents.unshift({ id: protocolEvents.length + 1, at: now(), ...e })

type Side = 'inbound' | 'outbound'
type Provider = { provider: string; version: string }
type CatalogEntry = { protocol: string; platform: MockPlatform }

const pluginProviders = (protocol: string, side: Side, enabledOnly = true): Provider[] =>
  [...converterPlugins].filter(([, c]) => c[side].includes(protocol) && (c.enabled || !enabledOnly)).map(([provider, c]) => ({ provider, version: c.version }))

/** Everyone able to serve a side now: the core for the protocols it converts, and the enabled plugin converters. */
const providers = (protocol: string, side: Side): Provider[] => [...(CORE_SIDES[side].includes(protocol) ? [{ provider: CORE, version: '' }] : []), ...pluginProviders(protocol, side)]

/** The protocols with a converter on either side, in catalog order (built-in platforms first). */
export function catalog(): CatalogEntry[] {
  const seen = new Set<string>()
  return activePlatforms()
    .flatMap((platform) => platform.endpoints.map((e) => ({ protocol: e.protocol, platform })))
    .filter((e) => !seen.has(e.protocol) && !!seen.add(e.protocol) && (CORE_SIDES.inbound.includes(e.protocol) || pluginProviders(e.protocol, 'inbound', false).length + pluginProviders(e.protocol, 'outbound', false).length > 0))
}
export const catalogEntry = (protocol: string) => catalog().find((e) => e.protocol === protocol)
const ownerOf = (e: CatalogEntry) => (e.platform.builtin ? CORE : (e.platform.plugin_key ?? CORE))

/** The provider in force on a side: the administrator's choice while it can serve, else the owner; undefined when neither can. */
function active(e: CatalogEntry, side: Side): Provider | undefined {
  const all = providers(e.protocol, side)
  const chosen = side === 'inbound' ? choices.get(e.protocol)?.provider : undefined
  return all.find((p) => p.provider === chosen) ?? all.find((p) => p.provider === ownerOf(e))
}
const thirdParty = (provider: string) => provider !== CORE && provider.startsWith('_')
const providerOut = (p: Provider) => ({ ...p, third_party: thirdParty(p.provider) })

/** An endpoint id as the platform catalogs name it: the path below the version, in snake case. */
export const endpointId = (path: string) =>
  path.replace(/^\/v1(beta)?\//, '').replace(/^models\/:model:/, '').replace(/[/:]+/g, '_').replace(/[A-Z]/g, (c) => `_${c.toLowerCase()}`)

/** declared_protocols of GET /account-types: the protocols of the endpoints the type serves itself. */
export function declaredProtocols(supports: string[], subset?: string[]): DeclaredProtocol[] {
  return activePlatforms()
    .filter((p) => supports.includes(p.id))
    .flatMap((p) => p.endpoints)
    .filter((e) => !subset || subset.includes(e.protocol))
    .map((e) => ({ protocol: e.protocol, endpoint_id: endpointId(e.path), answer: 'passthrough', domain: domainOf(e.protocol) }))
}

/** suggested_protocols: the converting protocols of the type's platforms it does not declare. */
export function suggestedProtocols(supports: string[], subset?: string[]): string[] {
  if (!subset) return []
  const targets = catalog().filter((e) => subset.includes(e.protocol) && active(e, 'outbound'))
  return catalog()
    .filter((e) => supports.includes(e.platform.id) && !subset.includes(e.protocol) && targets.some((t) => pairs(e.protocol, t.protocol)))
    .map((e) => e.protocol)
}

/**
 * selectable_protocols: the protocols the type does not declare that have an
 * inbound converter in force, converted to the first declared protocol with
 * an outbound one. Same family first, then the other built-in families, then
 * plugin protocols.
 */
export function selectableProtocols(supports: string[], subset?: string[]): SelectableProtocol[] {
  const declared = new Set(declaredProtocols(supports, subset).map((d) => d.protocol))
  const targetOf = (client: string) => catalog().find((e) => declared.has(e.protocol) && active(e, 'outbound') && pairs(client, e.protocol))
  const suggested = suggestedProtocols(supports, subset)
  const rank = (e: CatalogEntry) => (supports.includes(e.platform.id) ? 0 : e.platform.builtin ? 1 : 2)
  return catalog()
    .filter((e) => !declared.has(e.protocol) && active(e, 'inbound') && targetOf(e.protocol))
    .sort((a, b) => rank(a) - rank(b))
    .map((e) => {
      const target = targetOf(e.protocol)!
      return {
        protocol: e.protocol,
        label: protocolLabel(e.protocol),
        family: e.platform.id,
        domain: domainOf(e.protocol),
        target_protocol: target.protocol,
        grade: rank(e) === 0 ? 'good' : 'fair',
        inbound: providerOut(active(e, 'inbound')!),
        outbound: providerOut(active(target, 'outbound')!),
        lossy_hints: lossyHints(e.protocol, target.protocol),
        suggested: suggested.includes(e.protocol),
        legacy: rank(e) === 0
      }
    })
}

/** Why a provider of a side is not in force. */
function candidate(e: CatalogEntry, side: Side, p: Provider & { enabled?: boolean }): ConverterCandidate {
  const disabled = p.enabled === false
  const ownerServes = providers(e.protocol, side).some((x) => x.provider === ownerOf(e))
  const reason = disabled ? 'plugin_disabled' : side === 'outbound' ? 'outbound_not_replaceable' : ownerServes ? 'owner_kept' : 'owner_gone'
  return { provider: p.provider, version: p.version, state: 'inactive', reason, can_activate: side === 'inbound' && !disabled }
}

/** One side of a protocol: the provider in force and the others, disabled plugins included. */
function sideOf(e: CatalogEntry, side: Side) {
  const now_ = active(e, side)
  const all = [
    ...providers(e.protocol, side),
    ...[...converterPlugins].filter(([, c]) => !c.enabled && c[side].includes(e.protocol)).map(([provider, c]) => ({ provider, version: c.version, enabled: false }))
  ]
  return {
    active: now_ ? { ...now_, state: now_.provider === ownerOf(e) ? ('owner' as const) : ('replaced' as const) } : null,
    candidates: all.filter((p) => p.provider !== now_?.provider).map((p) => candidate(e, side, p))
  }
}

type AccountCounts = ProtocolInfo['accounts']

/** A protocol of GET /protocols; `accounts` are counted by the caller (protocolsApi.ts). */
export function protocolInfo(e: CatalogEntry, accounts: AccountCounts): ProtocolInfo {
  const inbound = sideOf(e, 'inbound')
  const plugin = inbound.active && inbound.active.provider !== CORE
  const warnings = [
    !inbound.active && { code: 'no_inbound_converter', message: 'no converter parses requests of this protocol now' },
    !inbound.active && inbound.candidates.some((c) => c.can_activate) && { code: 'owner_gone', message: 'the owner of the protocol is gone; another provider can be switched to' },
    accounts.stale > 0 && { code: 'stale_accounts', message: `${accounts.stale} account(s) have it ticked without a converter` }
  ].filter((w): w is { code: string; message: string } => !!w)
  return {
    protocol: e.protocol,
    label: protocolLabel(e.protocol),
    platform: e.platform.id,
    owner: ownerOf(e),
    domain: domainOf(e.protocol),
    inbound: { ...inbound, choice: choices.get(e.protocol) ?? { provider: ownerOf(e), chosen_by: null, chosen_at: null } },
    outbound: { ...sideOf(e, 'outbound'), replaceable: false },
    accounts,
    health: plugin ? { failures_1h: 3, p99_ms: 2.4 } : { failures_1h: 0, p99_ms: 0 },
    warnings
  }
}

/** GET /protocols/matrix: every client protocol with an inbound converter against every upstream one with an outbound converter. */
export function protocolMatrix(): ProtocolMatrix {
  const all = catalog()
  const cells = all.flatMap((client) =>
    all
      .filter((up) => pairs(client.protocol, up.protocol) && active(client, 'inbound') && active(up, 'outbound'))
      .map((up) => ({
        client: client.protocol,
        upstream: up.protocol,
        domain: domainOf(client.protocol),
        grade: client.platform.id === up.platform.id ? ('good' as const) : ('fair' as const),
        inbound_provider: active(client, 'inbound')!.provider,
        outbound_provider: active(up, 'outbound')!.provider
      }))
  )
  return { protocols: all.map((e) => e.protocol), domains: all.map((e) => ({ protocol: e.protocol, domain: domainOf(e.protocol) })), cells }
}

/** Why a protocol's inbound side cannot be switched to a provider; '' when it can. */
export function switchRefusal(e: CatalogEntry, provider: string, confirmBuiltin: boolean): '' | 'unknown_provider' | 'builtin_replace_unconfirmed' {
  if (!providers(e.protocol, 'inbound').some((p) => p.provider === provider)) return 'unknown_provider'
  return provider !== ownerOf(e) && e.platform.builtin && !confirmBuiltin ? 'builtin_replace_unconfirmed' : ''
}

/** Switches a protocol's inbound side: the owner drops the choice, any other provider records it. */
export function switchInbound(e: CatalogEntry, provider: string, actor: string, action: 'choose' | 'switch' = 'switch') {
  const from = active(e, 'inbound')?.provider ?? ''
  if (provider === ownerOf(e)) choices.delete(e.protocol)
  else choices.set(e.protocol, { provider, chosen_by: actor, chosen_at: now() })
  if (from !== provider) logEvent({ action, protocol: e.protocol, side: 'inbound', from, to: provider, actor })
}

/**
 * Applies the converter choices of an install, an upgrade or a consent
 * ("<protocol>/<side>" → keep | replace) for the plugin, and answers the
 * warnings of what is left out of force: a replaced built-in converter needs
 * confirm_builtin, without it the owner is kept.
 */
export function applyConverterChoices(plugin: string, body: { converter_choices?: Record<string, string>; confirm_builtin?: boolean } | undefined, actor: string): ConverterWarning[] {
  const c = converterPlugins.get(plugin)
  if (!c) return []
  const out: ConverterWarning[] = []
  for (const protocol of c.inbound) {
    const e = catalogEntry(protocol)
    if (!e || ownerOf(e) === plugin) continue
    const warn = (code: string, message: string) => out.push({ code, protocol, side: 'inbound', owner: ownerOf(e), provider: plugin, state: 'inactive', message })
    if (body?.converter_choices?.[`${protocol}/inbound`] !== 'replace') warn('converter_duplicate', `${ownerOf(e)} keeps converting ${protocol}`)
    else if (switchRefusal(e, plugin, !!body.confirm_builtin)) warn('builtin_replace_unconfirmed', `replacing the built-in converter of ${protocol} was not confirmed; it is kept`)
    else switchInbound(e, plugin, actor, 'choose')
  }
  return out
}

/** A plugin converter is enabled or disabled; the sides it served go back to their owners. */
export function setConverterPlugin(plugin: string, enabled: boolean, reason = 'plugin_disabled') {
  const c = converterPlugins.get(plugin)
  if (!c || c.enabled === enabled) return
  c.enabled = enabled
  if (enabled) return
  for (const [protocol, choice] of choices) {
    if (choice.provider !== plugin) continue
    choices.delete(protocol)
    const e = catalogEntry(protocol)
    logEvent({ action: 'revert', protocol, side: 'inbound', from: plugin, to: e ? ownerOf(e) : CORE, actor: null, reason })
  }
}

/** The converters a plugin declares, with whether each is in force (GET /plugins, GET /plugins/:key). */
export function pluginConverters(plugin: string) {
  const c = converterPlugins.get(plugin)
  if (!c) return []
  return (['inbound', 'outbound'] as const).flatMap((side) =>
    c[side].flatMap((protocol) => {
      const e = catalogEntry(protocol)
      if (!e) return []
      const inForce = active(e, side)
      const mine = inForce?.provider === plugin
      const state = !mine ? ('inactive' as const) : ownerOf(e) === plugin ? ('owner' as const) : ('replaced' as const)
      const reason = mine ? '' : candidate(e, side, { provider: plugin, version: c.version, enabled: c.enabled }).reason
      return [{ protocol, side, state, reason, owner: ownerOf(e), active_provider: inForce?.provider ?? '' }]
    })
  )
}

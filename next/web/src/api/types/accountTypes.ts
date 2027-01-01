import type { LText } from './common'
import type { ConversionGrade, ConversionKind } from './conversion'
import type { Trust } from './plugins'

// ------------------------------------------------------------------ accounts

export interface AccountFormRef {
  /** An older package may still say "schema": the editor asks to upgrade the plugin. */
  mode: 'iframe' | 'native'
  page?: string
  component?: string
}

/** An endpoint an account type can serve (CONTRACTS §12, §13). */
export interface AccountTypeEndpoint {
  method: string
  path: string
  /** Protocol of the endpoint (client side). */
  protocol: string
  /** Platform that declares the endpoint. */
  platform: string
  /** true: the type supports the platform; false: served through a core protocol converter. */
  native: boolean
  /** Route grade (native iff native). */
  grade: ConversionGrade
  /** Protocols passed through when converted, client first (three for a two-hop composition). */
  via?: string[]
  /** "form": served by its form partner, the endpoint of the other stream mode the type declares, nothing to open (CONTRACTS §156). */
  kind?: ConversionKind
}

/** A platform an account type declares support for. */
export interface AccountTypePlatform {
  id: string
  label: LText
  builtin: boolean
  /** false: the platform does not exist now (its plugin is not enabled). */
  available: boolean
}

/**
 * An account type is identified by (plugin_key, type). Any plugin can declare
 * account types; each declares the platforms it supports (ARCHITECTURE §6.6).
 */
export interface AccountType {
  icon?: string
  plugin_key: string
  plugin_name: LText
  plugin_version?: string
  asset_base?: string
  trust?: Trust
  type: string
  label: LText
  description?: LText
  creation_group?: string
  auth_method_label?: LText
  form: AccountFormRef
  sensitive_fields: string[]
  /** Settings fields restricted to official values without account:settings:custom; `versions`: version segments an official value may end with (CONTRACTS §21.3). */
  guarded_settings?: { field: string; allowed: string[]; versions?: string[] }[]
  /** An account of the type can be pointed at any upstream: an own-level caller needs account:relay (§21.3.1). */
  custom_upstream?: boolean
  /** Plugin suggestions prefilled into a new account's models / model_mapping (CONTRACTS §41). */
  default_models?: string[]
  default_model_mapping?: Record<string, string>
  default_limits?: AccountDefaultLimits
  /** How the editor shows the common controls (docs/COMMON-CONTROLS.md §1); absent names keep the core behaviour. */
  common_controls?: Partial<Record<CommonControlName, CommonControlDecl>>
  /** Platforms the type supports (built-in or plugin platforms). */
  platforms: AccountTypePlatform[]
  /** Endpoints of available supported platforms (native) plus converted ones. */
  endpoints: AccountTypeEndpoint[]
  /** The protocols the type speaks itself: those of the endpoints its manifest lists. */
  declared_protocols?: DeclaredProtocol[]
  /** Protocols the plugin suggests opening on a new account; only the console's form applies them. */
  suggested_protocols?: string[]
  /** Model protocol rules (model_protocols) the plugin suggests for a new account; only the console's form applies them. */
  suggested_model_protocols?: ModelProtocolRule[]
  /** What an account of the type may open through a conversion (its extra_protocols): same family, other families, plugin protocols. */
  selectable_protocols?: SelectableProtocol[]
}

/** Who writes the answer of a declared protocol: the core relays the upstream's bytes, or the plugin produces it. */
export type AnswerMode = 'passthrough' | 'plugin'

/** A protocol an account type declares, with the endpoint it is declared on. */
export interface DeclaredProtocol {
  protocol: string
  endpoint_id: string
  answer: AnswerMode
}

/** The provider of one side of a conversion: "core" or a plugin id. */
export interface ConverterProvider {
  provider: string
  /** The plugin's version; '' for the core. */
  version: string
  third_party: boolean
}

/** A protocol an account type does not declare and can serve through a conversion. */
export interface SelectableProtocol {
  protocol: string
  label: LText
  /** Platform of the protocol. */
  family: string
  /** What the protocol carries (chat, images, embeddings, count_tokens, other); the form groups by it. */
  domain?: string
  /** The declared protocol a request on it is sent upstream as. */
  target_protocol: string
  grade: ConversionGrade
  /** Who parses the client's request and writes its answer. */
  inbound: ConverterProvider
  /** Who builds the upstream request and reads its answer. */
  outbound: ConverterProvider
  /** What the conversion cannot carry, as the converter states it (not a runtime verdict). */
  lossy_hints: string[]
  /** In suggested_protocols. */
  suggested: boolean
  /** Served by a transitional converter; for diagnosis only. */
  legacy?: boolean
}

/**
 * The inbound protocols a list of client models is served on (DESIGN-2026-11-17-PROTOCOL-BINDING §3.2).
 * `models: ['*']` stands for every model no other entry lists. A protocol of another platform turns the
 * conversion on for these models.
 */
export interface ModelProtocolRule {
  models: string[]
  protocols: string[]
}

/** How an account serves a protocol: its type declares it, or a conversion serves it (design #25 §E.1). */
export type ServedVia = 'native' | 'converted'

/** Why an account serves a protocol it does not declare: ticked on the account, or named by a model rule. */
export type ServedSource = 'extra' | 'model_rule'

/** A protocol an account serves now (read-only, GET /accounts/:id). */
export interface AccountServedProtocol {
  protocol: string
  via: ServedVia
  grade: ConversionGrade
  /** Protocols passed through when converted, client first. */
  hops?: string[] | null
  /** The client models served on it; null = no model restriction. */
  models: string[] | null
  /** Set on a protocol the type does not declare. */
  source?: ServedSource
  /** Models with a rule that leaves the protocol out. */
  overridden_models?: number
  /** Providers of the two sides of the conversion ("core" or a plugin id). */
  inbound_provider?: string
  outbound_provider?: string
  /** Ticked on the account, but no converter serves it now. */
  stale?: boolean
}

/** Caps of a list of client models on one account; its models share one set of counters, 0 = unlimited (CONTRACTS §68, §71). */
export interface ModelLimit {
  models: string[]
  max_concurrency: number
  rpm_limit: number
  tpm_limit: number
  /** Sessions active within spm_window_seconds (CONTRACTS §71). */
  spm_limit: number
  /** Window of spm_limit in seconds, 60–86400; absent = 60. */
  spm_window_seconds?: number
}

/** Usage of one model list, in the order of the account's model_limits. */
export interface ModelRateUsage {
  models: string[]
  in_use: number
  rpm: number
  tpm: number
  /** Sessions within the list's spm_window_seconds. */
  sessions?: number
}

/** Account fields an account type may declare a common control for (manifest accountTypes[].commonControls). */
export const COMMON_CONTROL_NAMES = [
  'schedulable', 'auto_disable', 'priority', 'weight', 'max_concurrency', 'rpm_limit', 'tpm_limit', 'spm_limit', 'spm_window_seconds',
  'model_limits', 'usage_limit', 'model_mapping', 'param_override', 'header_override', 'header_passthrough', 'environment', 'proxy'
] as const
export type CommonControlName = (typeof COMMON_CONTROL_NAMES)[number]

/** One common control declaration; every field is optional. */
export interface CommonControlDecl {
  /** false: the editor hides it (the API still accepts it). Default true. */
  visible?: boolean
  /** false: read-only (a new account gets `default`, a saved one keeps its value). Default true. */
  configurable?: boolean
  /** A new account's value (same shape as the account field). */
  default?: unknown
  /** true: always `default`, for new and saved accounts. */
  locked?: boolean
  /** `proxy` only: the account must have a proxy. */
  required?: boolean
}

/** Scheduling and limits a plugin suggests for a new account (CONTRACTS §68.5); absent fields keep the console defaults. */
export interface AccountDefaultLimits {
  priority?: number
  weight?: number
  max_concurrency?: number
  rpm_limit?: number
  tpm_limit?: number
  spm_limit?: number
  model_limits?: ModelLimit[]
}

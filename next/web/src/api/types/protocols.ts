import type { ServedSource } from './accountTypes'
import type { LText } from './common'
import type { ConversionGrade } from './conversion'

// ------------------------------------------------------------------ protocols and conversion

export type ConverterSide = 'inbound' | 'outbound'

/** owner: the protocol's owner serves it; replaced: an administrator's choice does; inactive: not in force. */
export type ConverterState = 'owner' | 'replaced' | 'inactive'

/** Why a converter is not in force. */
export type ConverterReason = 'owner_kept' | 'owner_gone' | 'not_chosen' | 'chosen_not_enabled' | 'duplicate' | 'plugin_disabled' | 'outbound_not_replaceable' | 'ir_version_mismatch'

/** The provider in force on one side of a protocol. */
export interface ActiveConverter {
  provider: string
  version: string
  state: ConverterState
}

/** A provider of a side that is not in force. */
export interface ConverterCandidate extends ActiveConverter {
  reason?: ConverterReason | ''
  /** An administrator may switch the side to it. */
  can_activate?: boolean
}

/** The administrator's choice of a protocol's inbound provider; chosen_by is null while the owner serves by default. */
export interface ConverterChoice {
  provider: string
  chosen_by: string | null
  chosen_at: string | null
}

export type ProtocolWarningCode = 'no_inbound_converter' | 'owner_gone' | 'converter_unhealthy' | 'stale_accounts'

export interface ProtocolWarning {
  code: ProtocolWarningCode | string
  message: string
}

/** A protocol with the converters of its two sides (GET /protocols). */
export interface ProtocolInfo {
  protocol: string
  label: LText
  platform: string
  /** "core" or the id of the plugin declaring the protocol. */
  owner: string
  domain: string
  inbound: {
    /** null: no converter serves the side now. */
    active: ActiveConverter | null
    candidates: ConverterCandidate[]
    choice: ConverterChoice
  }
  outbound: {
    active: ActiveConverter | null
    candidates: ConverterCandidate[]
    replaceable: boolean
  }
  /** Accounts opening it through a conversion: ticked, by a model rule, and ticked without a converter. */
  accounts: { extra: number; model_rule: number; stale: number }
  /** Of a plugin converter over the last hour; zero for the core's. */
  health: { failures_1h: number; p99_ms: number }
  warnings: ProtocolWarning[]
}

/** GET /protocols/matrix: a cell per client protocol an upstream protocol can serve. */
export interface ProtocolMatrix {
  protocols: string[]
  /** The domain of each of protocols, in the same order. */
  domains?: Array<{ protocol: string; domain: string }>
  /** domain: the client protocol's, what the page groups the matrix by. */
  cells: Array<{ client: string; upstream: string; domain?: string; grade: ConversionGrade; inbound_provider: string; outbound_provider: string }>
}

/** An account of GET /protocols/:protocol/accounts: opening the protocol (inbound) or declaring it (outbound). */
export interface ProtocolAccount {
  id: number
  name: string
  plugin_key: string
  type: string
  type_label?: LText
  source: ServedSource | 'declared'
  /** The number of models a model rule opens it for; null otherwise. */
  models: number | null
  stale: boolean
}

/** choose: at install; switch: on the protocols page; revert: by the core (actor null). */
export type ProtocolEventAction = 'choose' | 'switch' | 'revert'

/** A change of a protocol's converter (GET /protocols/events). */
export interface ProtocolEvent {
  id: number
  at: string
  action: ProtocolEventAction
  protocol: string
  side: ConverterSide
  from: string
  to: string
  actor: string | null
  reason?: string
}

/** What replacing a protocol's converter touches. */
export interface ConverterImpact {
  endpoints: string[]
  accounts: number
  account_types: Array<{ plugin_key: string; type: string; label: LText; accounts: number }>
}

/** PUT /protocols/:protocol/converters/inbound; a provider equal to the owner drops the choice. */
export interface ConverterSwitchRequest {
  provider: string
  /** Required to replace a built-in protocol's converter (409 builtin_replace_unconfirmed without). */
  confirm_builtin?: boolean
  /** Only answers {impact}: nothing changes. */
  dry_run?: boolean
}

export type ConverterChoiceOption = 'keep' | 'replace'

/** A converter a reviewed version declares. */
export interface ReviewConverter {
  protocol: string
  side: ConverterSide
  owner: string
  /** The protocol is one of the core's. */
  builtin: boolean
  current_provider: string
  /** Another provider serves the side already. */
  duplicate: boolean
  default_choice: ConverterChoiceOption
  choices: ConverterChoiceOption[]
  impact?: ConverterImpact
}

// A new account's defaults, filled in one step once the account editor has
// set up its form (UI 4.4, CONTRACTS §23.8). The server applies none of
// them: an account created through the API without a field keeps the
// field's own default; only the console's form fills them. In order:
//   1. the core's values of the controls (the editor's),
//   2. the type's manifest defaults: default_models, default_model_mapping
//      (CONTRACTS §41), default_limits (§68.5), the common controls'
//      declared defaults (docs/COMMON-CONTROLS.md), suggested_protocols and
//      suggested_model_protocols (§121),
//   3. what the plugin's native entry returns from createDefaults
//      (@sub2api/ui AccountCreateDefaultsHook): a field replaces the
//      manifest's,
// then the protocols the type cannot serve are dropped (a model rule left
// without one too), a control the type fixes keeps its declared value and an
// own-level caller's values are fitted into its caps. Saved accounts are
// never filled. The editor's sections only read and write the draft.
import type { AccountCreateDefaults } from '@sub2api/ui'
import type { AccountType } from '@/api/types'
import { accountControl, COMMON_CONTROLS, defaultMappingOf, fitOwnCaps, newAccountValues, sameControlValue, type CommonControlName, type ControlValues } from './commonControls'
import { sameProtocolColumns, sameProtocols, sameRules, suggestedExtras, suggestedRules, type ModelRules } from './protocols/protocolBinding'

/** The fields of a new account the defaults fill, as the editor holds them (model rules by model). */
export interface CreateDraft extends ControlValues {
  models: string[]
  model_mapping: Record<string, string>
  /** The own protocols the account opens: null for every one. */
  protocols: string[] | null
  extra_protocols: string[]
  model_protocols: ModelRules
}

/** What the defaults depend on besides the type. */
export interface CreateContext {
  /** The core's values of the controls. */
  core: ControlValues
  /** The caller creates accounts at the own level: values fitted into its caps. */
  own?: boolean
  /** The plugin's createDefaults for a type (undefined when its native entry has none). */
  plugin?: (at: AccountType) => AccountCreateDefaults | undefined
}

type Type = AccountType | null | undefined

/** The extra protocols and model rules a new account of the type starts with. */
export interface ProtocolSuggestion {
  extra: string[]
  rules: ModelRules
}

const pluginDefaults = (at: Type, plugin: CreateContext['plugin']): AccountCreateDefaults => (at && plugin?.(at)) || {}

/** The extra protocols and model rules of a new account: the manifest's suggestion or the plugin's, filtered to what the type serves now. */
export function protocolSuggestion(at: Type, plugin?: CreateContext['plugin']): ProtocolSuggestion {
  const p = pluginDefaults(at, plugin)
  return {
    extra: suggestedExtras(at, p.extra_protocols ?? at?.suggested_protocols ?? []),
    rules: suggestedRules(at, p.model_protocols ?? at?.suggested_model_protocols ?? [])
  }
}

/** Whether the type lets a field change; fields that are no common control always may. */
const configurable = (at: Type, field: string) => !COMMON_CONTROLS.includes(field as CommonControlName) || accountControl(at, field as CommonControlName).configurable

const copy = <T>(v: T): T => (v == null ? v : JSON.parse(JSON.stringify(v)))

/** Every default of a new account of the type (fresh copies). */
export function createDefaults(at: Type, ctx: CreateContext): CreateDraft {
  const p = pluginDefaults(at, ctx.plugin)
  const { models, model_mapping, protocols } = p
  // The plugin's values of the controls the type lets change.
  const own = Object.fromEntries(Object.entries(p).filter(([name, v]) => v !== undefined && COMMON_CONTROLS.includes(name as CommonControlName) && configurable(at, name)))
  const values = { ...newAccountValues(at, ctx.core), ...own }
  const suggestion = protocolSuggestion(at, ctx.plugin)
  return copy({
    ...(ctx.own ? fitOwnCaps(at, values) : values),
    models: models ?? at?.default_models ?? [],
    model_mapping: (configurable(at, 'model_mapping') && model_mapping) || defaultMappingOf(at),
    protocols: protocols === undefined ? null : protocols,
    extra_protocols: suggestion.extra,
    model_protocols: suggestion.rules
  })
}

/** The protocol fields: a type with other protocols starts them over. */
const PROTOCOL_FIELDS = ['protocols', 'extra_protocols', 'model_protocols']

/** Whether a draft's value is still the default it was given. */
function same(field: string, value: unknown, given: unknown): boolean {
  if (field === 'model_protocols') return sameRules(value as ModelRules, given as ModelRules)
  if (field === 'protocols' || field === 'extra_protocols') return (value === null) === (given === null) && sameProtocols(value as string[] | null, given as string[] | null)
  return sameControlValue(value, given)
}

/** How many entries the plugin's suggestion ticked: extra protocols and models with a rule. */
export const suggestionSize = (s: Partial<ProtocolSuggestion>) => (s.extra?.length ?? 0) + Object.keys(s.rules ?? {}).length

/** What one fill wrote. */
export interface CreateFill {
  /** The fields written into the draft. */
  written: Array<keyof CreateDraft>
  /** Protocol entries now ticked because the plugin suggests them (the protocol card's hint). */
  prefilled: number
}

/**
 * Fills the draft of a new account with the type's defaults, in place. With
 * `from` (the new account's type changed from it), a field still holding
 * from's default follows the new type, one the user changed stays (and is
 * no longer the plugin's); a field the new type fixes always follows, and a
 * type with other protocol columns starts the protocol fields over. A field
 * missing from the draft (the editor cannot read it back) follows only when
 * fixed. Never called for a saved account.
 */
export function applyCreateDefaults(draft: Partial<CreateDraft>, at: Type, ctx: CreateContext, opts?: { from: Type }): CreateFill {
  const now = createDefaults(at, ctx)
  const before = opts && createDefaults(opts.from, ctx)
  const restart = !!opts && !sameProtocolColumns(at, opts.from)
  const follows = (field: string) =>
    !before || !configurable(at, field) || (restart && PROTOCOL_FIELDS.includes(field)) || (field in draft && same(field, draft[field as keyof CreateDraft], before[field as keyof CreateDraft]))
  const written = (Object.keys(now) as Array<keyof CreateDraft>).filter(follows)
  for (const field of written) Object.assign(draft, { [field]: now[field] })
  const prefilled = suggestionSize({ extra: written.includes('extra_protocols') ? now.extra_protocols : [], rules: written.includes('model_protocols') ? now.model_protocols : {} })
  return { written, prefilled }
}

// A new account's initial values: the platform defaults (platformDefaults.ts) and
// the defaults its type declares in the plugin manifest (default_models and
// default_model_mapping §41, default_limits §68.5, the common controls'
// defaults, suggested_protocols §121, suggested_model_protocols §158). The
// server applies none of them; only the console's form starts from them.
// Protocols the type cannot serve are left out (a rule left without one
// too), fixed controls take their declared value and an own-level caller's
// values are fitted into its caps (commonControls.newAccountValues).
import type { AccountType, ModelProtocolRule } from '@/api/types'
import { defaultMappingOf, newAccountValues, type ControlValues } from './commonControls'
import { suggestedBinding } from './protocols/protocolBinding'

export interface NewAccount {
  /** The common controls' values. */
  controls: ControlValues
  models: string[]
  model_mapping: Record<string, string>
  /** Every own protocol. */
  protocols: null
  extra_protocols: string[]
  model_protocols: ModelProtocolRule[]
}

export function newAccount(at: AccountType | null | undefined, core: ControlValues, own = false): NewAccount {
  return {
    controls: newAccountValues(at, core, own),
    models: [...(at?.default_models ?? [])],
    model_mapping: { ...defaultMappingOf(at) },
    protocols: null,
    ...suggestedBinding(at)
  }
}

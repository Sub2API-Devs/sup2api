// The platform's defaults of a new account's fields, declared once here. The
// account type's manifest overrides them (default_limits, the common
// controls' declared defaults: commonControls.newAccountValues), and
// newAccount() builds the form's initial values from the result. The server
// keeps the same values for an account created without a field
// (server/internal/account/common_controls.go).
import type { ConversionLossPolicy, EnvironmentValues, ModelLimit } from '@/api/types'
import type { ScopeLevel } from '@/composables/useScope'
import type { HeaderOverride } from './headerOverride/model'
import type { Override as ParamOverride } from './paramOverride/model'
import { newAccountConcurrency } from './accountLimits'
import { SPM_WINDOW_DEFAULT } from './spmWindow'

export interface PlatformDefaults {
  priority: number
  weight: number
  max_concurrency: number
  schedulable: boolean
  auto_disable: boolean
  rpm_limit: number
  tpm_limit: number
  spm_limit: number
  /** null while the input is empty (the default window). */
  spm_window_seconds: number | null
  environment: EnvironmentValues
  header_passthrough: string[]
  header_override: HeaderOverride | null
  param_override: ParamOverride | null
  model_limits: ModelLimit[]
  /** null inherits the groups' policy. */
  conversion_loss_policy: ConversionLossPolicy | null
}

/** A new account's platform defaults for a caller creating accounts at `level` (an own-level one gets capped concurrency, CONTRACTS §15.9). Fresh objects each call. */
export const platformDefaults = (level: ScopeLevel = 'all'): PlatformDefaults => ({
  priority: 10,
  weight: 1,
  max_concurrency: newAccountConcurrency(level),
  schedulable: true,
  auto_disable: true,
  rpm_limit: 0,
  tpm_limit: 0,
  spm_limit: 0,
  spm_window_seconds: SPM_WINDOW_DEFAULT,
  environment: {},
  header_passthrough: [],
  header_override: null,
  param_override: null,
  model_limits: [],
  conversion_loss_policy: null
})

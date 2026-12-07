// A new account's defaults from a plugin's native UI (UI 4.4, CONTRACTS
// §23.8). The console's account editor fills a new account once its form is
// set up: the core's values, then the account type's manifest defaults
// (default_models, default_model_mapping, default_limits, the common
// controls' defaults, suggested_protocols, suggested_model_protocols), then
// what the plugin's native entry returns from `createDefaults`. The server
// applies none of these: an account created through the API without a field
// keeps the field's own default.
import type { AccountTypeView } from '@sub2api/host'

/**
 * The fields of a new account a plugin may fill, in the account API's
 * shapes. Every field is optional; a returned field replaces the manifest's
 * default of the same name (objects and lists are replaced, not merged).
 * Fields the account type fixes (a common control that is not configurable
 * or locked) keep their declared value; protocols the type cannot serve are
 * dropped, as are model rules left without a protocol.
 */
export interface AccountCreateDefaults {
  models?: string[]
  model_mapping?: Record<string, string>
  /** The account's own protocols: null opens every one. */
  protocols?: string[] | null
  extra_protocols?: string[]
  model_protocols?: { models: string[]; protocols: string[] }[]
  priority?: number
  weight?: number
  max_concurrency?: number
  schedulable?: boolean
  auto_disable?: boolean
  rpm_limit?: number
  tpm_limit?: number
  spm_limit?: number
  spm_window_seconds?: number | null
  model_limits?: { models: string[]; max_concurrency: number; rpm_limit: number; tpm_limit: number; spm_limit: number; spm_window_seconds?: number }[]
  usage_limit?: Record<string, unknown>
  environment?: Record<string, string>
  header_passthrough?: string[]
  header_override?: Record<string, string> | null
  param_override?: Record<string, unknown> | null
}

/**
 * Optional export of a native entry (ui/native/entry.js) next to
 * `register(host)`: `export function createDefaults(accountType) { … }`.
 * Called for every account type of the plugin when a new account is set up
 * in the console and again when its type changes; synchronous, plain data,
 * no side effects. Return `undefined` (or `{}`) to keep the manifest's
 * defaults. A hook that throws is ignored (the console logs it).
 */
export type AccountCreateDefaultsHook = (accountType: AccountTypeView) => AccountCreateDefaults | undefined

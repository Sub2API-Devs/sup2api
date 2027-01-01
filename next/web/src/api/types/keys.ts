import type { GroupPricingSummary, MyGroupPricing } from '../pricing'
import type { ConversionLossPolicy } from './conversion'
import type { EnvironmentValues } from './system'

// ------------------------------------------------------------------ keys, groups, proxies

/** Caps the owner sets on an API key; 0 = unlimited (CONTRACTS §60). */
export interface KeyLimits {
  rpm_limit: number
  tpm_limit: number
  max_concurrency: number
}

export interface ApiKey extends Partial<KeyLimits> {
  /** Spend cap in USD (decimal string, "0" = unlimited) and what was charged (CONTRACTS §61). */
  quota_limit?: string
  quota_used?: string
  id: number
  user_id?: number
  user_email?: string // assumed
  /** null once the key's group was deleted: the key is kept, unbound, until its owner picks another group. */
  group_id: number | null
  group_name?: string // assumed
  /** Whether the group serves the key (deleted: unbound; unavailable: no longer open to the owner). */
  group_status?: 'active' | 'disabled' | 'unavailable' | 'deleted'
  name: string
  key_prefix: string
  allowed_ips?: string[]
  copyable?: boolean
  status: string
  expires_at?: string | null
  last_used_at?: string | null
  created_at: string
  key?: string // plaintext, only in create or authorized reveal responses
  /** Platforms reachable with this key (same as its group's). */
  platforms?: string[]
  /** Current use across the nodes: this minute's requests and tokens, requests in flight. */
  live?: { rpm: number; tpm: number; concurrency: number }
}

export interface Group extends Partial<GroupPricingSummary>, Partial<MyGroupPricing> {
  id: number
  name: string
  description: string
  status: string
  rate_multiplier: string | number
  visibility: 'public' | 'restricted'
  model_allowlist: string[]
  model_filter_mode?: 'whitelist' | 'blacklist'
  account_count?: number // assumed
  key_count?: number // assumed
  api_key_count?: number // server spelling of key_count
  /**
   * Platforms served by the group: supported by the account types of its
   * accounts (sorted ids). API keys bound to the group can call their endpoints.
   */
  platforms?: string[]
  /** The group layer of the environment variables (CONTRACTS §74.3). */
  environment?: EnvironmentValues
  /** Loss policy for its accounts' converted requests; null leaves it to the accounts (effective default allow). */
  conversion_loss_policy?: ConversionLossPolicy | null
  /**
   * Read-only, GET /groups/:id and GET /me/groups: the protocols its member accounts serve
   * (DESIGN-2026-11-17-PROTOCOL-BINDING §4), with how many accounts serve each on GET /groups/:id only.
   */
  served_protocols?: GroupServedProtocol[]
  created_at?: string
}

/** A protocol the member accounts of a group serve. */
export interface GroupServedProtocol {
  protocol: string
  /** Member accounts serving it; absent on GET /me/groups. */
  accounts?: number
}

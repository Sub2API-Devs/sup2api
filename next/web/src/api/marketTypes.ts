// The plugin store's types: its stores (/market/stores), their channels
// (/market/sources) and listings (GET /market/plugins); CONTRACTS §11.1, §136, §137.
import type { LText, Trust } from './types'

/**
 * The plugin store (GET /market/stores; CONTRACTS §137.6): the official
 * registry's GitHub repository, whose branches are its channels. It is the
 * only store, seeded, renamed only (PATCH {name}); the market shows only the name.
 */
export interface MarketStore {
  id: number
  name: string
  /** GitHub repository, owner/name: shown on the store settings page only. */
  repo: string
  official: boolean
  created_at: string
}

/**
 * A channel of a store (GET /market/sources?store_id=): a branch of the
 * store repository, whose index CI publishes to index-<branch>. Each store
 * has one default channel, which cannot be disabled or deleted.
 */
export interface MarketSource {
  id: number
  store_id: number
  store_name: string
  /** Display name. */
  name: string
  branch: string
  /** The channel's index URL, derived from the store base and the branch (not shown). */
  url: string
  enabled: boolean
  is_default: boolean
  created_at: string
  /** Only in the answer to POST /market/stores/:id/sources: no_index when the branch has no readable index yet (the channel is saved). */
  warning?: 'no_index'
}

/** POST /market/stores/:id/sources: a new channel of the store. */
export interface MarketSourceCreate {
  name: string
  branch: string
}

/** PATCH /market/sources/:id: what a channel's edit changes. */
export type MarketSourcePatch = Partial<Pick<MarketSource, 'name' | 'enabled' | 'is_default'>>

/** GET /market/plugins: the listing of a channel and the running core's version. */
export interface MarketListing {
  data: MarketPlugin[]
  host_version: string
  /** When the index was generated and fetched; rendered only when the core sends them. */
  generated_at?: string
  fetched_at?: string
}

/** Deprecation of a market plugin or version: still installable, never the latest (CONTRACTS §136). */
export interface MarketDeprecation {
  reason: LText
}

/** Publisher status of a market plugin: only an active publisher's plugins install (CONTRACTS §136). */
export type MarketPublisherStatus = 'active' | 'revoked' | 'missing'

/** A plugin of GET /market/plugins (CONTRACTS §11.1, §136). */
export interface MarketPlugin {
  /** The store and channel listing it. */
  store_id: number
  store_name: string
  source_id: number
  source_name: string
  /** The plugin id (as PluginSummary.key). */
  id: string
  /** The manifest key, unique per publisher. */
  key: string
  /** manifest.DisplayID of id. */
  display_id: string
  name: LText
  description?: LText
  /** Publisher id of the index (the manifest's publisher). */
  publisher: string
  publisher_name?: LText
  publisher_homepage?: string
  /** Trust level the index gives the publisher; '' when it does not list it. */
  trust: Trust
  publisher_status: MarketPublisherStatus
  /** The publisher's GitHub logins (the registry's publishers/<id>.json); absent when the index lists none. */
  publisher_github?: string[]
  /** GitHub repository (owner/name) the packages are released from. */
  repo?: string
  /** Source code URL. */
  source_url?: string
  builtin: boolean
  deprecated?: MarketDeprecation
  /** Newest compatible version that is not deprecated ('' when none). */
  latest_version: string
  versions: MarketVersion[]
  installed_version?: string
  installed_status?: string
  update_available: boolean
  /** False when no version has a package for every live node's platform: still listed, marked unsupported (CONTRACTS §146). */
  supported: boolean
  /** Why the newest compatible version that is not deprecated (the newest one when none is) cannot be installed or updated to here; absent when it can. */
  unsupported_reasons?: PlatformIssue[]
  /** The version unsupported_reasons are of; absent with them. */
  unsupported_version?: string
}

/** A reason a version cannot run on every live node (pkg.PlatformIssue, CONTRACTS §146). */
export type PlatformIssueCode = 'platform_unsupported' | 'node_platform_missing' | 'node_platform_unknown' | 'cluster_unknown'

export interface PlatformIssue {
  code: PlatformIssueCode
  node_id?: string
  /** Platform key, e.g. linux-arm64. */
  platform?: string
  /** The core's English text. */
  message: string
}

/** A version of a market plugin (CONTRACTS §11.1, §14.3). */
export interface MarketVersion {
  version: string
  /** The package's sha256 in the index. */
  sha256: string
  size: number
  host_compat: string
  /** host_compat satisfied by the running core version. */
  compatible: boolean
  /** GitHub release page of the version (release notes); '' when the index's is not an absolute https URL. */
  release_url: string
  deprecated?: MarketDeprecation
  /** Every live node's platform has a package of the version (says nothing of host_compat). A version installs when compatible and supported. */
  supported: boolean
  unsupported_reasons?: PlatformIssue[]
}

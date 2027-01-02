import type { SignatureStatus } from '../pluginKeys'
import type { AnswerMode } from './accountTypes'
import type { LText } from './common'
import type { PlatformEndpoint } from './platforms'
import type { Trust } from './plugins'
import type { ConverterChoiceOption, ConverterReason, ConverterSide, ConverterState, ReviewConverter } from './protocols'
import type { PermRisk, PermissionGroup, PluginScopeDecl } from './users'

export interface HostPermissionReview {
  id: string
  risk: 'low' | 'medium' | 'high' | 'critical'
  scope?: Record<string, unknown> | null
  reason?: LText
  optional?: boolean
  requires?: string
  /** The current grant (upgrades only). */
  current_status?: string
  current_scope?: Record<string, unknown> | null
  /** Revoked by an administrator and not granted since: the consent grants it (low risk included) only when it names it (consent.go decide). */
  revoked?: boolean
}

/** A privilege a plugin asks for on a table outside its own (manifest.DatabasePrivileges). */
export type DatabasePrivilege = 'select' | 'insert' | 'update' | 'delete' | 'references'

/** One entry of the manifest's database.access: a table outside the plugin's own, granted with db.core_read (CONTRACTS §130). */
export interface DatabaseAccess {
  table: string
  /** Empty or left out: every column. */
  columns?: string[]
  privileges: DatabasePrivilege[]
}

/** A migration script of the reviewed version, against what the plugin's schema_migrations table records. */
export interface ReviewMigration {
  id: string
  checksum: string
  sql: string
  /** new: runs now; changed: ran with other content, runs again; applied: ran as it is. */
  status: 'new' | 'changed' | 'applied'
}

/** GET /plugins/:key/database: the plugin's tables, database identity, grants and the scripts of its installed version. */
export interface PluginDatabase {
  /** plg_<key>__: every table, index and sequence of the plugin is named with it. */
  prefix: string
  /** The plugin's database identity (login role). */
  role: string
  access: DatabaseAccess[]
  migrations: Array<{ id: string; checksum: string; sql: string; applied_at: string | null }>
}

/** One host permission of an upgrade's diff (review.go DiffItem). */
export interface ReviewDiffItem {
  id: string
  risk: HostPermissionReview['risk']
  scope?: Record<string, unknown> | null
  previous_scope?: Record<string, unknown> | null
}

export interface ReviewAccountType {
  id: string
  label: LText
  form_mode?: string
  /** Supported platforms (ids, or manifest objects {platform, ...}). */
  platforms: Array<string | { platform: string; [k: string]: unknown }>
}

/** A new platform declared by the plugin, with its endpoints. */
export interface ReviewPlatform {
  id: string
  label?: LText
  endpoints: PlatformEndpoint[]
}

export interface PluginReview {
  /** The plugin id; display_id is how people see it (manifest.DisplayID). */
  plugin_key: string
  display_id: string
  version: string
  name: LText
  publisher: string
  trust: Trust
  signature_status: SignatureStatus
  /** '' for a pre-install review (review-upload, review-from-market): nothing is registered. */
  consent_status?: string
  host_compat_ok: boolean
  host_compat?: string
  /** The package reviewed: an install sends it back in its consent (package_sha256). */
  package_sha256?: string
  package_size?: number
  /** An upgrade: the version installed now. */
  upgrade_from?: string
  capabilities: Array<string | { id: string }>
  /** Derived from platforms[].endpoints. */
  gateway_endpoints: Array<Record<string, any>>
  /** New platforms declared by the plugin (CONTRACTS §13). */
  platforms?: ReviewPlatform[]
  /** Account types declared by the plugin (top level, any plugin). */
  account_types?: ReviewAccountType[]
  hooks: Array<Record<string, any>>
  jobs: Array<Record<string, any>>
  events: Array<string | Record<string, any>>
  routes: Array<Record<string, any>>
  menus: Array<Record<string, any>>
  user_permissions: ReviewUserPermission[]
  /** The plugin's permissionGroups, sorted. */
  permission_groups?: PermissionGroup[]
  /** The matrix columns, worked out for the viewer: a review differs per caller. */
  role_columns?: ReviewRoleColumn[]
  /** Upgrades: the keys this version no longer declares (kept on their holders, not in force); holders left out for a viewer without role:read (C4). */
  removed_user_permissions?: Array<{ key: string; label: LText; holders?: string[] }>
  database?: { migrations: string[] } | null
  resources?: Record<string, any> | null
  external_services: string[]
  host_permissions: HostPermissionReview[]
  /** The tables outside the plugin's own it asks for (database.access); left out when none. */
  database_access?: DatabaseAccess[]
  /** The version's migration scripts and whether the consent runs them. */
  database_migrations?: ReviewMigration[]
  diff?: { added: ReviewDiffItem[]; widened: ReviewDiffItem[]; removed: ReviewDiffItem[] } | null
  /** Role grants the new permissions get without overrides (defaults, inheritFrom holders). */
  new_role_grants?: PluginRoleGrant[]
  /** One of them needs consent: the upgrade is not carried over. */
  role_grants_need_consent?: boolean
  /** Granting the db.schema asked for takes plugin:grant:db_schema_unconfined. */
  needs_db_schema_unconfined?: boolean
  /** Fixed statement for a plugin declaring account types: it receives every request in full. Not a permission. */
  request_access?: LText
  /** The converters the version declares, each with what installing it would change. */
  converters?: ReviewConverter[]
  /** The account types whose answers the plugin writes itself. */
  answer_modes?: PluginAnswerMode[]
  /** What the version does to answers and conversions; `new` ones of a high level need their own acknowledgement. */
  risks?: ReviewRisk[]
  /** Converters that would not be in force as chosen now. */
  warnings?: ConverterWarning[]
}

/** An account type's answer mode on a platform. */
export interface PluginAnswerMode {
  account_type: string
  platform: string
  answer: AnswerMode
}

export interface ReviewRisk {
  code: 'answer_plugin' | 'converter' | string
  level: 'low' | 'medium' | 'high' | string
  /** Not in the version approved now; all true on a first install. */
  new: boolean
  message: string
}

/** A converter left out of force by an install, or a choice the install did not take. */
export interface ConverterWarning {
  code: 'converter_duplicate' | 'builtin_replace_unconfirmed' | string
  protocol: string
  side: ConverterSide
  owner: string
  provider: string
  state: ConverterState
  message: string
}

/** The converter choices of an install, an upgrade or a consent: "<protocol>/<side>" → choice; absent keeps every current provider. */
export interface ConverterChoices {
  converter_choices?: Record<string, ConverterChoiceOption>
  confirm_builtin?: boolean
}

/** A converter a plugin declares, as its list and detail show it. */
export interface PluginConverter {
  protocol: string
  side: ConverterSide
  state: ConverterState
  reason?: ConverterReason | ''
  owner: string
  active_provider: string
}

export interface PluginAdvisory {
  code: string
  message: string
}

/** A role column of the consent matrix (review role_columns), for the viewer. */
export interface ReviewRoleColumn {
  key: string
  name: LText
  builtin: boolean
  superuser: boolean
  /** The viewer may name the role in the consent. */
  nameable: boolean
  reason?: ConsentDenyReason
}

/** Why the viewer may not name a role (column) or cell of the consent matrix. */
export type ConsentDenyReason = 'superuser_role' | 'not_editable' | 'not_assignable' | 'held' | 'role_define' | 'critical'

/** One permission × role cell of the consent review, for the viewer. */
export interface ReviewCell {
  /**
   * Canonical suffixes granted when the consent does not override the row: []
   * none, [""] all, "own", "value/input", "flow/3". Left out on revived and
   * renamed rows for a viewer without role:read (C4: they would tell who
   * holds the old key).
   */
  grant?: string[]
  /** The viewer may name this cell (critical rows included in the server's answer). */
  nameable: boolean
  reason?: ConsentDenyReason
  /** Its default or inherited grant waits for a super admin's review (D2). */
  withheld: boolean
}

/** A user permission a plugin version declares (consent review). */
export interface ReviewUserPermission {
  /** Local key. */
  key: string
  label: LText
  description?: LText
  risk: PermRisk
  group?: string
  /** Local keys. */
  requires?: string[]
  scope?: PluginScopeDecl
  /** The plugin's suggestion: role → canonical suffixes ("" all), shaped as cells[].grant. */
  defaults?: Record<string, string[]>
  inherit_from?: string[]
  /** Not in the catalog yet: the consent creates it, and only then do roles named for it apply. */
  new?: boolean
  /** Removed in the version before, declared again: comes back with its grants (D6); shown only. */
  revived?: boolean
  /** inheritFrom names a held key: granted by inheritance, not by defaults. */
  renamed?: boolean
  /** Every role of role_columns. */
  cells?: Record<string, ReviewCell>
}

/** One role grant of a plugin permission (CONTRACTS P4C). */
export interface PluginRoleGrant {
  /** The version whose consent withheld it (the list to review). */
  version?: string
  /** Qualified permission key. */
  permission: string
  role: string
  /** Canonical suffix, "" for all. */
  scope?: string
  risk: PermRisk
  via: 'default' | 'inherit' | 'override'
  needs_consent: boolean
  /** The caller may name the role. */
  nameable?: boolean
  /** Held back for a super admin's review (D2). */
  withheld?: boolean
}

/**
 * A cell of POST …/consent new_permission_roles: true for an unscoped
 * permission, else its scopes: "*", "own", "value/<key>", "<resource>/<id>".
 */
export type ManifestGrant = true | string[]

/**
 * POST …/consent new_permission_roles: local key → role → grant. A listed key
 * overrides its whole row for the roles the caller may name: a role left out
 * gets nothing, {} gives it to none.
 */
export type NewPermissionRoles = Record<string, Record<string, ManifestGrant>>

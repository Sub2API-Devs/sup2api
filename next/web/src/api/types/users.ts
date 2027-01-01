import type { SegmentRef } from '../pricing'
import type { LText, Money, RateLimited } from './common'

// ------------------------------------------------------------------ users, roles, permissions

/** The rate caps of a user hold over all of its API keys together. */
export interface User extends RateLimited {
  id: number
  email: string
  display_name: string
  status: string
  roles?: string[] // assumed
  balance?: Money // assumed
  /** The user group the user is priced by (api/pricing.ts). */
  segment?: SegmentRef
  /** The user above this one (users.owner_id, CONTRACTS §103.3): its team covers this user; null for none. */
  owner_id?: number | null
  /** Email of the owner, kept after the user was deleted. */
  owner_email?: string | null
  /** Overdraft limit in USD (users.overdraft_limit, CONTRACTS §25.8): null follows the billing setting max_overdraft_per_user. Returned by the user detail. */
  overdraft_limit?: Money | null
  last_login_at?: string | null
  created_at?: string
}

export interface Role {
  id: number
  key: string
  name: LText
  description?: LText
  builtin: boolean
  superuser: boolean
  permission_keys?: string[]
  /** Roles the holders manage: may assign, and may act on users holding (CONTRACTS §15.7, §43.6). */
  assignable_role_keys?: string[]
  /** Also every custom role, except the ones the holder itself holds. */
  assign_custom?: boolean
  user_count?: number
  member_count?: number // deprecated alias
  /**
   * The role's revision (C1), moved by every change to the role: its writes
   * (permissions, name, assignable list, reset) carry it back and are
   * refused with 409 version_conflict once the role changed meanwhile.
   */
  revision?: number
}

/** One role of GET /me/assignable-roles: on the caller's managed list (CONTRACTS §43.6). */
export interface AssignableRole {
  key: string
  name: LText
  builtin: boolean
  /** What the role carries is within the caller: assigning it passes. */
  grantable: boolean
  missing?: string[]
  missing_assignable?: string[]
  missing_assign_custom?: boolean
}

/**
 * How much a user permission lets its holder do (UI 3.16): sensitive touches
 * money, credentials, users' own text or bans; critical gets around a
 * security control and only the super admin grants it at install (the core's
 * super-only keys). Plugin host permissions rank risk on their own scale
 * (HostPermissionReview.risk).
 */
export type PermRisk = 'low' | 'sensitive' | 'critical'

/** A plugin's permissionGroups entry: the heading its permissions show under in the editors. */
export interface PermissionGroup {
  key: string
  label: LText
  sort: number
}

/**
 * The scope a plugin permission declares (manifest.PermissionScope as is),
 * the same in GET /permissions and the consent review: the action takes "*",
 * "own" (when own) or "<resource>/<value>".
 */
export interface PluginScopeDecl {
  /** The resource, without "plugin:"; "value" for a static enum (the server always fills it). */
  resource: string
  /** The rows the holder created can be granted ("own"). */
  own?: boolean
  /** The plugin route listing candidates; shown only: the console asks GET /plugins/:key/scope-options. */
  options?: string
  /** A static enum: granted as "value/<key>". */
  values?: Array<{ key: string; label: LText }>
}

export interface PermissionItem {
  key: string
  label: LText
  /** What it allows (core catalog); shown as a hint. */
  description?: LText
  /** Core keys: super-only → critical, sensitive → sensitive, the rest low. */
  risk: PermRisk
  /** Using it needs a step-up verification each time (CONTRACTS §80.2); shown only. */
  step_up?: boolean
  /**
   * The resource its scope ranges over: "account", "proxy" (CONTRACTS §21),
   * "plugin:<resource>" ("plugin:value" for an enum); "" for none.
   */
  scope_type?: string
  /** Plugin scoped keys only. */
  scope?: PluginScopeDecl
  /** The plugin's permission group key (plugin keys only). */
  group?: string
  /** Soft dependencies (full keys): keys it is of little use without, of the same scope; editor hints only. */
  requires?: string[]
  /** The plugin's suggestion (plugin keys only, never critical ones): built-in role → full canonical keys, comparable with permission_keys as is. */
  defaults?: Partial<Record<'admin' | 'operator' | 'supplier' | 'user', string[]>>
  status: string // active | disabled | removed | staged
}

export interface PermissionModule {
  module: string
  label: LText
  source: string // core | plugin
  plugin_key?: string | null
  status: string
  /** Plugin modules only, sorted; the permissions come ordered by group, then sort. */
  groups?: PermissionGroup[]
  permissions: PermissionItem[]
}

/** One role of GET/PUT /permissions/plugins/:plugin (authz PluginRoleRow). */
export interface PluginRoleRow {
  id: number
  key: string
  name: LText
  builtin: boolean
  superuser: boolean
  /** The caller may change the role (editableRole); the super admin role never is. */
  editable: boolean
  denied?: 'superuser_role' | 'not_editable' | 'not_assignable'
  /** The role's revision (C1): the PUT carries it back per role (409 version_conflict once the role changed). */
  revision?: number
  /** The role's keys of this plugin, removed ones included. */
  permission_keys: string[]
}

/**
 * GET /permissions/plugins/:plugin (role:read), and the answer of its PUT
 * (role:define, body {roles: {role: keys[]}}: replaces only the listed roles'
 * keys of this plugin; a 403 adds details.role).
 */
export interface PluginRoleMatrix {
  plugin_key: string
  module: PermissionModule
  roles: PluginRoleRow[]
}

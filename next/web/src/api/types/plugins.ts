import type { SignatureStatus } from '../pluginKeys'
import type { LText } from './common'
import type { PluginAdvisory, PluginAnswerMode, PluginConverter, PluginRoleGrant } from './pluginReview'

// ------------------------------------------------------------------ plugins

export type Trust = 'official' | 'verified' | 'community' | 'unsigned' | string

/** An exclusive resource the plugin declares but this node's generation did not give it. */
export interface ResourceConflict {
  resource: string
  id: string
  reason: string
}

export interface PluginSummary {
  /** The manifest declares native ui.settings: the plugins list links to them (consoleSettingsPath). */
  has_settings?: boolean
  /** Role grants an automatic (built-in) upgrade held back for review (CONTRACTS P4C). */
  role_grants_to_review?: PluginRoleGrant[]
  /** Non-empty: the plugin is abnormal (another plugin claimed a resource first, or the core holds it). */
  resource_conflicts?: ResourceConflict[]
  /** The plugin id (manifest.PluginID: the bare key of a sub2api plugin, "_<publisher>__<key>" otherwise). */
  key: string
  /** manifest.DisplayID of key: "codex" or "erio/codex". */
  display_id: string
  name: LText
  status: string
  /** Ships with the image: can be disabled, not uninstalled. */
  builtin?: boolean
  status_reason?: string
  active_version?: string | null
  desired_version?: string | null
  publisher: string
  trust?: Trust
  /** The current version's signature status: `indexed` for a version installed from the store. */
  signature_status?: SignatureStatus
  /** Live nodes of the cluster; nodes that did not report the plugin count as `absent`. */
  node_summary?: { total: number; states: Record<string, number> }
  /** Set when nodes refuse to load the plugin (built for an older plugin contract). */
  refusal?: PluginRefusal | null
  /** Manifest icon of the current version: `text:<label>` or a package path below `asset_base`. */
  icon?: string
  asset_base?: string
  /** The converters the current version declares, with whether each is in force. */
  converters?: PluginConverter[]
  /** The account types whose answers the plugin writes itself. */
  answer_modes?: PluginAnswerMode[]
  /** The SDK version the plugin reports. */
  sdk_version?: string
  /** Known problems of that SDK version; they warn, they do not block. */
  advisories?: PluginAdvisory[]
}

/** Why the nodes refuse to load a plugin version; `message` is the runtime's own text. */
export interface PluginRefusal {
  /** `outdated_contract`: built for an older plugin contract. */
  code: string
  version: string
  host_version: string
  protocol_version: number
  /** The first core release of the current plugin protocol: a version built for it loads on this core. */
  first_core_version: string
  message: string
}

export interface RolloutNode {
  node_id: string
  boot_id: string
  state: string
  error: string
}

export interface Rollout {
  id: number
  plugin_key: string
  action: string
  from_version: string
  target_version: string
  phase: string
  coordinator: string
  error: string
  nodes: RolloutNode[]
}

export interface UIPluginPage {
  type: 'iframe' | 'native'
  title?: LText
  src?: string
  component?: string
  /**
   * The page's sections, shown in the sidebar while the page is open
   * (manifest Page.Nav, UI 3.14): each item opens `?tab=<key>`. The core has
   * already dropped the items the caller may not see.
   */
  nav?: UIPageNav
}

/** A page's sidebar sections (manifest Page.Nav). */
export interface UIPageNav {
  groups: UIPageNavGroup[]
}

export interface UIPageNavGroup {
  key: string
  label: LText
  items: UIPageNavItem[]
}

export interface UIPageNavItem {
  key: string
  label: LText
  icon?: string
  /** Sent as declared; the core has already filtered by them. */
  permission?: string
  corePermission?: string
}

/**
 * A plugin's declarative account action (manifest `ui.accountActions`,
 * CONTRACTS §23.3 UI 3.6, `component` UI 4.5): a row menu entry opening
 * `component` when declared (or else POSTing the account id to `route`), and,
 * with `bulk` + `route`, a bulk bar entry POSTing the selected account ids.
 */
export interface PluginAccountAction {
  id: string
  label: LText
  icon?: string
  /** Plugin-local permission key, the same as the route's. */
  permission: string
  /** `POST <path>`, one of the plugin's admin routes (optional when `component` is declared without `bulk`). */
  route?: string
  /** Registered native component opened on a single-row click (UI 4.5). */
  component?: string
  bulk?: boolean
  /** Confirmation text; `{n}` is the number of accounts. */
  confirm?: LText
  danger?: boolean
  /** Which rows offer it: `editable` (default) only those the caller may update, `all` every row shown; orphaned accounts never. */
  visibleFor?: 'editable' | 'all'
  /** Only rows of these account types of the plugin (UI 3.8; every row when absent). */
  accountTypes?: string[]
}

/** manifest ui.slots[] as GET /ui/plugins hands it down. */
export interface UIPluginSlot {
  slot: string
  component: string
  permission?: string
  /** account.editor.section: the navigation entry. */
  label?: LText
  icon?: string
  /** account.editor.section, account.detail.tabs and account.list.quota (UI 3.8): only for these account types of the plugin (all when absent). */
  accountTypes?: string[]
}

export interface UIPlugin {
  /** The plugin id; display_id is how people see it (manifest.DisplayID). */
  key: string
  publisher: string
  display_id: string
  version: string
  name?: LText
  asset_base: string
  menus: Array<{ id: string; section: string; label: LText; icon?: string; page: string; permission?: string; order?: number }>
  pages: Record<string, UIPluginPage>
  slots: UIPluginSlot[]
  account_actions?: PluginAccountAction[]
  native_entry: string
  trust: Trust
  host_ui_compat?: string
}

export interface NodeInfo {
  node_id: string
  boot_id: string
  addr: string
  host_version: string
  /** os-arch of the node, e.g. linux-amd64 (CONTRACTS §146); absent from older cores. */
  platform?: string
  started_at: string
  last_heartbeat: string
  plugins: Record<string, string | Record<string, any>>
  /** What the node's plugin sandbox enforces (CONTRACTS §43.8); absent from older cores. */
  plugin_sandbox?: PluginSandboxStatus
}

export interface PluginSandboxStatus {
  /** Plugins run under plugin-exec (Linux, not development mode). */
  wrapped: boolean
  /** SUB2API_PLUGIN_LANDLOCK. */
  landlock: boolean
  landlock_abi: number
  /** Landlock layers in force: fs, fs_truncate, tcp, scope, unix, udp. */
  active: string[]
  missing: string[]
}

export interface Publisher {
  id: number
  name: string
  trust_level: string
  status: string
  created_at: string
  revoked_at?: string | null
  keys?: Array<{ key_id: string; public_key: string; status: string; not_before?: string | null; not_after?: string | null; created_at?: string }>
}

// ------------------------------------------------------------------ plugin egress (CONTRACTS §14.2)

/** Egress logs aggregated per destination (GET /plugins/:key/egress `summary`). */
export interface EgressSummaryRow {
  host: string
  port?: number | null
  count: number
  ok?: number
  denied?: number
  errors?: number
  bytes_in: number
  bytes_out: number
  last_at?: string | null
}

/** A host the plugin ever connected to (`domains`). */
export interface EgressDomain {
  host: string
  first_seen_at: string
  last_seen_at: string
  connections: number
  /** First seen within the last 24 hours. */
  new: boolean
}

/** One egress connection; result is "open" while the connection is alive. */
export interface EgressLogRow {
  id?: number
  node_id?: string
  network?: string
  host: string
  port?: number
  started_at?: string
  duration_ms?: number | null
  bytes_in?: number | null
  bytes_out?: number | null
  result?: 'open' | 'ok' | 'denied' | 'error' | string
  error?: string
  closed_at?: string | null
}

export interface EgressReport {
  from?: string
  to?: string
  summary?: EgressSummaryRow[]
  domains?: EgressDomain[]
  items?: EgressLogRow[]
}

/** Response of DELETE /plugins/:key (CONTRACTS §14.3). */
export interface UninstallResult {
  /** Accounts soft-deleted with purge_accounts=true. */
  accounts_deleted: number
}

import { toFieldPath } from '@sub2api/host'
import type { Rule, RuleContext, Rules } from '@sub2api/ui'
import { jevPayload } from './host'
import type { SectionKey } from './nav'
import type { JevQuestions, PluginSettings } from './types'

// The moderation settings (CONTRACTS §72.10) as the settings pages edit
// them (CONTRACTS §72.15, §75.5): every key with its kind, default and
// limits (SETTINGS), and the sections of each settings page in order
// (SECTIONS). Labels, help and option names are the messages
// settingsTab.field.<key>.*, settingsTab.section.<id>.* and
// settingsTab.option.<key>.<value>. The plugin's ValidateSettings
// (settings_check.go) holds the same limits and is the final check; the
// rules here only give feedback while typing.
//
// The plugin cannot rewrite its stored settings, so the page brings them to
// the current keys (currentSettings) before it shows or saves them: a key
// SETTINGS does not list is dropped (ValidateSettings refuses it), and the
// value of a retired key is folded into the key that replaced it while that
// was never stored (RETIRED); the 0.1 API key is dropped too (LEGACY_KEY).
// The values of the keys a page does not edit go back as stored
// (settingsMerge.ts).

/** How a setting is edited. */
export type SettingKind = 'integer' | 'decimal' | 'duration' | 'enum' | 'switch' | 'text' | 'url' | 'secret' | 'jev' | 'hidden'
/** Units shown after a number (settingsTab.unit.*). */
export type SettingUnit = 'days' | 'hours' | 'chars' | 'MiB' | 'ms' | 'percent'

export interface SettingSpec {
  kind: SettingKind
  default: unknown
  /** integer / decimal / duration: bounds */
  min?: number
  max?: number
  /** text / url / secret: the most characters */
  maxLength?: number
  /** enum: the values, in the order shown */
  options?: readonly string[]
  unit?: SettingUnit
  /** settingsTab.field.<key>.help exists */
  help?: true
  /** settingsTab.field.<key>.details exists (a longer explanation behind a toggle) */
  details?: true
  /** decimal: the step of the input */
  step?: number
}

export const DEFAULT_BLOCK_MESSAGE = 'Your request was blocked by content moderation. Please revise your input and try again.'
/** notify_webhook_url: empty, or an http(s) address without spaces. */
export const WEBHOOK_URL = /^$|^https?:\/\/\S+$/

const int = (min: number, max: number, def: number, more: Partial<SettingSpec> = {}): SettingSpec => ({ kind: 'integer', min, max, default: def, help: true, ...more })
const days = (min: number, max: number, def: number, more: Partial<SettingSpec> = {}) => int(min, max, def, { unit: 'days', ...more })
const toggle = (def: boolean, more: Partial<SettingSpec> = {}): SettingSpec => ({ kind: 'switch', default: def, help: true, ...more })
const choice = (options: readonly string[], more: Partial<SettingSpec> = {}): SettingSpec => ({ kind: 'enum', options, default: options[0], help: true, ...more })
const NO_HELP = { help: undefined }
const ratio = (def: number, more: Partial<SettingSpec> = {}): SettingSpec => ({ kind: 'decimal', min: 0, max: 1, step: 0.01, default: def, help: true, ...more })

/** Every setting (31 keys), the keys the plugin accepts (settings_check.go settingsRules). */
export const SETTINGS = {
  enabled: toggle(false),
  fail_policy: choice(['open', 'close_pre']),
  block_status: int(400, 599, 403),
  block_message: { kind: 'text', maxLength: 500, default: DEFAULT_BLOCK_MESSAGE, help: true },
  auto_watch: toggle(true),
  watch_days: days(1, 365, 30),
  error_rate_alert_percent: int(0, 100, 5, { unit: 'percent' }),
  notify_webhook_url: { kind: 'url', maxLength: 1000, default: '', help: true },
  notify_webhook_secret: { kind: 'secret', maxLength: 200, default: '', help: true },
  record_pass: toggle(false),
  store_text: toggle(true, { details: true }),
  hit_retention_days: days(1, 3650, 180, NO_HELP),
  other_retention_days: days(1, 3650, 30),
  stats_retention_days: int(7, 3650, 90),
  max_concurrency: int(1, 256, 16),
  queue_size: int(1, 100000, 1000, { details: true }),
  ttft_timeout_ms: int(1000, 60000, 10000, { unit: 'ms', details: true }),
  verdict_cache_days: days(0, 30, 7, { details: true }),
  input_max_chars: int(256, 100000, 12000, { unit: 'chars' }),
  input_max_chunks: int(1, 32, 8),
  input_max_images: int(0, 32, 8),
  max_inflight_mb: int(16, 4096, 128, { unit: 'MiB' }),
  min_chars: int(0, 1000, 2, { unit: 'chars' }),
  // The similarity block (0.16.0): its switch and thresholds; each scheme
  // chooses off / shadow / enforce (PUT /bindings sim_mode).
  sim_enabled: toggle(false),
  sim_block_threshold: ratio(0.85),
  sim_review_threshold: ratio(0.5),
  sim_containment: ratio(0.9),
  sim_confirmed_threshold: ratio(0.8),
  sim_min_shingles: int(1, 1000, 30),
  // Retired in 0.16.0 (enabled and the binding modes replaced it), kept as
  // stored for the 0.15.x nodes of a rolling upgrade or a rollback.
  mode: { kind: 'hidden', default: undefined },
  api_key: { kind: 'hidden', maxLength: 1000, default: '' }
} satisfies Record<string, SettingSpec>

export type SettingKey = keyof typeof SETTINGS
const SPECS: Readonly<Record<string, SettingSpec>> = SETTINGS
export const specOf = (key: string): SettingSpec => SPECS[key]

/** The default of a setting. */
export const settingDefault = (key: string): unknown => SPECS[key]?.default

/** A setting as stored, else its default. */
export const settingValue = (s: PluginSettings | null | undefined, key: string): unknown => s?.values?.[key] ?? settingDefault(key)

/** A group of settings on a settings page; id names its messages (settingsTab.section.<id>). */
export interface SettingSection {
  id: string
  /** the settings page (nav.ts) or the watch list's rules block ('watch') */
  page: SectionKey
  /** settingsTab.section.<id>.description exists */
  description?: true
  /** folded until opened (the advanced settings) */
  collapsed?: true
  keys: readonly SettingKey[]
}

/**
 * The sections of the settings page (nav.ts settings, 0.16.0: one page) and
 * of the watch list's rules block (page watch), in the order shown. Every
 * accepted key is in one section, except mode and api_key (hidden).
 */
export const SECTIONS: readonly SettingSection[] = [
  { id: 'master', page: 'settings', description: true, keys: ['enabled'] },
  { id: 'cache', page: 'settings', description: true, keys: ['verdict_cache_days', 'sim_enabled', 'sim_block_threshold', 'sim_review_threshold'] },
  { id: 'simAdvanced', page: 'settings', collapsed: true, keys: ['sim_containment', 'sim_confirmed_threshold', 'sim_min_shingles'] },
  { id: 'input', page: 'settings', description: true, keys: ['min_chars', 'input_max_chars', 'input_max_chunks', 'input_max_images'] },
  { id: 'response', page: 'settings', description: true, keys: ['block_status', 'block_message'] },
  { id: 'records', page: 'settings', description: true, keys: ['record_pass', 'store_text', 'hit_retention_days', 'other_retention_days', 'stats_retention_days'] },
  {
    id: 'advanced',
    page: 'settings',
    description: true,
    collapsed: true,
    keys: ['fail_policy', 'max_concurrency', 'queue_size', 'max_inflight_mb', 'ttft_timeout_ms', 'error_rate_alert_percent', 'notify_webhook_url', 'notify_webhook_secret']
  },
  { id: 'watch', page: 'watch', keys: ['auto_watch', 'watch_days'] }
]

/** The sections of one settings page. */
export const sectionsOf = (page: string) => SECTIONS.filter((g) => g.page === page)

/** The keys a page edits: the keys of its sections. */
export const pageKeys = (page: string): SettingKey[] => sectionsOf(page).flatMap((g) => g.keys)

/**
 * The stored 0.1 API key: no longer read, listed in the manifest's
 * ui.settings.secrets only so the core keeps masking it in GET /settings.
 * currentSettings drops it, so every save removes it (a key absent from the
 * PUT is deleted; the plugin refuses it, and a caller with only
 * moderation:manage would otherwise be asked to re-enter it, §75.1).
 *
 * Transitional: 0.12.1's settings form declared it and kept a stored one on
 * every save, so stored settings may still hold it. Remove it, and the
 * manifest's secret, in the first release after every deployment has saved
 * its moderation settings once under 0.13.0 (CONTRACTS §72.10).
 */
export const LEGACY_KEY = 'api_key'
export const CACHE_DAYS_KEY = 'verdict_cache_days'
const DAY_SECONDS = 86400
/** The old maximum of cache_ttl_seconds, 604800 s, in days. */
const CACHE_TTL_MAX_DAYS = 7
const HIT_DAYS = { default: Number(SETTINGS.hit_retention_days.default), max: Number(SETTINGS.hit_retention_days.max) }

/** A finite number through f, else undefined (nothing to fold). */
const numberTo = (f: (n: number) => number) => (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? f(v) : undefined)

/**
 * Retired keys and the key that replaced each, with the conversion of a
 * stored value; the plugin reads them the same way until they are saved
 * (settings.go retiredKeys). Transitional, removed with retiredKeys: in the
 * first release after every deployment has saved its moderation settings
 * once under 0.13.0 (CONTRACTS §72.10).
 */
export const RETIRED: Readonly<Record<string, { key: SettingKey; convert: (v: unknown, stored: Record<string, unknown>) => unknown }>> = {
  // 0 = cache off, else whole days, rounded up, at most 7 (the old maximum of 604800 s)
  cache_ttl_seconds: { key: CACHE_DAYS_KEY, convert: numberTo((s) => (s > 0 ? Math.ceil(Math.min(s, CACHE_TTL_MAX_DAYS * DAY_SECONDS) / DAY_SECONDS) : 0)) },
  // 0.1 kept every record retention_days: the hits are kept at least as long
  retention_days: { key: 'hit_retention_days', convert: numberTo((d) => Math.max(HIT_DAYS.default, Math.min(HIT_DAYS.max, Math.round(d)))) },
  // 0.16.0: mode off was the master switch off (mode itself stays, hidden)
  mode: { key: 'enabled', convert: (v) => (typeof v === 'string' ? v !== 'off' : undefined) },
  // 0.16.0: the overturned and the error records are kept as long as the
  // longer of the two retentions was (an absent one counts as its old default)
  overturned_retention_days: { key: 'other_retention_days', convert: (_v, s) => otherRetention(s) },
  error_retention_days: { key: 'other_retention_days', convert: (_v, s) => otherRetention(s) }
}

/** other_retention_days of settings holding overturned_retention_days or error_retention_days (settings.go foldOtherRetention). */
function otherRetention(s: Record<string, unknown>): number | undefined {
  const o = s.overturned_retention_days
  const e = s.error_retention_days
  if (typeof o !== 'number' && typeof e !== 'number') return undefined
  const days = (v: unknown, def: number) => (typeof v === 'number' && Number.isFinite(v) ? Math.min(3650, Math.max(1, Math.round(v))) : def)
  return Math.max(days(o, 30), days(e, 7))
}

/**
 * The stored settings as the current keys read them: each retired value
 * folded into its new key when that was never stored, then every key
 * SETTINGS does not list dropped, and LEGACY_KEY.
 */
export function currentSettings(stored: Record<string, unknown>): Record<string, unknown> {
  const out: Record<string, unknown> = { ...stored }
  for (const [old, r] of Object.entries(RETIRED)) {
    const v = out[r.key] === undefined ? r.convert(stored[old], stored) : undefined
    if (v !== undefined) out[r.key] = v
  }
  for (const k of Object.keys(out)) if (k === LEGACY_KEY || !(k in SPECS)) delete out[k]
  return out
}

const clone = <T>(v: T): T => (v === undefined ? v : JSON.parse(JSON.stringify(v)))

/** The value each key shows: the stored one (currentSettings), else its default. */
export function displayValues(stored: Record<string, unknown>, keys: readonly string[]): Record<string, unknown> {
  return Object.fromEntries(keys.map((k) => [k, clone(stored[k] !== undefined ? stored[k] : settingDefault(k))]))
}

/**
 * A shown value as sent; undefined = removed (its default applies): null,
 * a number left empty, an empty webhook address or secret. The webhook
 * address is sent trimmed, the question set as jevPayload makes it (null:
 * the built-in set).
 */
export function sentValue(key: string, v: unknown): unknown {
  if (specOf(key)?.kind === 'jev') return v ? jevPayload(v as JevQuestions) : null
  if (v === undefined || v === null) return undefined
  switch (specOf(key)?.kind) {
    case 'integer':
    case 'decimal':
    case 'duration':
      return typeof v === 'string' && v.trim() === '' ? undefined : v
    case 'url':
      return typeof v === 'string' ? v.trim() || undefined : v
    case 'secret':
      return v === '' ? undefined : v
  }
  return v
}

/** The settings key of an API field path: "values.<key>[.<path>]", "values/<key>/…" or "<key>". */
export const settingsKey = (path: string) =>
  path
    .replace(/^values(?=[./]|$)/, '')
    .replace(/^[./]/, '')
    .replace(/\//g, '.')
    .split(/[.[]/)[0]

export const JEV_KEY = 'jev_default_set'
/** The paths of the question set's preamble and cells ('jev_default_set.items.<i>.<field>', a field the editor has a cell for). */
const JEV_CELL = new RegExp(`^${JEV_KEY}\\.(preamble|items\\.\\d+\\.(category|label|question|answer_yes|answer_no|threshold))$`)

/**
 * The form path of an API field path: the preamble and the cells of the
 * question set keep their whole path (the editor shows each at its cell,
 * jevRules), every other path - an unknown field of a question too - is its
 * settings key.
 */
export function settingsField(path: string): string {
  const p = toFieldPath(path)
  return JEV_CELL.test(p) ? p : settingsKey(path)
}

/** Limits of the question set (the plugin's ValidateSettings checks the same, with JevQuestions.Validate's row rules). */
export const JEV_LIMITS = { items: { min: 1, max: 32 }, preamble: 2000, label: 64, question: 2000, answer: 1000 } as const
const JEV_CATEGORY = /^[a-z0-9/_-]{1,64}$/

type Translate = (key: string, params?: Record<string, unknown>) => string

const blank = (s: unknown) => (typeof s === 'string' ? s.trim() : '') === ''

/** The row of a cell path ('jev_default_set.items.<i>.<field>'): its index, and the table's rows. */
function rowOf(ctx: RuleContext): { i: number; items: JevQuestions['items'] } {
  const i = Number(ctx.path.split('.')[2])
  return { i, items: (ctx.model[JEV_KEY] as JevQuestions).items }
}

/**
 * The rules of the question set, by cell (the editor shows each at its cell,
 * JevQuestionsEditor prop): the number of questions at the set itself, the
 * rest at the preamble and the cells of each question. openaiCategories (GET
 * /jev/default-questions) are the categories that need no label; every
 * other one is custom. A rule on another cell (a repeated category, a label
 * the category requires) is checked again when its own cell is.
 */
function jevRules(t: Translate, openaiCategories: readonly string[]): Rules {
  const L = JEV_LIMITS
  const row = `${JEV_KEY}.items.*`
  const answer: Rule = { max: L.answer, message: () => t('settingsTab.jev.answer', { n: L.answer }) }
  return {
    [JEV_KEY]: {
      validator: (v) => {
        const n = (v as JevQuestions | null)?.items.length
        return n !== undefined && (n < L.items.min || n > L.items.max) ? t('settingsTab.jev.items', L.items) : undefined
      }
    },
    [`${JEV_KEY}.preamble`]: { max: L.preamble, message: () => t('settingsTab.jev.preamble', { n: L.preamble }) },
    [`${row}.category`]: [
      { required: true, pattern: JEV_CATEGORY, message: () => t('settingsTab.jev.category') },
      {
        validator: (v, ctx) => {
          const { i, items } = rowOf(ctx)
          const first = items.findIndex((q) => q.category === v)
          return first < i ? t('settingsTab.jev.duplicate', { first: first + 1 }) : undefined
        }
      }
    ],
    [`${row}.label`]: [
      { max: L.label, message: () => t('settingsTab.jev.label', { n: L.label }) },
      {
        validator: (v, ctx) => {
          const { i, items } = rowOf(ctx)
          const c = items[i].category
          return JEV_CATEGORY.test(c ?? '') && !openaiCategories.includes(c) && blank(v) ? t('settingsTab.jev.labelRequired') : undefined
        }
      }
    ],
    [`${row}.question`]: { required: true, whitespace: true, max: L.question, message: () => t('settingsTab.jev.question', { n: L.question }) },
    [`${row}.answer_yes`]: answer,
    [`${row}.answer_no`]: answer,
    [`${row}.threshold`]: { validator: (v) => (Number(v) > 0 && Number(v) <= 1 ? undefined : t('settingsTab.jev.threshold')) }
  }
}

/** The rule of one key: its kind and limits (the question set's are jevRules'). */
function ruleOf(key: string, t: Translate): Rule | Rule[] {
  const s = specOf(key)
  switch (s.kind) {
    case 'integer':
    case 'duration':
      return { type: 'integer', min: s.min, max: s.max }
    case 'decimal':
      if (key === 'sim_review_threshold') return [{ type: 'number', min: s.min, max: s.max }, { validator: (v, ctx) => (Number(v) >= Number(ctx.model.sim_block_threshold ?? settingDefault('sim_block_threshold')) ? t('settingsTab.reviewBelowBlock') : undefined) }]
      return { type: 'number', min: s.min, max: s.max }
    case 'enum':
      return { enum: s.options }
    case 'switch':
      return { type: 'boolean' }
    case 'url':
      return [{ type: 'string', max: s.maxLength }, { validator: (v) => (typeof v === 'string' && !WEBHOOK_URL.test(v.trim()) ? t('settingsTab.invalidUrl') : undefined) }]
  }
  return { type: 'string', max: s.maxLength }
}

/** The rules of a page's keys, the question set's cells too (openaiCategories: jevRules). */
export const settingRules = (keys: readonly string[], t: Translate, openaiCategories: readonly string[]): Rules =>
  Object.assign({}, ...keys.map((k) => (k === JEV_KEY ? jevRules(t, openaiCategories) : { [k]: ruleOf(k, t) })))

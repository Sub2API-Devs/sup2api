import { describe, expect, it } from 'vitest'
import { effectScope } from 'vue'
import { useForm } from '@sub2api/ui'
import { currentSettings, displayValues, JEV_KEY, JEV_LIMITS, LEGACY_KEY, pageKeys, RETIRED, SECTIONS, sectionsOf, sentValue, SETTINGS, settingDefault, settingRules, settingsField, settingsKey, specOf } from './settingsForm'
import { NAV_GROUPS } from './nav'
import { mergeSettings, type PageValues } from './settingsMerge'

const MASK = '******'
/** Keys removed (0.11.0, 0.16.0) that settings stored before may still hold. */
const REMOVED = [
  'allowlist_user_ids', 'blocklist_user_ids', 'exempt_user_ids', 'base_url', 'model', 'categories', 'group_ids', 'retention_days', 'on_error', 'analysis_channel_id',
  'cache_ttl_seconds', 'ban_window_hours', 'escalate_violations', 'escalate_window_seconds', 'ban_threshold', 'ban_window_seconds', 'ban_duration_hours',
  'hit_replay', 'cache_entries', 'input_overflow', 'error_text_max_chars', 'record_overturned', 'record_errors', 'record_pass_input_message',
  'overturned_retention_days', 'error_retention_days', 'pass_retention_days', 'jev_default_set'
]
/** The keys of the settings page and the watch list's rules (0.16.0), in the order shown. */
const ORDER = [
  'enabled',
  'verdict_cache_days', 'sim_enabled', 'sim_block_threshold', 'sim_review_threshold', 'sim_containment', 'sim_confirmed_threshold', 'sim_min_shingles',
  'min_chars', 'input_max_chars', 'input_max_chunks', 'input_max_images',
  'block_status', 'block_message', 'record_pass', 'store_text', 'hit_retention_days', 'other_retention_days', 'stats_retention_days',
  'fail_policy', 'max_concurrency', 'queue_size', 'max_inflight_mb', 'ttft_timeout_ms', 'error_rate_alert_percent', 'notify_webhook_url', 'notify_webhook_secret',
  'auto_watch', 'watch_days'
]
/** The keys kept as stored on no page: the retired mode (0.15.x nodes read it) and the 0.1 API key. */
const HIDDEN = ['mode', 'api_key']

describe('the settings', () => {
  it('are the 31 keys of settings_check.go, every shown one once on a page in order, the others hidden', () => {
    expect(Object.keys(SETTINGS).sort()).toEqual([...ORDER, ...HIDDEN].sort())
    const shown = SECTIONS.flatMap((g) => g.keys)
    expect(new Set(shown).size).toBe(shown.length)
    expect(shown).toEqual(ORDER)
    for (const k of HIDDEN) expect(specOf(k).kind).toBe('hidden')
  })

  it('puts every section on the settings page of the sidebar, or the watch list rules, the advanced ones folded', () => {
    const pages = NAV_GROUPS.flatMap((g) => g.items.filter((i) => i.access === 'settings').map((i) => i.key as string))
    expect(pages).toEqual(['settings'])
    expect(SECTIONS.map((g) => `${g.page}/${g.id}${g.collapsed ? ' (folded)' : ''}`)).toEqual([
      'settings/master',
      'settings/cache',
      'settings/simAdvanced (folded)',
      'settings/input',
      'settings/response',
      'settings/records',
      'settings/advanced (folded)',
      'watch/watch'
    ])
    for (const p of pages) expect(sectionsOf(p).length).toBeGreaterThan(0)
  })

  it('shows the master switch first, and keeps the watch list rules to its two keys', () => {
    expect(SECTIONS[0].keys).toEqual(['enabled'])
    expect(pageKeys('watch')).toEqual(['auto_watch', 'watch_days'])
  })

  it('refuses a review band floor at or above the block threshold', () => {
    const scope = effectScope()
    const model = { sim_block_threshold: 0.8, sim_review_threshold: 0.8 }
    const rules = settingRules(['sim_block_threshold', 'sim_review_threshold'], (k) => k, [])
    expect(Array.isArray(rules.sim_review_threshold)).toBe(true)
    const [, check] = rules.sim_review_threshold as Array<{ validator: (v: unknown, ctx: unknown) => unknown }>
    expect(check.validator(0.8, { model, path: 'sim_review_threshold' })).toBe('settingsTab.reviewBelowBlock')
    expect(check.validator(0.5, { model, path: 'sim_review_threshold' })).toBeUndefined()
    scope.stop()
  })

  it('lists the new key of each retired one, and no longer the removed keys', () => {
    for (const [old, r] of Object.entries(RETIRED)) {
      // mode stays, hidden, for the 0.15.x nodes
      if (old !== 'mode') expect(SETTINGS).not.toHaveProperty(old)
      expect(SETTINGS).toHaveProperty(r.key)
    }
    for (const k of REMOVED) expect(SETTINGS).not.toHaveProperty(k)
  })
})

describe('currentSettings', () => {
  it('drops every key the plugin does not accept, and keeps the others', () => {
    const stored = { enabled: true, notify_webhook_secret: MASK, allowlist_user_ids: ['7'], exempt_user_ids: ['7'], base_url: 'https://old.example', analysis_channel_id: 5 }
    expect(currentSettings(stored)).toEqual({ enabled: true, notify_webhook_secret: MASK })
  })

  it('drops the 0.1 API key, masked or not', () => {
    for (const v of [MASK, 'sk-old']) expect(currentSettings({ enabled: true, [LEGACY_KEY]: v })).toEqual({ enabled: true })
  })

  it('folds cache_ttl_seconds into the cache days never stored: 0 = off, else whole days rounded up, at most 7', () => {
    const days = (ttl: unknown, s: Record<string, unknown> = {}) => currentSettings({ ...s, cache_ttl_seconds: ttl }).verdict_cache_days
    expect(days(0)).toBe(0)
    expect(days(600)).toBe(1)
    expect(days(86400)).toBe(1)
    expect(days(86401)).toBe(2)
    expect(days(604800)).toBe(7)
    expect(days(604801)).toBe(7)
    expect(days(86400 * 90)).toBe(7)
    expect(days(600, { verdict_cache_days: 14 })).toBe(14)
    expect(days('x')).toBeUndefined()
  })

  it('folds mode into enabled never stored, and keeps mode as stored', () => {
    expect(currentSettings({ mode: 'off' })).toEqual({ mode: 'off', enabled: false })
    expect(currentSettings({ mode: 'observe' })).toEqual({ mode: 'observe', enabled: true })
    expect(currentSettings({ mode: 'enforce', enabled: false })).toEqual({ mode: 'enforce', enabled: false })
  })

  it('folds the overturned and error retentions into other_retention_days never stored: the longer one', () => {
    expect(currentSettings({ overturned_retention_days: 10 })).toEqual({ other_retention_days: 10 })
    expect(currentSettings({ error_retention_days: 60 })).toEqual({ other_retention_days: 60 })
    expect(currentSettings({ error_retention_days: 3 })).toEqual({ other_retention_days: 30 })
    expect(currentSettings({ overturned_retention_days: 10, error_retention_days: 20 })).toEqual({ other_retention_days: 20 })
    expect(currentSettings({ overturned_retention_days: 10, other_retention_days: 5 })).toEqual({ other_retention_days: 5 })
  })

  it('drops the keys removed in 0.16.0', () => {
    expect(currentSettings({ ban_threshold: 3, hit_replay: 'whole', jev_default_set: null, record_errors: false, enabled: true })).toEqual({ enabled: true })
  })

  it('folds retention_days into hit_retention_days never stored: never below its default, at most its maximum', () => {
    expect(specOf('hit_retention_days')).toMatchObject({ default: 180, max: 3650 })
    const days = (v: unknown, s: Record<string, unknown> = {}) => currentSettings({ ...s, retention_days: v }).hit_retention_days
    expect(days(30)).toBe(180)
    expect(days(400)).toBe(400)
    expect(days(9999)).toBe(3650)
    expect(days(400, { hit_retention_days: 20 })).toBe(20)
    expect(days('x')).toBeUndefined()
  })

  it('leaves settings already current as they are', () => {
    const s = { enabled: true, mode: 'observe', verdict_cache_days: 3, other_retention_days: 9 }
    expect(currentSettings(s)).toEqual(s)
  })
})

describe('the save of the settings tab', () => {
  /** Settings stored by an older version: current keys, retired keys and removed ones. */
  const raw = {
    mode: 'observe',
    watch_days: 14,
    notify_webhook_url: MASK,
    notify_webhook_secret: MASK,
    api_key: MASK,
    base_url: 'https://old.example',
    categories: [{ id: 'illegal', description: 'x' }],
    blocklist_user_ids: ['8'],
    analysis_every_violations: 30,
    cache_ttl_seconds: 3600,
    ban_window_hours: 12,
    retention_days: 400,
    error_retention_days: 45
  }
  // the page loads, and saves over, the stored values brought to the current keys
  const stored = currentSettings(raw)
  const keys = SECTIONS.flatMap((g) => g.keys)
  const form = displayValues(stored, keys)
  const page = (shown: Record<string, unknown>): PageValues => Object.fromEntries(keys.map((k) => [k, sentValue(k, shown[k])]))
  const initial = page(form)
  const save = (edit: Record<string, unknown>) => mergeSettings(keys, stored, stored, initial, page({ ...form, ...edit }))
  const RETIRED_KEYS = Object.keys(RETIRED)

  it('shows the folded values of the retired keys, and defaults for keys never stored', () => {
    expect(form.verdict_cache_days).toBe(1)
    expect(form.enabled).toBe(true)
    expect(form.other_retention_days).toBe(45)
    expect(form.hit_retention_days).toBe(400)
    expect(form.block_status).toBe(403)
    expect(form.auto_watch).toBe(true)
    expect(form.notify_webhook_secret).toBe(MASK)
  })

  it('saves the settings brought to the current keys even when nothing was edited', () => {
    const m = save({})
    expect(m.changed).toEqual([])
    expect(m.values).toEqual({ mode: 'observe', enabled: true, watch_days: 14, notify_webhook_url: MASK, notify_webhook_secret: MASK, verdict_cache_days: 1, hit_retention_days: 400, other_retention_days: 45 })
    // differs from what is stored, so the page PUTs it (SettingsTab save)
    expect(JSON.stringify(m.values)).not.toBe(JSON.stringify(raw))
  })

  it('writes the changed keys, leaving every retired and removed key absent', () => {
    const m = save({ enabled: false, verdict_cache_days: 3 })
    expect(m.changed.sort()).toEqual(['enabled', 'verdict_cache_days'])
    expect(m.values).toEqual({ ...stored, enabled: false, verdict_cache_days: 3 })
    for (const k of [...RETIRED_KEYS.filter((k) => k !== 'mode'), ...REMOVED, LEGACY_KEY]) expect(m.values).not.toHaveProperty(k)
  })

  it('removes cleared cache days: the retired key is gone, so the default applies', () => {
    const m = save({ verdict_cache_days: null })
    expect(m.changed).toEqual(['verdict_cache_days'])
    expect(m.values).not.toHaveProperty('verdict_cache_days')
    expect(m.values).not.toHaveProperty('cache_ttl_seconds')
  })

  it('shows a cache turned off by the retired key as 0 days', () => {
    expect(displayValues(currentSettings({ cache_ttl_seconds: 0 }), ['verdict_cache_days'])).toEqual({ verdict_cache_days: 0 })
  })

  it('removes a number left empty, an empty webhook address and a cleared secret, so their defaults apply', () => {
    const m = save({ watch_days: undefined, notify_webhook_url: '  ', notify_webhook_secret: '' })
    expect(m.changed.sort()).toEqual(['notify_webhook_secret', 'notify_webhook_url', 'watch_days'])
    for (const k of m.changed) expect(m.values).not.toHaveProperty(k)
    expect(sentValue('watch_days', '')).toBeUndefined()
    expect(sentValue('block_message', '')).toBe('')
    expect(sentValue('notify_webhook_url', ' https://x ')).toBe('https://x')
  })
})

describe('the defaults', () => {
  // The plugin's DefaultSettings holds the same.
  it('are those of the plugin', () => {
    expect(Object.fromEntries(Object.keys(SETTINGS).map((k) => [k, settingDefault(k)]))).toEqual({
      enabled: false, fail_policy: 'open', block_status: 403, block_message: 'Your request was blocked by content moderation. Please revise your input and try again.',
      auto_watch: true, watch_days: 30, error_rate_alert_percent: 5, notify_webhook_url: '', notify_webhook_secret: '', record_pass: false, store_text: true,
      hit_retention_days: 180, other_retention_days: 30, stats_retention_days: 90,
      max_concurrency: 16, queue_size: 1000, ttft_timeout_ms: 10000, verdict_cache_days: 7, input_max_chars: 12000,
      input_max_chunks: 8, input_max_images: 8, max_inflight_mb: 128, min_chars: 2,
      sim_enabled: false, sim_block_threshold: 0.85, sim_review_threshold: 0.5, sim_containment: 0.9, sim_confirmed_threshold: 0.8, sim_min_shingles: 30,
      mode: undefined, api_key: ''
    })
  })
})

describe('the question set rules', () => {
  const t = (k: string, p?: Record<string, unknown>) => `${k}${p ? ' ' + JSON.stringify(p) : ''}`
  const row = { category: 'violence', label: '', question: 'q?', answer_yes: '', answer_no: '', threshold: 0.5 }
  const OPENAI = ['violence', 'hate']
  const set = (over: Record<string, unknown> = {}, rows = [row]) => ({ preamble: '', items: rows, ...over })
  /** The messages of the page's rules on a question set, by form path. */
  async function issues(v: unknown, openai = OPENAI): Promise<Record<string, string>> {
    const scope = effectScope()
    const form = scope.run(() => useForm({ model: () => ({ [JEV_KEY]: v }), update: () => {}, rules: settingRules([JEV_KEY], t, openai) }))!
    await form.validate()
    scope.stop()
    return { ...form.errors }
  }
  const cell = (i: number, field: string) => `${JEV_KEY}.items.${i}.${field}`

  it('accepts the built-in set (null) and a valid table, thresholds typed as text too', async () => {
    expect(await issues(null)).toEqual({})
    expect(await issues(set({}, [{ ...row, threshold: '1' as unknown as number }]))).toEqual({})
  })
  it('refuses what the settings form refused, the number of questions at the set and the rest at its cell', async () => {
    expect(await issues(set({}, []))).toEqual({ [JEV_KEY]: 'settingsTab.jev.items {"min":1,"max":32}' })
    const many = Array.from({ length: JEV_LIMITS.items.max + 1 }, (_, i) => ({ ...row, category: `c${i}`, label: 'L' }))
    expect(await issues(set({}, many))).toEqual({ [JEV_KEY]: 'settingsTab.jev.items {"min":1,"max":32}' })
    expect(await issues(set({ preamble: 'x'.repeat(2001) }))).toEqual({ [`${JEV_KEY}.preamble`]: 'settingsTab.jev.preamble {"n":2000}' })
    const at = async (i: number, field: string, over: Record<string, unknown>, message: string) =>
      expect(await issues(set({}, [row, { ...row, category: 'hate', ...over }]))).toEqual({ [cell(i, field)]: message })
    await at(1, 'category', { category: 'Bad' }, 'settingsTab.jev.category')
    await at(1, 'category', { category: 'x'.repeat(65) }, 'settingsTab.jev.category')
    await at(1, 'category', { category: '' }, 'settingsTab.jev.category')
    await at(1, 'label', { label: 'x'.repeat(65) }, 'settingsTab.jev.label {"n":64}')
    await at(1, 'question', { question: '' }, 'settingsTab.jev.question {"n":2000}')
    await at(1, 'question', { question: 'x'.repeat(2001) }, 'settingsTab.jev.question {"n":2000}')
    await at(1, 'answer_yes', { answer_yes: 'x'.repeat(1001) }, 'settingsTab.jev.answer {"n":1000}')
    await at(1, 'answer_no', { answer_no: 'x'.repeat(1001) }, 'settingsTab.jev.answer {"n":1000}')
    for (const threshold of [0, 1.01, Number.NaN, '']) await at(1, 'threshold', { threshold }, 'settingsTab.jev.threshold')
  })
  it('refuses what JevQuestions.Validate refuses: a repeated category, a custom one without a label, a blank question', async () => {
    expect(await issues(set({}, [row, { ...row, category: 'hate' }, row]))).toEqual({ [cell(2, 'category')]: 'settingsTab.jev.duplicate {"first":1}' })
    expect(await issues(set({}, [row, { ...row, category: 'custom/x' }]))).toEqual({ [cell(1, 'label')]: 'settingsTab.jev.labelRequired' })
    expect(await issues(set({}, [{ ...row, category: 'custom/x', label: ' \t' }]))).toEqual({ [cell(0, 'label')]: 'settingsTab.jev.labelRequired' })
    expect(await issues(set({}, [{ ...row, category: 'custom/x', label: 'X' }]))).toEqual({})
    expect(await issues(set({}, [row]), [])).toEqual({ [cell(0, 'label')]: 'settingsTab.jev.labelRequired' })
    expect(await issues(set({}, [{ ...row, question: ' \n ' }]))).toEqual({ [cell(0, 'question')]: 'settingsTab.jev.question {"n":2000}' })
    // as checkJevRow: a bad category is not checked for repeats, nor asks for a label
    expect(await issues(set({}, [{ ...row, category: 'Bad' }, { ...row, category: 'Bad' }]))).toEqual({ [cell(0, 'category')]: 'settingsTab.jev.category', [cell(1, 'category')]: 'settingsTab.jev.category' })
  })
})

describe('settingsField', () => {
  it('keeps the path of a cell of the question set, and maps every other to its settings key', () => {
    expect(settingsField('values/jev_default_set/items/2/label')).toBe('jev_default_set.items.2.label')
    expect(settingsField('values/jev_default_set/preamble')).toBe('jev_default_set.preamble')
    expect(settingsField('values/jev_default_set/items')).toBe('jev_default_set')
    expect(settingsField('values/jev_default_set/items/3')).toBe('jev_default_set')
    // a field the editor has no cell for (a stored table edited by hand)
    expect(settingsField('values/jev_default_set/items/0/legacy')).toBe('jev_default_set')
    expect(settingsField('values/block_status')).toBe('block_status')
  })
})

describe('settingsKey', () => {
  it('maps API field paths to the settings key', () => {
    expect(settingsKey('values/jev_default_set/items/3')).toBe('jev_default_set')
    expect(settingsKey('values.jev_default_set.items[0].question')).toBe('jev_default_set')
    expect(settingsKey('block_status')).toBe('block_status')
  })
})

describe('mergeSettings', () => {
  const KEYS = ['block_status', 'block_message', 'notify_webhook_secret', 'jev_default_set']
  const loaded = { block_status: 403, block_message: 'no', notify_webhook_secret: '******', jev_default_set: null, mode: 'observe' }
  const initial = { block_status: 403, block_message: 'no', notify_webhook_secret: '******', jev_default_set: null }

  it('writes only the keys this page changed, keeping later changes elsewhere', () => {
    const latest = { ...loaded, block_message: 'changed elsewhere', mode: 'enforce', other: 1 }
    const m = mergeSettings(KEYS, loaded, latest, initial, { ...initial, block_status: 451 })
    expect(m.changed).toEqual(['block_status'])
    expect(m.conflicts).toEqual([])
    expect(m.values).toEqual({ ...latest, block_status: 451 })
  })

  it('reports a key changed both here and elsewhere, and this page wins', () => {
    const latest = { ...loaded, block_status: 429 }
    const m = mergeSettings(KEYS, loaded, latest, initial, { ...initial, block_status: 451 })
    expect(m.conflicts).toEqual(['block_status'])
    expect(m.values.block_status).toBe(451)
  })

  it('removes a key emptied here (its default applies)', () => {
    const m = mergeSettings(KEYS, loaded, loaded, initial, { ...initial, block_message: undefined })
    expect(m.changed).toEqual(['block_message'])
    expect('block_message' in m.values).toBe(false)
  })

  it('keeps a stored secret (mask) and changes nothing when nothing was edited', () => {
    const m = mergeSettings(KEYS, loaded, loaded, initial, { ...initial })
    expect(m.changed).toEqual([])
    expect(m.values).toEqual(loaded)
  })

  it('compares structured values by content', () => {
    const set = { preamble: '', items: [{ category: 'a', threshold: 0.5 }] }
    const m = mergeSettings(KEYS, { ...loaded, jev_default_set: set }, { ...loaded, jev_default_set: set }, { ...initial, jev_default_set: set }, {
      ...initial,
      jev_default_set: { preamble: '', items: [{ category: 'a', threshold: 0.5 }] }
    })
    expect(m.changed).toEqual([])
  })
})

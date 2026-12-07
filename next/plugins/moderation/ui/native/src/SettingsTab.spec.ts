import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { ApiError, type PluginHost } from '@sub2api/host'
import { SField, SInput, SSecretInput, SSegmented, SSettingRow, SSwitch } from '@sub2api/ui'
import SettingsTab from './SettingsTab.vue'
import DurationInput from './DurationInput.vue'
import JevQuestionsEditor from './JevQuestionsEditor.vue'
import { setHost } from './host'
import { resetSessionCaches } from './session'

// The settings pages as a user edits them: what each save PUTs and what it
// refuses. The values below - the defaults, values the rules accept and
// values they refuse - are written out so that the pages keep to them (the
// plugin's ValidateSettings holds the same rules).

type Call = (path: string, body?: unknown) => Promise<unknown>
const coreGet = vi.fn<Call>()
const corePut = vi.fn<Call>()
const pluginGet = vi.fn<Call>()
const toast = vi.fn()
let stored: Record<string, unknown> = {}
const MASK = '******'
const ROW = { category: 'violence', label: '', question: 'q?', answer_yes: '', answer_no: '', threshold: 0.5 }
const BUILTIN = { preamble: 'builtin', items: [ROW] }

beforeEach(() => {
  stored = {}
  for (const f of [coreGet, corePut, pluginGet, toast]) f.mockReset()
  coreGet.mockImplementation(async () => ({ values: structuredClone(stored), secret_fields: ['api_key', 'notify_webhook_secret', 'notify_webhook_url'] }))
  corePut.mockImplementation(async () => ({ values: stored }))
  pluginGet.mockImplementation(async (path) => (path === '/jev/default-questions' ? { builtin: BUILTIN, builtin_version: 'v3', openai_categories: ['violence', 'hate'] } : []))
  const t = (key: string, p?: Record<string, unknown>) => (p ? `${key} ${JSON.stringify(p)}` : key)
  setHost({
    t,
    i18n: { t, text: (v: { zh?: string } | string) => (typeof v === 'string' ? v : (v?.zh ?? '')), formatNumber: String, locale: { value: 'zh' } },
    plugin: { key: 'moderation' },
    pluginApi: { get: pluginGet, post: vi.fn(), put: vi.fn(), del: vi.fn() },
    api: { get: coreGet, put: corePut },
    permissions: { superuser: () => true, has: () => true, hasAction: () => true },
    can: () => true,
    toast,
    confirm: vi.fn(async () => true)
  } as unknown as PluginHost)
})
afterEach(() => {
  resetSessionCaches()
  setHost(null)
})
enableAutoUnmount(afterEach)

/** The defaults of the settings (mode and sim_*: kept as stored, on no page). */
const DEFAULTS = {
  enabled: false, fail_policy: 'open', block_status: 403, block_message: 'Your request was blocked by content moderation. Please revise your input and try again.',
  auto_watch: true, watch_days: 30, error_rate_alert_percent: 5, notify_webhook_url: '', notify_webhook_secret: '', record_pass: false, store_text: true,
  hit_retention_days: 180, other_retention_days: 30, stats_retention_days: 90,
  max_concurrency: 16, queue_size: 1000, ttft_timeout_ms: 10000, verdict_cache_days: 7, input_max_chars: 12000,
  input_max_chunks: 8, input_max_images: 8, max_inflight_mb: 128, min_chars: 2,
  sim_enabled: false, sim_block_threshold: 0.85, sim_review_threshold: 0.5, sim_containment: 0.9, sim_confirmed_threshold: 0.8, sim_min_shingles: 30,
  mode: 'enforce', api_key: ''
}
/** Settings as GET returns them with every optional key set, but the 0.1 API key (secrets masked). */
const STORED = { ...DEFAULTS, notify_webhook_url: MASK, notify_webhook_secret: MASK } as Record<string, unknown>
delete STORED.api_key

// 0.16.0: one settings page (the advanced sections folded) and the watch
// list's rules block.
const PAGES = {
  settings: [
    'enabled',
    'verdict_cache_days', 'sim_enabled', 'sim_block_threshold', 'sim_review_threshold', 'sim_containment', 'sim_confirmed_threshold', 'sim_min_shingles',
    'min_chars', 'input_max_chars', 'input_max_chunks', 'input_max_images',
    'block_status', 'block_message',
    'record_pass', 'store_text', 'hit_retention_days', 'other_retention_days', 'stats_retention_days',
    'fail_policy', 'max_concurrency', 'queue_size', 'max_inflight_mb', 'ttft_timeout_ms', 'error_rate_alert_percent', 'notify_webhook_url', 'notify_webhook_secret'
  ],
  watch: ['auto_watch', 'watch_days']
} as const
type Page = keyof typeof PAGES

/** A value the rules accept for each key, other than its default. */
const LEGAL: Record<string, unknown> = {
  enabled: true, fail_policy: 'close_pre', block_status: 451, block_message: 'blocked', auto_watch: false, watch_days: 60, error_rate_alert_percent: 50,
  notify_webhook_url: 'https://hooks.example/new', notify_webhook_secret: 'new-secret', record_pass: true,
  store_text: false, hit_retention_days: 365, other_retention_days: 60,
  stats_retention_days: 30, max_concurrency: 32, queue_size: 5000, ttft_timeout_ms: 20000, verdict_cache_days: 0,
  input_max_chars: 1000, input_max_chunks: 4, input_max_images: 0,
  max_inflight_mb: 256, min_chars: 10,
  sim_enabled: true, sim_block_threshold: 0.9, sim_review_threshold: 0.6, sim_containment: 0.95, sim_confirmed_threshold: 0.7, sim_min_shingles: 50
}
/** Values the rules refuse (a switch offers no such value). */
const ILLEGAL: Record<string, unknown[]> = {
  fail_policy: ['bogus'],
  block_status: [399, 600, 400.5],
  block_message: ['x'.repeat(501)],
  watch_days: [0, 366, 1.5],
  error_rate_alert_percent: [-1, 101, 0.5],
  notify_webhook_url: ['ftp://x', 'https://a b', 'https://' + 'x'.repeat(993)],
  notify_webhook_secret: ['x'.repeat(201)],
  hit_retention_days: [0, 3651, 1.5],
  other_retention_days: [0, 3651, 1.5],
  stats_retention_days: [6, 3651, 7.5],
  max_concurrency: [0, 257, 1.5],
  queue_size: [0, 100001, 1.5],
  ttft_timeout_ms: [999, 60001, 1000.5],
  verdict_cache_days: [-1, 31, 0.5],
  input_max_chars: [255, 100001, 256.5],
  input_max_chunks: [0, 33, 1.5],
  input_max_images: [-1, 33, 0.5],
  max_inflight_mb: [15, 4097, 16.5],
  min_chars: [-1, 1001, 0.5],
  sim_block_threshold: [-0.1, 1.5],
  sim_review_threshold: [-0.1, 0.85, 0.9],
  sim_containment: [1.1],
  sim_min_shingles: [0, 1001, 1.5]
}
const SWITCHES = ['enabled', 'auto_watch', 'record_pass', 'store_text', 'sim_enabled']
const ENUMS = ['fail_policy']
const DURATIONS: string[] = []
const SECRETS = ['notify_webhook_url', 'notify_webhook_secret']
/** [page, key] of each key that table has values for. */
const pageKeysIn = (table: Record<string, unknown>) =>
  (Object.keys(PAGES) as Page[]).flatMap((page) => PAGES[page].filter((k) => k in table).map((k): [Page, string] => [page, k]))

type W = VueWrapper<any>
const row = (w: W, k: string) => w.findAllComponents(SSettingRow).find((r) => r.props('prop') === k)!
/** The control a user types into for key k. */
function control(w: W, k: string) {
  const r = row(w, k)
  if (SECRETS.includes(k)) return r.findComponent(SSecretInput).findComponent(SInput)
  if (SWITCHES.includes(k)) return r.findComponent(SSwitch)
  if (ENUMS.includes(k)) return r.findComponent(SSegmented)
  if (DURATIONS.includes(k)) return r.findComponent(DurationInput)
  return r.findComponent(SInput)
}
type Edit = (w: W) => unknown
const typeIn = (k: string, v: unknown): Edit => (w) => control(w, k).vm.$emit('update:modelValue', v)

/** Opens the folded sections (advanced), so every row is there. */
async function unfold(w: W) {
  for (const b of w.findAll('header button[aria-expanded="false"]')) await b.trigger('click')
  await flushPromises()
}

async function save(page: Page, ...edits: Edit[]) {
  const w = mount(SettingsTab, { props: { page }, attachTo: document.body }) as W
  await flushPromises()
  await unfold(w)
  for (const e of edits) {
    await e(w)
    await flushPromises()
  }
  await w.find('form').trigger('submit')
  await flushPromises()
  const body = corePut.mock.calls.at(-1)?.[1] as { values: Record<string, unknown> } | undefined
  return { w, put: body?.values ?? null, errors: w.findAll('.input-error-text').map((e) => e.text()) }
}

describe('a settings page over settings of every key', () => {
  it.each(Object.keys(PAGES) as Page[])('shows the stored values on the %s page and saves nothing when nothing changed', async (page) => {
    stored = STORED
    const { w, put } = await save(page)
    for (const k of PAGES[page]) {
      const shown = (w.vm as any).$.setupState.values[k]
      expect(shown).toEqual(STORED[k])
    }
    expect(put).toBeNull()
    expect(toast).toHaveBeenCalledWith('settingsTab.noChanges', 'info')
  })

  it.each(pageKeysIn(LEGAL))('PUTs every stored value key by key, secrets as ******, with the one key changed on the %s page: %s', async (page, k) => {
    stored = STORED
    const { put } = await save(page, typeIn(k, LEGAL[k]))
    expect(put).toEqual({ ...STORED, [k]: LEGAL[k] })
  })

  it('drops the stored 0.1 API key, and only it, on any save', async () => {
    for (const page of Object.keys(PAGES) as Page[]) {
      stored = { ...STORED, api_key: MASK, base_url: 'https://old.example' }
      corePut.mockClear()
      expect((await save(page)).put).toEqual(STORED)
    }
  })

  it('removes a number left empty, so its default applies', async () => {
    stored = STORED
    const { put } = await save('settings', typeIn('hit_retention_days', null))
    const { hit_retention_days: _, ...rest } = STORED
    expect(put).toEqual(rest)
  })
})

describe('a settings page over nothing stored', () => {
  it.each(Object.keys(PAGES) as Page[])('shows the defaults on the %s page', async (page) => {
    const { w } = await save(page)
    for (const k of PAGES[page]) expect((w.vm as any).$.setupState.values[k]).toEqual(DEFAULTS[k as keyof typeof DEFAULTS])
  })

  it.each(pageKeysIn(LEGAL))('saves only the key changed on the %s page: %s', async (page, k) => {
    expect((await save(page, typeIn(k, LEGAL[k]))).put).toEqual({ [k]: LEGAL[k] })
  })
})

describe('the rules', () => {
  it.each(pageKeysIn(ILLEGAL).flatMap(([page, k]) => ILLEGAL[k].map((v) => [page, k, v] as const)))(
    'refuse on the %s page %s = %s, at its row, without a request',
    async (page, k, v) => {
      stored = STORED
      const { w, put } = await save(page, typeIn(k, v))
      expect(put).toBeNull()
      expect(row(w, k).find('.input-error-text').exists()).toBe(true)
    }
  )
})

describe('the webhook address and secret', () => {
  it.each(SECRETS)('keep %s while its box is left empty, take a new value, and clear it with its button', async (k) => {
    stored = STORED
    expect((await save('settings', typeIn(k, 'typed'), typeIn(k, ''))).put).toBeNull()
    stored = STORED
    const typed = k === 'notify_webhook_url' ? ' https://hooks.example/x ' : 'new-secret'
    expect((await save('settings', typeIn(k, typed))).put).toEqual({ ...STORED, [k]: typed.trim() })
    stored = STORED
    const { put } = await save('settings', (w) => row(w, k).find('[data-testid="secret-clear"]').trigger('click'))
    const { [k]: _, ...rest } = STORED
    expect(put).toEqual(rest)
  })

  it('types the address in a text box and the secret in a password box', async () => {
    stored = STORED
    const w = mount(SettingsTab, { props: { page: 'settings' } }) as W
    await flushPromises()
    await unfold(w)
    expect(row(w, 'notify_webhook_url').find('input').attributes('type')).toBe('text')
    expect(row(w, 'notify_webhook_secret').find('input').attributes('type')).toBe('password')
  })

  it('asks to re-enter a kept secret the core will not keep', async () => {
    stored = STORED
    corePut.mockRejectedValueOnce(new ApiError(400, { code: 'invalid_argument', message: 'x', details: { fields: [{ field: 'values/notify_webhook_secret', code: 'reenter', message: 'x' }] } }))
    const { w } = await save('settings', typeIn('error_rate_alert_percent', 50))
    expect(row(w, 'notify_webhook_secret').find('.input-error-text').text()).toBe('settingsTab.reenter')
  })
})

describe('the Jev question editor', () => {
  // 0.16.0: the default set moved into the auditors; the editor stays theirs.
  it('works without a form around it (the auditor editor), a box per field as before', async () => {
    const w = mount(JevQuestionsEditor, { props: { modelValue: structuredClone(BUILTIN) } })
    await flushPromises()
    expect(w.findAll('input')).toHaveLength(5)
    expect(w.findAll('textarea')).toHaveLength(2)
    expect(w.findAllComponents(SField).every((f) => f.props('prop') === undefined)).toBe(true)
  })
})

describe('a stored setting of another page that refuses the save of this page', () => {
  it('is named as a value that breaks the rules', async () => {
    stored = STORED
    corePut.mockRejectedValueOnce(
      new ApiError(400, { code: 'invalid_argument', message: 'invalid argument', details: { fields: [{ field: 'values/block_message', code: 'max', message: 'too long' }] } })
    )
    const { w } = await save('watch', typeIn('auto_watch', false))
    expect(toast).toHaveBeenCalledWith('settingsTab.storedInvalid {"keys":"settingsTab.field.block_message.label"}', 'error')
    expect(toast).not.toHaveBeenCalledWith(expect.stringContaining('invalid argument'), 'error')
    expect(w.findAll('.input-error-text')).toHaveLength(0)
  })

  it('is named as a secret to re-enter, not as a value that breaks the rules', async () => {
    stored = STORED
    corePut.mockRejectedValueOnce(new ApiError(400, { code: 'invalid_argument', message: 'x', details: { fields: [{ field: 'values/notify_webhook_secret', code: 'reenter', message: 'x' }] } }))
    await save('watch', typeIn('auto_watch', false))
    expect(toast).toHaveBeenCalledWith('settingsTab.reenterElsewhere {"keys":"settingsTab.field.notify_webhook_secret.label"}', 'error')
    expect(toast).not.toHaveBeenCalledWith(expect.stringContaining('settingsTab.storedInvalid'), 'error')
  })
})

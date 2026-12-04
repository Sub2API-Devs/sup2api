// The consent page's two conversion cards (design #25 §UB.3, §UB.6): the
// converters a version declares with the administrator's answers for them,
// and the acknowledgement of a plugin that writes or converts answers. The
// answers travel in the consent on all three ways in (a registered
// version, a market version, an uploaded file) and with the rollout.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { toastState } from '@sub2api/ui'
import { i18n } from '@/i18n'
import type { PluginReview, ReviewConverter, ReviewRisk } from '@/api/types'
import { channel, serveStoreList } from '@/testing/marketFixtures'
import ConsentView from './ConsentView.vue'
import { clearPendingUpload, setPendingUpload } from './consent/pendingUpload'

const mocks = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
  upload: vi.fn(),
  list: vi.fn(),
  raw: vi.fn(),
  push: vi.fn(),
  confirm: vi.fn(),
  /** The console permissions the caller lacks. */
  lacks: new Set<string>(),
  route: { path: '', params: {} as Record<string, string>, query: {} as Record<string, string> }
}))
vi.mock('@sub2api/host', async (original) => ({
  ...(await original<object>()),
  api: { get: mocks.get, post: mocks.post, upload: mocks.upload, list: mocks.list },
  requestRaw: mocks.raw,
  isApiError: (e: unknown) => typeof e === 'object' && e !== null && 'code' in e
}))
vi.mock('@sub2api/ui', async (original) => ({ ...(await original<object>()), confirm: mocks.confirm }))
vi.mock('vue-router', () => ({
  RouterLink: { template: '<a><slot /></a>' },
  useRoute: () => mocks.route,
  useRouter: () => ({ push: mocks.push }),
  onBeforeRouteLeave: () => undefined
}))
vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ has: (p: string) => !mocks.lacks.has(p), hasDynamic: (p: string) => !mocks.lacks.has(p), scopes: () => [{ all: true, own: false, group: 0, id: 0 }], me: { id: 1, roles: ['admin'], superuser: true }, permissionsEpoch: 0 })
}))
enableAutoUnmount(afterEach)

const SHA = 'c0ffee'
const CODEC = 'codec'
const converter = (over: Partial<ReviewConverter> = {}): ReviewConverter => ({
  protocol: 'openai.chat',
  side: 'inbound',
  owner: 'core',
  builtin: true,
  current_provider: 'core',
  duplicate: true,
  default_choice: 'keep',
  choices: ['keep', 'replace'],
  impact: { endpoints: ['chat_completions'], accounts: 15, account_types: [{ plugin_key: 'codex', type: 'codex_oauth', label: { zh: 'Codex 登录', en: 'Codex login' }, accounts: 15 }] },
  ...over
})
/** A second inbound converter of openai.chat (the core's) and of other.chat (another plugin's), the owner of acme.chat, a shadowed outbound side. */
const BUILTIN = converter()
const FOREIGN = converter({ protocol: 'other.chat', owner: 'other/plugin', builtin: false, current_provider: 'other/plugin' })
const OWN = converter({ protocol: 'acme.chat', owner: CODEC, builtin: false, current_provider: '', duplicate: false, choices: ['keep'], impact: undefined })
const OUTBOUND = converter({ protocol: 'anthropic.messages', side: 'outbound', choices: ['keep'] })
const risk = (code: string, isNew = true): ReviewRisk => ({ code, level: 'high', new: isNew, message: code })

const review = (over: Partial<PluginReview> = {}): PluginReview => ({
  plugin_key: CODEC,
  display_id: CODEC,
  version: '1.3.0',
  name: { en: 'Acme codec', zh: 'Acme 转换器' },
  publisher: 'acme',
  trust: 'community',
  signature_status: 'valid',
  host_compat_ok: true,
  package_sha256: SHA,
  capabilities: [],
  gateway_endpoints: [],
  hooks: [],
  jobs: [],
  events: [],
  routes: [],
  menus: [],
  user_permissions: [],
  external_services: [],
  host_permissions: [{ id: 'storage.read', risk: 'low' }],
  diff: null,
  converters: [BUILTIN, FOREIGN, OWN, OUTBOUND],
  answer_modes: [],
  risks: [],
  warnings: [],
  ...over
})
const CONSENT = { grants: [{ permission: 'storage.read' }], denied: [], new_permission_roles: {} }
const REPLACE_BUILTIN = { converter_choices: { 'openai.chat/inbound': 'replace' }, confirm_builtin: true }
const PLUGIN = '/plugins/codec'
const tt = (key: string, named: Record<string, unknown> = {}, n?: number) => (n === undefined ? i18n.global.t(key, named) : i18n.global.t(key, named, n))

const at = (path: string, params: Record<string, string> = {}, query: Record<string, string> = {}) => Object.assign(mocks.route, { path, params, query })
const atMarket = () => at('/plugins/install/market', {}, { source_id: '2', publisher: 'acme', key: 'codec', version: '1.3.0' })
const MARKET = { source_id: 2, publisher: 'acme', key: 'codec', version: '1.3.0' }

type View = ReturnType<typeof mount>
/** Serves `r` as the review of whichever way in the route names; other calls answer `{}`. */
async function shown(r: PluginReview = review()): Promise<View> {
  mocks.post.mockImplementation(async (path: string) => (path.endsWith('review-from-market') ? r : {}))
  mocks.upload.mockImplementation(async (path: string) => (path === '/plugins/review-upload' ? r : { review: r, consent: {} }))
  mocks.get.mockImplementation(async (path: string) => {
    if (path.endsWith('/review')) return r
    return path === '/me/assignable-roles' ? [] : { key: r.plugin_key, status: 'installed', active_version: null }
  })
  const w = mount(ConsentView, { global: { plugins: [i18n, createPinia()], stubs: { teleport: true } } })
  await flushPromises()
  return w
}
const approveButton = (w: View) => w.get('[data-testid="consent-approve"]').element as HTMLButtonElement
async function approve(w: View) {
  await w.get('[data-testid="consent-approve"]').trigger('click')
  await flushPromises()
}
/** Picks keep (0) or replace (1) of a converter's choice. */
async function choose(w: View, key: string, option: 0 | 1) {
  await w.findAll(`[data-converter="${key}"] input[type="radio"]`)[option].trigger('change')
}
const replace = (w: View, key: string) => choose(w, key, 1)
const tick = (w: View, id: string) => w.get(`[data-testid="${id}"] input, input[data-testid="${id}"]`).setValue(true)
const posted = (path: string) => mocks.post.mock.calls.filter(([p]) => p === path).map(([, body]) => body)
const toasts = () => toastState.items.map((x) => x.message)

beforeEach(() => {
  vi.clearAllMocks()
  mocks.lacks.clear()
  toastState.items.splice(0)
  clearPendingUpload()
  i18n.global.locale.value = 'zh'
  mocks.confirm.mockResolvedValue(true)
  mocks.list.mockImplementation(serveStoreList({ channels: [channel(2, { name: '测试', branch: 'develop', is_default: false })] }))
  mocks.raw.mockResolvedValue({ data: [], host_version: '0.2.0' })
  atMarket()
})

describe('converter card', () => {
  it('is not rendered for a version that declares no converter', async () => {
    const w = await shown(review({ converters: [] }))
    expect(w.find('[data-testid="consent-converters"]').exists()).toBe(false)
    expect(w.find('[data-testid="provides-converters"]').exists()).toBe(false)
  })

  it('says what installing does to each side and keeps the current converter by default', async () => {
    const w = await shown()
    const card = w.get('[data-testid="consent-converters"]')
    expect(card.text()).toContain(tt('pluginInstall.converters.count', { n: 4 }, 4))
    const builtin = card.get('[data-converter="openai.chat/inbound"]')
    expect(builtin.text()).toContain(tt('pluginInstall.converters.duplicateInbound', { protocol: 'openai.chat', current: tt('pluginInstall.converters.builtin') }))
    expect(builtin.text()).toContain(tt('pluginInstall.converters.replaceImpact', { endpoints: 1, accounts: 15 }))
    expect(builtin.text()).toContain('chat_completions')
    const radios = builtin.findAll('input[type="radio"]').map((r) => (r.element as HTMLInputElement).checked)
    expect(radios).toEqual([true, false])
    expect(card.get('[data-converter="other.chat/inbound"]').text()).toContain(tt('pluginInstall.converters.duplicateInbound', { protocol: 'other.chat', current: 'other/plugin' }))
    // An outbound side stays its owner's: nothing to choose.
    const outbound = card.get('[data-converter="anthropic.messages/outbound"]')
    expect(outbound.text()).toContain(tt('pluginInstall.converters.duplicateOutbound', { protocol: 'anthropic.messages', current: tt('pluginInstall.converters.builtin') }))
    expect(outbound.find('input').exists()).toBe(false)
    expect(card.get('[data-converter="acme.chat/inbound"]').text()).toContain(tt('pluginInstall.converters.own', { protocol: 'acme.chat', side: tt('pluginInstall.converters.side.inbound') }))
    expect(w.get('[data-testid="provides-converters"]').text()).toContain('openai.chat（入站）、other.chat（入站）、acme.chat（入站）、anthropic.messages（出站）')
  })

  it('an upgrade of the plugin whose converter is in use has nothing to choose', async () => {
    const w = await shown(review({ converters: [converter({ current_provider: CODEC })] }))
    const row = w.get('[data-converter="openai.chat/inbound"]')
    expect(row.text()).toContain(tt('pluginInstall.converters.inUse', { protocol: 'openai.chat', side: tt('pluginInstall.converters.side.inbound') }))
    expect(row.find('input').exists()).toBe(false)
  })

  it('keeping everything sends no choice', async () => {
    const w = await shown()
    await approve(w)
    expect(mocks.confirm).not.toHaveBeenCalled()
    expect(posted('/plugins/install-from-market')).toEqual([{ ...MARKET, consent: { ...CONSENT, package_sha256: SHA } }])
    expect(posted(`${PLUGIN}/enable`)).toEqual([undefined])
  })

  it("replacing another plugin's converter sends the choice without a second confirmation", async () => {
    const w = await shown()
    await replace(w, 'other.chat/inbound')
    expect(w.find('[data-testid="converter-builtin-note"]').exists()).toBe(false)
    await approve(w)
    expect(mocks.confirm).not.toHaveBeenCalled()
    const choices = { converter_choices: { 'other.chat/inbound': 'replace' } }
    expect(posted('/plugins/install-from-market')).toEqual([{ ...MARKET, consent: { ...CONSENT, ...choices, package_sha256: SHA } }])
    expect(posted(`${PLUGIN}/enable`)).toEqual([choices])
  })

  it('a choice changed back to keep is not sent', async () => {
    const w = await shown()
    await replace(w, 'openai.chat/inbound')
    await choose(w, 'openai.chat/inbound', 0)
    await approve(w)
    expect(mocks.confirm).not.toHaveBeenCalled()
    expect(posted('/plugins/install-from-market')[0]).toEqual({ ...MARKET, consent: { ...CONSENT, package_sha256: SHA } })
  })
})

describe('replacing a built-in converter', () => {
  it('is confirmed once more, naming what it touches', async () => {
    const w = await shown()
    await replace(w, 'openai.chat/inbound')
    expect(w.get('[data-testid="converter-builtin-note"]').text()).toBe(tt('pluginInstall.converters.builtinNote'))
    await approve(w)
    expect(mocks.confirm).toHaveBeenCalledTimes(1)
    const asked = mocks.confirm.mock.calls[0][0]
    expect(asked).toMatchObject({ title: tt('pluginInstall.converters.confirmTitle'), confirmText: tt('pluginInstall.converters.confirmOk'), danger: true })
    expect(asked.message).toContain(tt('pluginInstall.converters.confirmItem', { protocol: 'openai.chat', endpoints: 1, accounts: 15 }))
    expect(asked.message).toContain('chat_completions')
    expect(asked.message).toContain(tt('pluginInstall.converters.confirmAccountType', { label: 'Codex 登录', accounts: 15 }))
    // Only the built-in one is asked about.
    expect(asked.message).not.toContain('other.chat')
  })

  it('backing out sends nothing and leaves the page and the choice as they were', async () => {
    mocks.confirm.mockResolvedValue(false)
    const w = await shown()
    await replace(w, 'openai.chat/inbound')
    await approve(w)
    expect(posted('/plugins/install-from-market')).toEqual([])
    expect(mocks.push).not.toHaveBeenCalled()
    expect(approveButton(w).disabled).toBe(false)
    const radios = w.findAll('[data-converter="openai.chat/inbound"] input[type="radio"]').map((r) => (r.element as HTMLInputElement).checked)
    expect(radios).toEqual([false, true])
  })

  it('a market install carries the choice and the confirmation in its consent, and so does the enable', async () => {
    const w = await shown()
    await replace(w, 'openai.chat/inbound')
    await approve(w)
    expect(posted('/plugins/install-from-market')).toEqual([{ ...MARKET, consent: { ...CONSENT, ...REPLACE_BUILTIN, package_sha256: SHA } }])
    expect(posted(`${PLUGIN}/enable`)).toEqual([REPLACE_BUILTIN])
  })

  it('an uploaded file carries them in the consent field of its form, and so does the upgrade', async () => {
    at('/plugins/install/upload')
    setPendingUpload(new File(['pkg'], 'codec.s2plugin'))
    const upgrade = review({ upgrade_from: '1.2.0', diff: { added: [], widened: [], removed: [] } })
    const w = await shown(upgrade)
    mocks.get.mockImplementation(async (path: string) => (path === '/me/assignable-roles' ? [] : { key: CODEC, status: 'enabled', active_version: '1.2.0' }))
    await replace(w, 'openai.chat/inbound')
    await approve(w)
    const [path, form] = mocks.upload.mock.calls[1]
    expect(path).toBe('/plugins/upload')
    expect(JSON.parse(String((form as FormData).get('consent')))).toEqual({ ...CONSENT, ...REPLACE_BUILTIN, package_sha256: SHA })
    expect(posted(`${PLUGIN}/upgrade`)).toEqual([{ version: '1.3.0', ...REPLACE_BUILTIN }])
  })

  it('a registered version carries them in the body of its consent', async () => {
    at(`${PLUGIN}/versions/1.3.0/consent`, { key: CODEC, version: '1.3.0' })
    const w = await shown()
    await replace(w, 'openai.chat/inbound')
    await replace(w, 'other.chat/inbound')
    await approve(w)
    const both = { converter_choices: { 'openai.chat/inbound': 'replace', 'other.chat/inbound': 'replace' }, confirm_builtin: true }
    expect(posted(`${PLUGIN}/versions/1.3.0/consent`)).toEqual([{ ...CONSENT, ...both }])
    expect(posted(`${PLUGIN}/enable`)).toEqual([both])
  })

  it('a version approved before sends its choices with the rollout alone', async () => {
    const w = await shown(review({ consent_status: 'approved' }))
    await replace(w, 'openai.chat/inbound')
    await approve(w)
    expect(posted('/plugins/install-from-market')).toEqual([])
    expect(posted(`${PLUGIN}/enable`)).toEqual([{ converter_choices: { 'openai.chat/inbound': 'replace', 'other.chat/inbound': 'keep' }, confirm_builtin: true }])
  })

  // The answers of the earlier consent stay on the version and stand when the rollout names none: what the page shows is said outright.
  it('a version approved before says keep outright, over the answers its consent left', async () => {
    const w = await shown(review({ consent_status: 'approved' }))
    await approve(w)
    expect(mocks.confirm).not.toHaveBeenCalled()
    expect(posted(`${PLUGIN}/enable`)).toEqual([{ converter_choices: { 'openai.chat/inbound': 'keep', 'other.chat/inbound': 'keep' } }])
  })
})

describe('a version approved before', () => {
  it('starts from the answers kept on it, and sends them back unchanged', async () => {
    const w = await shown(review({ consent_status: 'approved', converters: [converter({ default_choice: 'replace' }), FOREIGN] }))
    const radios = w.findAll('[data-converter="openai.chat/inbound"] input[type="radio"]').map((r) => (r.element as HTMLInputElement).checked)
    expect(radios).toEqual([false, true])
    await approve(w)
    expect(mocks.confirm).toHaveBeenCalledTimes(1)
    expect(posted(`${PLUGIN}/enable`)).toEqual([{ converter_choices: { 'openai.chat/inbound': 'replace', 'other.chat/inbound': 'keep' }, confirm_builtin: true }])
  })

  it('says keep for a side nobody holds, over a replace its consent left', async () => {
    const pending = converter({ protocol: 'new.chat', owner: '', builtin: false, current_provider: '', duplicate: false, default_choice: 'replace' })
    const w = await shown(review({ consent_status: 'approved', converters: [pending] }))
    expect(w.get('[data-converter="new.chat/inbound"]').find('input').exists()).toBe(false)
    await approve(w)
    expect(posted(`${PLUGIN}/enable`)).toEqual([{ converter_choices: { 'new.chat/inbound': 'keep' } }])
  })

  it('says the choices are not saved to a caller who cannot start its rollout', async () => {
    mocks.lacks.add('plugin:manage')
    const w = await shown(review({ consent_status: 'approved' }))
    expect(w.get('[data-testid="converter-unsaved"]').text()).toBe(tt('pluginInstall.converters.unsaved'))
    await approve(w)
    expect(mocks.post.mock.calls.filter(([p]) => String(p).startsWith(PLUGIN))).toEqual([])
  })

  it('and nothing of it to one who can, or on a version still to approve', async () => {
    expect((await shown(review({ consent_status: 'approved' }))).find('[data-testid="converter-unsaved"]').exists()).toBe(false)
    mocks.lacks.add('plugin:manage')
    expect((await shown()).find('[data-testid="converter-unsaved"]').exists()).toBe(false)
  })
})

describe('sides with nothing to answer', () => {
  const pending = converter({ protocol: 'new.chat', owner: '', builtin: false, current_provider: '', duplicate: false })
  const waits = { code: 'converter_duplicate', protocol: 'new.chat', side: 'inbound', owner: '', provider: CODEC, state: 'inactive', message: '要在“协议与转换”页启用后才生效' }

  it('a side nobody holds waits to be switched on, in the words of the review', async () => {
    const w = await shown(review({ converters: [pending], warnings: [waits] as PluginReview['warnings'] }))
    const row = w.get('[data-converter="new.chat/inbound"]')
    expect(row.text()).toBe(waits.message)
    expect(row.find('input').exists()).toBe(false)
    expect(w.find('[data-testid="consent-warning"]').exists()).toBe(false)
    await approve(w)
    expect(posted(`${PLUGIN}/enable`)).toEqual([undefined])
  })

  it('and in the page\'s own when the review has none', async () => {
    const w = await shown(review({ converters: [pending] }))
    expect(w.get('[data-converter="new.chat/inbound"]').text()).toBe(tt('pluginInstall.converters.pending', { protocol: 'new.chat' }))
  })

  it('an outbound side nobody holds is still its owner\'s only', async () => {
    const w = await shown(review({ converters: [converter({ protocol: 'new.chat', side: 'outbound', owner: '', builtin: false, current_provider: '', duplicate: false, choices: ['keep'] })] }))
    expect(w.get('[data-converter="new.chat/outbound"]').text()).toBe(tt('pluginInstall.converters.ownerOnly', { protocol: 'new.chat' }))
  })

  it('the plugin\'s own protocol another provider converts now says who does', async () => {
    const w = await shown(review({ converters: [converter({ protocol: 'acme.chat', owner: CODEC, builtin: false, current_provider: 'other/plugin', choices: ['keep'], impact: undefined })] }))
    const row = w.get('[data-converter="acme.chat/inbound"]')
    expect(row.text()).toBe(tt('pluginInstall.converters.ownReplaced', { protocol: 'acme.chat', side: tt('pluginInstall.converters.side.inbound'), current: 'other/plugin' }))
    expect(row.find('input').exists()).toBe(false)
  })
})

describe('what the answers come to', () => {
  const inactive = { code: 'converter_duplicate', protocol: 'openai.chat', side: 'inbound', owner: 'core', provider: CODEC, state: 'inactive', message: 'kept' }
  const unconfirmed = { ...inactive, code: 'builtin_replace_unconfirmed' }

  it('the rollout says which converters stay out of effect', async () => {
    const w = await shown()
    mocks.post.mockImplementation(async (path: string) => (path.endsWith('/enable') ? { warnings: [inactive, { ...inactive, protocol: 'other.chat' }, unconfirmed] } : { review: review(), consent: {} }))
    await approve(w)
    expect(toasts()).toContain(tt('pluginInstall.converters.resultInactive', { n: 2 }))
    expect(toasts()).toContain(tt('pluginInstall.converters.resultUnconfirmed'))
  })

  it('without a rollout the consent does', async () => {
    const w = await shown()
    mocks.get.mockImplementation(async (path: string) => (path === '/me/assignable-roles' ? [] : { key: CODEC, status: 'enabled', active_version: '1.3.0' }))
    mocks.post.mockImplementation(async () => ({ review: review(), consent: { warnings: [inactive] } }))
    await approve(w)
    expect(toasts()).toContain(tt('pluginInstall.converters.resultInactive', { n: 1 }))
    expect(toasts()).not.toContain(tt('pluginInstall.converters.resultUnconfirmed'))
  })

  it('a review warning the converter card does not explain is shown as the core words it', async () => {
    const w = await shown(review({ warnings: [inactive, { ...inactive, code: 'ir_version_mismatch', message: 'IR 版本不一致' }] as PluginReview['warnings'] }))
    const shownWarnings = w.findAll('[data-testid="consent-warning"]')
    expect(shownWarnings.map((x) => x.text())).toEqual(['IR 版本不一致'])
  })
})

describe('answer risks', () => {
  const answering = (over: Partial<PluginReview> = {}) =>
    review({
      account_types: [{ id: 'bedrock_apikey', label: { zh: 'Bedrock API Key', en: 'Bedrock API Key' }, platforms: [{ platform: 'anthropic', endpoints: ['messages'], answer: 'plugin' }] }],
      answer_modes: [{ account_type: 'bedrock_apikey', platform: 'anthropic', answer: 'plugin' }],
      risks: [risk('answer_plugin'), risk('converter')],
      ...over
    })

  it('are not shown for a plugin that neither writes nor converts answers', async () => {
    const w = await shown(review({ converters: [] }))
    expect(w.find('[data-testid="consent-answer-risks"]').exists()).toBe(false)
    expect(approveButton(w).disabled).toBe(false)
  })

  it('say whose answers and usage the plugin hands back, and which protocols it converts', async () => {
    const w = await shown(answering())
    const card = w.get('[data-testid="consent-answer-risks"]')
    expect(card.text()).toContain(tt('pluginInstall.answer.title'))
    const writes = card.get('[data-answer-risk="answer_plugin"]')
    expect(writes.text()).toContain(tt('pluginInstall.answer.plugin'))
    expect(writes.text()).toContain('Bedrock API Key')
    expect(writes.text()).toContain(tt('pluginInstall.answer.pluginHint'))
    const converts = card.get('[data-answer-risk="converter"]')
    expect(converts.text()).toContain(tt('pluginInstall.answer.protocols', { list: 'openai.chat、other.chat、acme.chat、anthropic.messages' }))
    expect(w.get('[data-testid="plugin-answer-plugin"]').text()).toBe(tt('plugins.answerPlugin'))
  })

  it('the badge and the dots read the level of the risks listed', async () => {
    const high = await shown(answering())
    expect(high.get('[data-testid="consent-answer-level"]').text()).toBe(tt('plugins.risk.high'))
    const medium = await shown(answering({ risks: [{ ...risk('converter'), level: 'medium' }] }))
    expect(medium.get('[data-testid="consent-answer-level"]').text()).toBe(tt('plugins.risk.medium'))
    expect(medium.find('[data-testid="consent-answer-ack"]').exists()).toBe(false)
  })

  it('each risk is shown at its own level, an unknown one as the gravest', async () => {
    const w = await shown(answering({ risks: [{ ...risk('answer_plugin'), level: 'medium' }, { ...risk('converter'), level: 'severe' }] }))
    expect(w.get('[data-answer-risk="answer_plugin"]').attributes('data-level')).toBe('medium')
    expect(w.get('[data-answer-risk="converter"]').attributes('data-level')).toBe('high')
    expect(w.get('[data-testid="consent-answer-level"]').text()).toBe(tt('plugins.risk.high'))
  })

  it('cannot be approved without plugin:grant:high: the card and the bar say which permission', async () => {
    mocks.lacks.add('plugin:grant:high')
    const w = await shown(answering())
    expect(approveButton(w).disabled).toBe(true)
    expect(w.get('[data-testid="consent-answer-need-permission"]').text()).toBe(tt('plugins.consent.needPermission', { perm: 'plugin:grant:high' }))
    expect(w.get('[data-testid="consent-answer-forbidden"]').text()).toBe(tt('pluginInstall.answer.forbidden', { perm: 'plugin:grant:high' }))
    // Nothing to tick: the acknowledgement would not make it approvable.
    expect(w.find('[data-testid="consent-answer-ack"]').exists()).toBe(false)
    await approve(w)
    expect(posted('/plugins/install-from-market')).toEqual([])
  })

  it('without the permission an upgrade that brings no new risk is still approved', async () => {
    mocks.lacks.add('plugin:grant:high')
    const w = await shown(answering({ risks: [risk('answer_plugin', false), risk('converter', false)] }))
    expect(w.find('[data-testid="consent-answer-need-permission"]').exists()).toBe(false)
    expect(approveButton(w).disabled).toBe(false)
  })

  it('cannot be approved until acknowledged', async () => {
    const w = await shown(answering())
    expect(approveButton(w).disabled).toBe(true)
    expect(w.get('[data-testid="consent-answer-ack-required"]').text()).toBe(tt('pluginInstall.answer.ackRequired'))
    await approve(w)
    expect(posted('/plugins/install-from-market')).toEqual([])
    await tick(w, 'consent-answer-ack')
    expect(approveButton(w).disabled).toBe(false)
    expect(w.find('[data-testid="consent-answer-ack-required"]').exists()).toBe(false)
    await approve(w)
    expect(posted('/plugins/install-from-market')).toHaveLength(1)
  })

  it('are acknowledged apart from the new high-risk host permissions: each card takes its own tick', async () => {
    const net = { id: 'net', risk: 'high' as const, optional: true }
    const w = await shown(answering({ upgrade_from: '1.2.0', host_permissions: [net], diff: { added: [net], widened: [], removed: [] } }))
    expect(approveButton(w).disabled).toBe(true)
    await tick(w, 'consent-ack')
    expect(approveButton(w).disabled).toBe(true)
    expect(w.find('[data-testid="consent-ack-required"]').exists()).toBe(false)
    expect(w.find('[data-testid="consent-answer-ack-required"]').exists()).toBe(true)
    await tick(w, 'consent-answer-ack')
    expect(approveButton(w).disabled).toBe(false)
  })

  it('the host permissions are still asked about once the answers are acknowledged', async () => {
    const net = { id: 'net', risk: 'high' as const, optional: true }
    const w = await shown(answering({ upgrade_from: '1.2.0', host_permissions: [net], diff: { added: [net], widened: [], removed: [] } }))
    await tick(w, 'consent-answer-ack')
    expect(approveButton(w).disabled).toBe(true)
    expect(w.find('[data-testid="consent-ack-required"]').exists()).toBe(true)
  })

  it('an upgrade that brings no new one lists them without asking again', async () => {
    const w = await shown(answering({ upgrade_from: '1.2.0', diff: { added: [], widened: [], removed: [] }, risks: [risk('answer_plugin', false), risk('converter', false)] }))
    expect(w.find('[data-testid="consent-answer-risks"]').exists()).toBe(true)
    expect(w.find('[data-testid="consent-answer-ack"]').exists()).toBe(false)
    expect(approveButton(w).disabled).toBe(false)
  })

  it('an upgrade that brings one asks for it, and a review loaded again asks again', async () => {
    const r = answering({ upgrade_from: '1.2.0', diff: { added: [], widened: [], removed: [] }, risks: [risk('answer_plugin', false), risk('converter', true)] })
    const w = await shown(r)
    await tick(w, 'consent-answer-ack')
    mocks.post.mockImplementation(async (path: string) => {
      if (path.endsWith('install-from-market')) throw { status: 409, code: 'package_changed', message: 'changed', details: {} }
      return { ...r }
    })
    await approve(w)
    expect(approveButton(w).disabled).toBe(true)
    expect(w.find('[data-testid="consent-answer-ack-required"]').exists()).toBe(true)
  })
})

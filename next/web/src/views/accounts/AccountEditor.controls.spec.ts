import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { accountType, chooseProxy, marked, nav, render, savedAccount, sectionOf, sections } from './testing/accountEditor'
import { mocks, ownership, perms, pluginStore } from './testing/editorState'
import { config, flushPromises, shallowMount } from '@vue/test-utils'
import { ApiError } from '@sub2api/host'
import { i18n } from '@/i18n'
import type { Account, AccountType } from '@/api/types'
import AccountEditor from './AccountEditor.vue'
import AccountModelsCard from './AccountModelsCard.vue'
import ModelLimitsEditor from './ModelLimitsEditor.vue'
import ModelMappingEditor from './ModelMappingEditor.vue'
import PluginSlot from '@/components/plugin/PluginSlot.vue'
import HeaderOverrideField from './headerOverride/HeaderOverrideField.vue'
import ProtocolsCard from './protocols/ProtocolsCard.vue'
import { codex, codexRules, openai } from './protocols/fixtures'

describe('common controls of the account type (docs/COMMON-CONTROLS.md §2)', () => {
  const declared = {
    ...accountType, plugin_key: 'demo', type: 'controls', creation_group: undefined,
    default_limits: { weight: 4, tpm_limit: 8 },
    common_controls: {
      priority: { visible: false },
      weight: { locked: true, default: 5 },
      rpm_limit: { configurable: false, default: 7 },
      header_passthrough: { visible: false }, header_override: { visible: false }, param_override: { visible: false }, environment: { visible: false },
      model_mapping: { default: { a: 'b' } },
      proxy: { required: true }
    }
  } as unknown as AccountType
  const input = (w: ReturnType<typeof render>, key: string) => w.get(`input[data-testid="account-${key}"]`)

  beforeEach(() => {
    vi.clearAllMocks()
    i18n.global.locale.value = 'zh'
    mocks.get.mockImplementation((path: string) => Promise.resolve(path === '/accounts/auto-disable' ? { enabled: true } : {}))
    mocks.post.mockResolvedValue(savedAccount())
    mocks.patch.mockResolvedValue(savedAccount())
  })

  it('hides, fixes and prefills a new account\'s controls as declared', async () => {
    const w = render(undefined, false, declared)
    await flushPromises()
    expect(w.find('[data-testid="account-priority"]').exists()).toBe(false)
    expect((input(w, 'weight').element as HTMLInputElement).value).toBe('5')
    expect(input(w, 'weight').attributes('disabled')).toBeDefined()
    expect((input(w, 'rpm_limit').element as HTMLInputElement).value).toBe('7')
    expect(input(w, 'rpm_limit').attributes('disabled')).toBeDefined()
    // default_limits still applies where nothing is declared.
    expect((input(w, 'tpm_limit').element as HTMLInputElement).value).toBe('8')
    expect(input(w, 'tpm_limit').attributes('disabled')).toBeUndefined()
    expect(w.get('[data-testid="account-scheduling"]').html()).toContain('插件将此项固定为预设值')
    expect(w.find('[data-testid="account-header-passthrough"]').exists()).toBe(false)
    expect(w.findComponent(HeaderOverrideField).exists()).toBe(false)
    // The advanced section keeps the conversion loss policy, which is no common control.
    expect(sections(w).map(s => s.key)).toEqual(['connection', 'models', 'scheduling', 'advanced'])
    expect(w.find('[data-testid="account-conversion-policy"]').exists()).toBe(true)
    expect(sections(w).find(s => s.key === 'scheduling')!.summary).toBe('权重 5 · 并发 ∞')
    expect(w.getComponent(ModelMappingEditor).props('modelValue')).toEqual({ a: 'b' })
    expect(w.get('[data-testid="proxy-field"]').text()).toContain('*')
  })

  it('requires the declared proxy and leaves the fixed fields to the server', async () => {
    const w = render(undefined, false, declared)
    await flushPromises()
    await w.get('[data-tab="connection"] input').setValue('demo')
    await w.get('form').trigger('submit'); await flushPromises()
    expect(mocks.post).not.toHaveBeenCalledWith('/accounts', expect.anything())
    expect(w.get('[data-testid="proxy-field"]').text()).toContain('此账号类型必须配置代理')
    await chooseProxy(w, 3)
    await w.get('form').trigger('submit'); await flushPromises()
    const body = mocks.post.mock.calls.find(c => c[0] === '/accounts')![1]
    expect(body).toMatchObject({ proxy_id: 3, priority: 10, tpm_limit: 8, model_mapping: { a: 'b' } })
    expect(body).not.toHaveProperty('weight')
    expect(body).not.toHaveProperty('rpm_limit')
  })

  it('switching the auth method applies the new type\'s fixed controls and untouched defaults, keeping edits', async () => {
    const group = { ...accountType, plugin_key: 'demo', creation_group: 'demo' }
    const w = render(undefined, false, { ...group, type: 'a' } as unknown as AccountType)
    await flushPromises()
    await input(w, 'priority').setValue('42')
    w.getComponent(ModelLimitsEditor).vm.$emit('update:modelValue', [{ lists: [['m-1']], max_concurrency: 0, rpm_limit: 3, tpm_limit: 0, spm_limit: 0, spm_window_seconds: 60 }])
    await w.setProps({ accountType: { ...group, type: 'b', default_limits: { weight: 6, priority: 1 }, common_controls: { model_limits: { configurable: false } } } as unknown as AccountType })
    await flushPromises()
    expect((input(w, 'priority').element as HTMLInputElement).value).toBe('42')
    expect((input(w, 'weight').element as HTMLInputElement).value).toBe('6')
    expect(w.getComponent(ModelLimitsEditor).props('modelValue')).toEqual([])
  })

  it('shows a saved account\'s stored values, saying saving moves a locked one to its value', async () => {
    const w = render({ ...savedAccount(), weight: 9, rpm_limit: 3 } as Account, false, declared)
    await flushPromises()
    expect((input(w, 'weight').element as HTMLInputElement).value).toBe('9')
    expect(w.get('[data-testid="account-scheduling"]').html()).toContain('保存后改为锁定值 5')
    expect((input(w, 'rpm_limit').element as HTMLInputElement).value).toBe('3')
    await w.get('form').trigger('submit'); await flushPromises()
    expect(mocks.patch.mock.calls[0][1]).not.toHaveProperty('weight')
    expect(mocks.patch.mock.calls[0][1]).not.toHaveProperty('rpm_limit')
  })
})

describe('plugin sections (account.editor.section)', () => {
  const entries = [
    { pluginKey: 'demo', name: 'DemoSection', component: {}, label: { zh: '演示分区', en: 'Demo' }, icon: 'chart', accountTypes: ['controls'] },
    { pluginKey: 'other', name: 'OtherSection', component: {}, label: '其他', accountTypes: ['controls'] },
    { pluginKey: 'any', name: 'AnySection', component: {} }
  ]
  const type = { ...accountType, plugin_key: 'demo', type: 'controls', creation_group: undefined } as unknown as AccountType
  const plugin = (w: ReturnType<typeof render>) => sections(w).filter(s => s.key.startsWith('plugin:'))

  beforeEach(() => {
    vi.clearAllMocks()
    i18n.global.locale.value = 'zh'
    mocks.get.mockImplementation((path: string) => Promise.resolve(path === '/accounts/auto-disable' ? { enabled: true } : {}))
    pluginStore.slotEntries = (slot: string) => (slot === 'account.editor.section' ? entries : [])
  })
  afterEach(() => {
    pluginStore.slotEntries = () => []
  })

  it('appends the sections declared for the type, configurable once the account is saved', async () => {
    const w = render(undefined, false, type)
    await flushPromises()
    expect(plugin(w)).toEqual([
      { key: 'plugin:demo:DemoSection', icon: 'chart', label: '演示分区', summary: '保存账号后可配置' },
      { key: 'plugin:any:AnySection', icon: 'puzzle', label: 'AnySection', summary: '保存账号后可配置' }
    ])
    expect(w.findAll('[data-testid="plugin-section-after-save"]')).toHaveLength(2)
  })

  it('renders each section with the account, its type and whether it is read-only', async () => {
    const account = savedAccount()
    const w = render(account, false, type)
    await flushPromises()
    const slots = w.findAllComponents(PluginSlot).filter(s => s.props('name') === 'account.editor.section')
    expect(slots).toHaveLength(2)
    expect(slots[0].props('props')).toEqual({ account, accountType: type, readonly: false })
    const only = slots[0].props('only') as (e: unknown) => boolean
    expect(entries.map(only)).toEqual([true, false, false])
    expect(sectionOf(slots[0].element)).toBe('plugin:demo:DemoSection')
  })
})

// T75: what an own-level caller may set beyond editing (useAccountCaps).
describe('account field permissions', () => {
  const relayType = { ...accountType, plugin_key: 'relay', type: 'relay', creation_group: undefined, custom_upstream: true, guarded_settings: [] } as unknown as AccountType
  beforeEach(() => {
    vi.clearAllMocks()
    i18n.global.locale.value = 'zh'
    mocks.get.mockImplementation((path: string) => Promise.resolve(path === '/accounts/auto-disable' ? { enabled: true } : {}))
    mocks.patch.mockResolvedValue(savedAccount())
    mocks.post.mockResolvedValue(savedAccount())
  })
  afterEach(() => {
    ownership.scope = 'all'
    perms.denied = []
  })

  it('locks the groups and leaves them out of the save without a bind permission', async () => {
    ownership.scope = 'own'
    perms.denied = ['group:manage', 'account:group:bind']
    const w = render({ ...savedAccount(), group_ids: [3] } as Account)
    await flushPromises()
    expect(w.findComponent({ name: 'GroupPicker' }).props('disabled')).toBe(true)
    await w.get('form').trigger('submit'); await flushPromises()
    expect(mocks.patch.mock.calls[0][1]).not.toHaveProperty('group_ids')
  })

  it('sends group_ids only when they changed', async () => {
    const w = render({ ...savedAccount(), group_ids: [3, 4] } as Account)
    await flushPromises()
    expect(w.findComponent({ name: 'GroupPicker' }).props('disabled')).toBe(false)
    w.findComponent({ name: 'GroupPicker' }).vm.$emit('update:modelValue', [4, 3])
    await w.get('form').trigger('submit'); await flushPromises()
    expect(mocks.patch.mock.calls[0][1]).not.toHaveProperty('group_ids')
    w.findComponent({ name: 'GroupPicker' }).vm.$emit('update:modelValue', [4])
    await w.get('form').trigger('submit'); await flushPromises()
    expect(mocks.patch.mock.calls[1][1]).toMatchObject({ group_ids: [4] })
  })

  it('offers pasting a proxy URL only with a proxy management key', async () => {
    perms.denied = ['proxy:manage', 'proxy:manage:own']
    const w = render(savedAccount())
    await flushPromises()
    expect(w.find('[data-testid="proxy-mode"]').exists()).toBe(false)
    expect(w.find('[data-testid="proxy-url"]').exists()).toBe(false)
  })

  it('greys out a custom-upstream auth method for an own-level caller without account:relay', async () => {
    ownership.scope = 'own'
    perms.denied = ['account:relay']
    const official = { ...accountType, plugin_key: 'relay', type: 'official', creation_group: 'relay', custom_upstream: false } as unknown as AccountType
    const custom = { ...official, type: 'custom', custom_upstream: true } as unknown as AccountType
    const w = shallowMount(AccountEditor, { props: { accountType: official, accountTypeOptions: [official, custom] }, global: { plugins: [i18n], stubs: { STabbedForm: false, STitleScope: false, AccountCredentialsCard: false, SCard: { template: '<div><slot /></div>' }, SField: { template: '<div><slot /></div>' } } } })
    await flushPromises()
    const options = w.findComponent({ name: 'SChoiceCards' }).props('options') as { value: string; disabled: boolean }[]
    expect(options).toEqual([expect.objectContaining({ value: 'official', disabled: false }), expect.objectContaining({ value: 'custom', disabled: true })])
  })

  it('says guarded settings keep the official values without account:settings:custom', async () => {
    perms.denied = ['account:settings:custom']
    const guarded = { ...relayType, guarded_settings: [{ field: 'base_url', allowed: ['https://api.example.com'] }] } as unknown as AccountType
    const w = render(savedAccount(), false, guarded)
    await flushPromises()
    expect(w.find('[data-testid="guarded-settings-hint"]').exists()).toBe(true)
    perms.denied = []
    expect(render(savedAccount(), false, guarded).find('[data-testid="guarded-settings-hint"]').exists()).toBe(false)
  })
})

describe('account protocols (DESIGN-2026-12-05-PROTOCOL-FLOW §2)', () => {
  // The protocol card is drawn for real: its flows, entries, model panel and JSON view.
  const deep = { ProtocolsCard: false, ProtocolFlow: false, FlowEntry: false, FlowExit: false, ModelScopePanel: false, STooltip: false, UnknownProtocolChips: false, ProtocolIssues: false, SBadge: false, SCheckbox: false, SChip: false, SButton: false, STextarea: false }
  let stubs: typeof config.global.stubs
  beforeEach(() => {
    vi.clearAllMocks()
    i18n.global.locale.value = 'zh'
    mocks.get.mockImplementation((path: string) => Promise.resolve(path === '/accounts/auto-disable' ? { enabled: true } : {}))
    mocks.patch.mockResolvedValue(savedAccount())
    mocks.post.mockResolvedValue(savedAccount())
    stubs = config.global.stubs
    config.global.stubs = { ...stubs, ...deep }
  })
  afterEach(() => {
    config.global.stubs = stubs
  })
  const openaiType = { ...accountType, ...openai } as AccountType
  const codexType = { ...accountType, ...codex } as AccountType
  const codexRulesType = { ...accountType, ...codexRules, default_models: ['gpt-5.5', 'gpt-image-2'] } as AccountType
  const bound = () => ({ ...savedAccount(), models: ['gpt-5.6', 'claude-sonnet-4-5'], protocols: ['openai.chat', 'openai.responses'], model_protocols: [{ models: ['claude-sonnet-4-5'], protocols: ['anthropic.messages'] }] }) as Account
  const section = (w: ReturnType<typeof render>) => sections(w).find(s => s.key === 'models')!
  const editorOf = (w: ReturnType<typeof render>) => w.getComponent(ProtocolsCard).props('editor')
  const policy = (w: ReturnType<typeof render>) => w.get('[data-testid="account-conversion-policy-select"]')
  /** The checkbox of an entry converted into an exit, or of the exit itself (its own protocol). */
  const box = (w: ReturnType<typeof render>, exit: string, protocol: string) =>
    w.get(`[data-testid="protocol-flow"][data-exit="${exit}"] ${protocol === exit ? '[data-testid="protocol-exit"]' : `[data-protocol="${protocol}"]`} input`)
  async function tick(w: ReturnType<typeof render>, exit: string, protocol: string, on: boolean) {
    await box(w, exit, protocol).setValue(on)
    await flushPromises()
  }
  const ticked = (w: ReturnType<typeof render>, exit: string, protocol: string) => (box(w, exit, protocol).element as HTMLInputElement).checked
  const submit = async (w: ReturnType<typeof render>) => { await w.get('form').trigger('submit'); await flushPromises() }

  it('names the section "protocols and models" and puts the protocol card, a flow per exit, after the models card', async () => {
    const w = render(bound(), false, openaiType)
    await flushPromises()
    expect(section(w).label).toBe('协议与模型')
    const cards = [...w.get('[data-tab="models"]').element.children].map(c => c.getAttribute('data-testid') || c.tagName.toLowerCase())
    expect(cards).toEqual(['div', 'protocols-card'])
    expect(w.findAll('[data-testid="protocol-flow"]').map(f => f.attributes('data-exit'))).toEqual(['openai.chat', 'openai.responses', 'openai.responses_ws', 'openai.embeddings'])
    // The card works on the editor's state, which has the model list, and on the mapping.
    expect(editorOf(w).columns.value.own).toHaveLength(4)
    expect([editorOf(w).models.value, w.getComponent(ProtocolsCard).props('mapping')]).toEqual([['gpt-5.6', 'claude-sonnet-4-5'], {}])
  })

  it('loads the binding of the account, sums it up in the navigation and saves the three fields', async () => {
    const w = render({ ...bound(), extra_protocols: ['gemini.generate'] } as Account, false, openaiType)
    await flushPromises()
    expect(section(w).summary).toBe('出口 2/4 · 协议转换 1 · 限定 1 个模型 · 2 个模型')
    expect([ticked(w, 'openai.chat', 'gemini.generate'), ticked(w, 'openai.responses_ws', 'openai.responses_ws')]).toEqual([true, false])
    await tick(w, 'openai.responses_ws', 'openai.responses_ws', true)
    await tick(w, 'openai.embeddings', 'openai.embeddings', true)
    await tick(w, 'openai.chat', 'gemini.generate', false)
    expect(section(w).summary).toBe('出口 4/4 · 限定 1 个模型 · 2 个模型')
    await submit(w)
    expect(mocks.patch).toHaveBeenCalledWith('/accounts/1', expect.objectContaining({
      protocols: null,
      extra_protocols: [],
      model_protocols: [{ models: ['claude-sonnet-4-5'], protocols: ['openai.responses_ws', 'openai.embeddings', 'anthropic.messages'] }]
    }))
  })

  it('creates an account on every declared protocol and no extra one unless told otherwise, and always says so', async () => {
    const w = render(undefined, false, openaiType)
    await flushPromises()
    expect(section(w).summary).toBe('出口 4/4 · 全部模型')
    await w.get('input').setValue('new')
    await submit(w)
    // extra_protocols is sent even when empty: an account created without the field opens none (design #25 §UB.1.4).
    expect(mocks.post).toHaveBeenCalledWith('/accounts', expect.objectContaining({ protocols: null, extra_protocols: [], model_protocols: [] }))
  })

  it('creates an account with the entries its plugin suggests ticked, and sends what is ticked when it is saved', async () => {
    const w = render(undefined, false, codexType)
    await flushPromises()
    expect(ticked(w, 'openai.responses', 'openai.chat')).toBe(true)
    expect(w.get('[data-testid="protocol-flow"] [data-protocol="openai.chat"]').text()).toContain('插件建议')
    expect(w.get('[data-testid="protocols-prefilled"]').text()).toBe('已按插件建议预先勾选 1 项，可以修改')
    expect(section(w).summary).toBe('出口 1/1 · 协议转换 1 · 全部模型')
    await w.get('input').setValue('new')
    await submit(w)
    expect(mocks.post).toHaveBeenLastCalledWith('/accounts', expect.objectContaining({ extra_protocols: ['openai.chat'] }))
    // Unticked by the user: the request says none, it does not leave the field out.
    await tick(w, 'openai.responses', 'openai.chat', false)
    await submit(w)
    expect(mocks.post.mock.lastCall![1]).toHaveProperty('extra_protocols', [])
    // A saved account is never given the suggestion.
    const saved = render(savedAccount(), false, codexType)
    await flushPromises()
    expect(ticked(saved, 'openai.responses', 'openai.chat')).toBe(false)
    expect(editorOf(saved).prefilled.value).toBe(0)
    expect(saved.find('[data-testid="protocols-prefilled"]').exists()).toBe(false)
  })

  it('creates an account with the model rules its plugin suggests, sends none once cleared, and never gives them to a saved one', async () => {
    const w = render(undefined, false, codexRulesType)
    await flushPromises()
    expect(editorOf(w).rules.value).toEqual({ 'gpt-image-2': ['openai.images'] })
    expect(w.get('[data-testid="protocols-prefilled"]').text()).toBe('已按插件建议预先勾选 2 项，可以修改')
    await w.get('input').setValue('new')
    await submit(w)
    expect(mocks.post).toHaveBeenLastCalledWith('/accounts', expect.objectContaining({
      models: ['gpt-5.5', 'gpt-image-2'], extra_protocols: ['openai.chat'], model_protocols: [{ models: ['gpt-image-2'], protocols: ['openai.images'] }]
    }))
    // Everything unticked: the request says none for both fields, it does not leave them out.
    editorOf(w).rules.value = {}
    await tick(w, 'openai.responses', 'openai.chat', false)
    await submit(w)
    expect(mocks.post.mock.lastCall![1]).toMatchObject({ extra_protocols: [], model_protocols: [] })
    const saved = render(savedAccount(), false, codexRulesType)
    await flushPromises()
    expect([editorOf(saved).rules.value, editorOf(saved).prefilled.value]).toEqual([{}, 0])
  })

  it('makes untouched suggested rules follow the auth method, and keeps changed ones', async () => {
    const plain = { ...codexRulesType, type: 'plain', creation_group: 'g', suggested_model_protocols: [] } as AccountType
    const rules = { ...codexRulesType, type: 'rules', creation_group: 'g' } as AccountType
    const w = render(undefined, false, plain)
    await flushPromises()
    const editor = editorOf(w)
    expect(editor.rules.value).toEqual({})
    await w.setProps({ accountType: rules })
    expect(editor.binding().model_protocols).toEqual([{ models: ['gpt-image-2'], protocols: ['openai.images'] }])
    await w.setProps({ accountType: plain })
    expect(editor.rules.value).toEqual({})
    editor.rules.value = { 'gpt-5.5': ['openai.responses'] }
    await w.setProps({ accountType: rules })
    expect(editor.rules.value).toEqual({ 'gpt-5.5': ['openai.responses'] })
  })

  it('fills a new account once with its plugin\'s createDefaults over the manifest, and never a saved one', async () => {
    const hook = vi.fn(() => ({ models: ['gpt-image-2'], rpm_limit: 30, extra_protocols: [], model_protocols: [{ models: ['gpt-image-2'], protocols: ['openai.images', 'openai.chat'] }] }))
    pluginStore.createDefaultsOf = hook
    try {
      const w = render(undefined, false, codexRulesType)
      await flushPromises()
      expect(hook).toHaveBeenCalledWith(expect.objectContaining({ plugin_key: codexRulesType.plugin_key, type: codexRulesType.type }))
      const editor = editorOf(w)
      expect([editor.extra.value, editor.rules.value]).toEqual([[], { 'gpt-image-2': ['openai.images', 'openai.chat'] }])
      expect(w.get('[data-testid="protocols-prefilled"]').text()).toBe('已按插件建议预先勾选 1 项，可以修改')
      // The reset button goes back to the plugin's suggestion, not the manifest's.
      editor.rules.value = {}
      await flushPromises()
      await w.get('[data-testid="protocols-reset-suggested"]').trigger('click')
      expect(editor.rules.value).toEqual({ 'gpt-image-2': ['openai.images', 'openai.chat'] })
      await w.get('input').setValue('new')
      await submit(w)
      expect(mocks.post).toHaveBeenLastCalledWith('/accounts', expect.objectContaining({ models: ['gpt-image-2'], rpm_limit: 30, extra_protocols: [] }))
      // A saved account is not filled: its own values, the hook never asked for them.
      hook.mockClear()
      const saved = render(savedAccount(), false, codexRulesType)
      await flushPromises()
      expect([editorOf(saved).rules.value, editorOf(saved).prefilled.value]).toEqual([{}, 0])
      await submit(saved)
      expect(mocks.patch.mock.lastCall![1]).not.toHaveProperty('rpm_limit', 30)
    } finally {
      pluginStore.createDefaultsOf = () => undefined
    }
  })

  it('keeps the models the user changed when the auth method changes, and lets untouched defaults follow', async () => {
    const a = { ...codexRulesType, type: 'a', creation_group: 'g', default_models: ['a1'] } as AccountType
    const b = { ...codexRulesType, type: 'b', creation_group: 'g', default_models: ['b1'], default_limits: { rpm_limit: 9 } } as unknown as AccountType
    const w = render(undefined, false, a)
    await flushPromises()
    expect(editorOf(w).models.value).toEqual(['a1'])
    await w.setProps({ accountType: b })
    expect(editorOf(w).models.value).toEqual(['b1'])
    w.getComponent(AccountModelsCard).props('editor').setModels(['mine'])
    await w.setProps({ accountType: a })
    expect(editorOf(w).models.value).toEqual(['mine'])
    await w.get('input').setValue('new')
    await submit(w)
    // rpm_limit was b's default, untouched: back to the core's.
    expect(mocks.post).toHaveBeenLastCalledWith('/accounts', expect.objectContaining({ models: ['mine'], rpm_limit: 0 }))
  })

  it('leaves the protocols of an account whose type is gone out of the request', async () => {
    const w = shallowMount(AccountEditor, { props: { accountType: null, account: { ...bound(), orphaned: true } as Account }, global: { plugins: [i18n] } })
    await flushPromises()
    expect(w.findComponent(ProtocolsCard).exists()).toBe(false)
    await submit(w)
    const body = mocks.patch.mock.calls[0][1]
    expect(body).not.toHaveProperty('protocols')
    expect(body).not.toHaveProperty('extra_protocols')
    expect(body).not.toHaveProperty('model_protocols')
  })

  it('does not save while a model has no protocol or the account opens none, and shows the section', async () => {
    const w = render({ ...bound(), model_protocols: [{ models: ['gpt-5.6'], protocols: [] }] } as Account, false, openaiType)
    await flushPromises()
    expect(marked(w)).toContain('models')
    expect(w.get('[data-testid="protocol-issues"]').text()).toContain('gpt-5.6')
    await submit(w)
    expect(mocks.patch).not.toHaveBeenCalled()
    expect(nav(w).props('modelValue')).toBe('models')
    editorOf(w).rules.value = {}
    await flushPromises()
    expect(marked(w)).not.toContain('models')
    // Every exit unticked.
    await tick(w, 'openai.chat', 'openai.chat', false)
    await tick(w, 'openai.responses', 'openai.responses', false)
    await submit(w)
    expect(mocks.patch).not.toHaveBeenCalled()
    await tick(w, 'openai.chat', 'openai.chat', true)
    await submit(w)
    expect(mocks.patch).toHaveBeenCalledWith('/accounts/1', expect.objectContaining({ protocols: ['openai.chat'], model_protocols: [] }))
  })

  it('does not save while the JSON view holds a text it cannot take', async () => {
    const w = render(bound(), false, openaiType)
    await flushPromises()
    await w.get('[data-testid="protocols-view"]').findAll('input[type="radio"]')[1].setValue()
    const json = w.get('[data-testid="protocols-json"]')
    expect(w.find('[data-testid="protocol-flow"]').exists()).toBe(false)
    await json.setValue('{"openai.chat": 1}')
    await submit(w)
    expect(mocks.patch).not.toHaveBeenCalled()
    expect(nav(w).props('modelValue')).toBe('models')
    await json.setValue('{"openai.chat": {"models": ["*"]}}')
    await submit(w)
    expect(mocks.patch).toHaveBeenCalledWith('/accounts/1', expect.objectContaining({ protocols: ['openai.chat'], extra_protocols: [], model_protocols: [] }))
  })

  it('shows the server errors of the three fields in the card and marks the section', async () => {
    mocks.patch.mockRejectedValueOnce(new ApiError(400, { code: 'invalid_argument', message: 'invalid', details: { fields: [
      { field: 'protocols[1]', code: 'invalid', message: '不是本平台协议' },
      { field: 'extra_protocols[0]', code: 'unsupported', message: 'no converter serves this protocol for the account type' },
      { field: 'extra_protocols[1]', code: 'native', message: 'the account type declares this protocol' },
      { field: 'extra_protocols', code: 'too_many', message: '太多了' },
      { field: 'model_protocols[0].protocols[0]', code: 'invalid', message: '不能服务此协议' }
    ] } }))
    const w = render({ ...bound(), extra_protocols: ['acme.chat', 'openai.chat'] } as Account, false, openaiType)
    await flushPromises()
    await submit(w)
    expect(nav(w).props('modelValue')).toBe('models')
    expect(marked(w)).toContain('models')
    // An item's error is worded by its code, with the protocol's name; any other is the server's; an entry's names its models.
    expect(w.findAll('[data-testid="protocols-error"]').map(l => l.text())).toEqual([
      'openai.responses: 不是本平台协议',
      'acme.chat 当前没有可用的转换器', 'Chat Completions 是这个账号类型直接支持的协议，不用勾选', '太多了',
      '第 1 条（claude-sonnet-4-5）：不能服务此协议'
    ])
  })

  it('greys the conversion loss policy while the account converts nothing', async () => {
    const hint = (w: ReturnType<typeof render>) => w.get('[data-testid="account-conversion-policy-hint"]').text()
    const plain = render({ ...savedAccount(), conversion_loss_policy: 'safe' } as Account, false, openaiType)
    await flushPromises()
    expect(policy(plain).attributes('disabled')).toBeDefined()
    expect(hint(plain)).toBe('未开启协议转换：协议卡里没有勾选经通用协议转换的入口')
    // The saved policy is kept and sent as it is.
    await submit(plain)
    expect(mocks.patch).toHaveBeenCalledWith('/accounts/1', expect.objectContaining({ conversion_loss_policy: 'safe' }))
    // An entry ticked turns it on.
    await tick(plain, 'openai.chat', 'anthropic.messages', true)
    expect(policy(plain).attributes('disabled')).toBeUndefined()
    expect(hint(plain)).toBe('生效：安全（覆盖账号分组设置）')
    // So does a saved one (Codex chat), until it is unticked.
    const extra = render({ ...savedAccount(), extra_protocols: ['openai.chat'] } as Account, false, codexType)
    await flushPromises()
    expect(policy(extra).attributes('disabled')).toBeUndefined()
    await tick(extra, 'openai.responses', 'openai.chat', false)
    expect(policy(extra).attributes('disabled')).toBeDefined()
  })

  it('keeps what was ticked when the auth method changes to a type with the same protocols, and starts over otherwise', async () => {
    const device = { ...openaiType, type: 'device', creation_group: 'g' } as AccountType
    const oauth = { ...openaiType, type: 'oauth', creation_group: 'g' } as AccountType
    const other = { ...codexType, type: 'codex', creation_group: 'g' } as AccountType
    const w = render(undefined, false, device)
    await flushPromises()
    const editor = editorOf(w)
    await tick(w, 'openai.embeddings', 'openai.embeddings', false)
    await w.setProps({ accountType: oauth })
    expect(editor.binding().protocols).toEqual(['openai.chat', 'openai.responses', 'openai.responses_ws'])
    // The ticked entries carry over alike.
    await tick(w, 'openai.chat', 'anthropic.messages', true)
    await w.setProps({ accountType: device })
    expect(editor.binding().extra_protocols).toEqual(['anthropic.messages'])
    // Another set of protocols: the defaults of the new type, with what its plugin suggests.
    await w.setProps({ accountType: other })
    expect(editor.binding()).toEqual({ protocols: null, extra_protocols: ['openai.chat'], model_protocols: [] })
  })
})

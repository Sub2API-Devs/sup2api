import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import { STORE, installedPlugin, serveStore } from '@/testing/marketFixtures'

const mocks = vi.hoisted(() => ({ firstPage: vi.fn(), raw: vi.fn(), get: vi.fn(async () => []), perms: null as string[] | null }))
vi.mock('@/composables/lookups', async original => ({ ...(await original<object>()), fetchFirstPage: mocks.firstPage }))
vi.mock('@sub2api/host', async original => ({ ...(await original<object>()), requestRaw: mocks.raw, api: { get: mocks.get, list: vi.fn(async () => ({ items: [] })) } }))
vi.mock('vue-router', () => ({ useRouter: () => ({ push: vi.fn() }), RouterLink: { props: ['to'], template: '<a :data-to="JSON.stringify(to)"><slot /></a>' } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ has: (p: string) => !mocks.perms || mocks.perms.includes(p) }) }))
enableAutoUnmount(afterEach)

import PluginsView from './PluginsView.vue'

const INSTALLED = [
  installedPlugin('codex', '0.2.1', { builtin: true }),
  installedPlugin('gemini', '1.0.0', { signature_status: 'indexed' }),
  installedPlugin('_erio__codex', '1.0.0', { signature_status: 'indexed', trust: 'community' }),
  installedPlugin('_ourteam__billing', '0.1.0', { trust: 'community' })
]
const tt = (key: string, named: Record<string, unknown> = {}) => i18n.global.t(key, named)

async function render() {
  const w = mount(PluginsView, { global: { plugins: [i18n], stubs: { teleport: true, RetiredKeys: true } } })
  await flushPromises()
  return w
}
const row = (w: Awaited<ReturnType<typeof render>>, key: string) => w.findAll('tr').find(r => r.find(`[data-plugin-id="${key}"]`).exists())!

const CONVERTERS = [
  { protocol: 'openai.chat', side: 'inbound' as const, state: 'inactive' as const, reason: 'owner_kept' as const, owner: 'core', active_provider: 'core' },
  { protocol: 'acme.talk', side: 'outbound' as const, state: 'inactive' as const, reason: 'brand_new_code' as never, owner: 'other', active_provider: 'other' },
  { protocol: 'acme.lines', side: 'inbound' as const, state: 'owner' as const, reason: '' as const, owner: '_acme__codec', active_provider: '_acme__codec' }
]

describe('PluginsView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mocks.perms = null
    i18n.global.locale.value = 'zh'
    mocks.firstPage.mockImplementation(serveStore({ installed: INSTALLED }))
    localStorage.clear()
    mocks.raw.mockResolvedValue({ data: STORE, host_version: '0.1.5' })
  })

  it('counts the upgrades against the official store default channel, whatever the viewer last browsed', async () => {
    localStorage.setItem('s2a.market', JSON.stringify({ store: 1, channels: { 1: 2 } }))
    const w = await render()
    expect(mocks.firstPage).not.toHaveBeenCalledWith('/market/sources', expect.anything())
    expect(mocks.raw).toHaveBeenCalledWith('GET', '/market/plugins', { query: {} })
    expect(w.get('[data-testid="plugins-updatable"]').text()).toBe(tt('market.updatable', { n: 2 }))
  })

  it('refreshes the list and the upgrades, the index fetched afresh', async () => {
    const w = await render()
    await w.get('[data-testid="plugins-refresh"]').trigger('click')
    await flushPromises()
    expect(mocks.raw).toHaveBeenLastCalledWith('GET', '/market/plugins', { query: { refresh: true } })
  })

  it('filters the plugins the store has a newer version of', async () => {
    const w = await render()
    await w.findComponent({ name: 'SSelect' }).vm.$emit('update:modelValue', 'upgrade')
    await flushPromises()
    expect(w.findAll('[data-plugin-id]').map(e => e.attributes('data-plugin-id'))).toEqual(['codex', '_erio__codex'])
  })

  it('shows the upgrade without a link to the consent to a viewer who cannot install', async () => {
    mocks.perms = ['plugin:read', 'plugin:market:read']
    const w = await render()
    const badge = row(w, 'codex').get('[data-testid="plugin-upgrade-badge"]')
    expect(badge.text()).toBe(tt('market.upgradeBadge', { version: '0.2.3' }))
    expect(badge.element.tagName).not.toBe('A')
    expect(row(w, 'codex').find('a[data-to]').exists()).toBe(false)
  })

  it('offers the upgrade of a plugin the store has newer, linking to its consent', async () => {
    const w = await render()
    const codex = row(w, 'codex')
    expect(codex.get('[data-testid="plugin-upgrade-badge"]').text()).toBe(tt('market.upgradeBadge', { version: '0.2.3' }))
    expect(codex.find('[data-testid="plugin-upgrade"]').exists()).toBe(true)
    expect(row(w, 'gemini').find('[data-testid="plugin-upgrade-badge"]').exists()).toBe(false)
    expect(row(w, '_erio__codex').get('[data-testid="plugin-upgrade-badge"]').text()).toBe(tt('market.upgradeBadge', { version: '1.2.0' }))
  })

  it('shows where each version came from and the id as publisher/key', async () => {
    const w = await render()
    const source = (key: string) => row(w, key).get('[data-source]').attributes('data-source')
    expect(source('codex')).toBe('builtin')
    expect(source('gemini')).toBe('market')
    expect(source('_ourteam__billing')).toBe('upload')
    expect(row(w, '_erio__codex').get('[data-plugin-id]').text()).toBe('erio/codex')
    expect(w.get('[data-testid="plugins-footnote"]').text()).toContain(tt('market.identityNote'))
  })

  it('does not read the store without the market permission', async () => {
    mocks.perms = ['plugin:read', 'plugin:install']
    const w = await render()
    expect(mocks.raw).not.toHaveBeenCalled()
    expect(w.find('[data-testid="plugins-market"]').exists()).toBe(false)
    expect(w.find('[data-testid="plugin-upgrade-badge"]').exists()).toBe(false)
  })

  it('disables manual upload with a superadmin hint when lacking plugin:grant:critical while keeping market upgrade enabled', async () => {
    mocks.perms = ['plugin:read', 'plugin:market:read', 'plugin:install']
    const w = await render()
    const upload = w.get('[data-testid="plugins-upload"]')
    expect((upload.element as HTMLButtonElement).disabled).toBe(true)
    expect(upload.attributes('title')).toBe(tt('plugins.list.uploadSuperadminOnly'))
    expect(w.find('[data-testid="plugins-market"]').exists()).toBe(true)
    expect(row(w, 'codex').find('[data-testid="plugin-upgrade"]').exists()).toBe(true)

    mocks.perms = ['plugin:read', 'plugin:market:read', 'plugin:install', 'plugin:grant:critical']
    const superW = await render()
    const superUpload = superW.get('[data-testid="plugins-upload"]')
    expect((superUpload.element as HTMLButtonElement).disabled).toBe(false)
    expect(superUpload.attributes('title')).toBeUndefined()
  })

  it('counts the converters not in force, says why on hover and links to the converters tab', async () => {
    mocks.firstPage.mockImplementation(
      serveStore({ installed: [...INSTALLED, installedPlugin('_acme__codec', '1.2.0', { converters: CONVERTERS, answer_modes: [{ account_type: 'acme_key', platform: 'acme', answer: 'plugin' }] })] })
    )
    const w = await render()
    const codec = row(w, '_acme__codec')
    const link = codec.get('[data-testid="plugin-inactive-converters"]')
    expect(link.text()).toBe('2 项转换器未生效')
    expect(JSON.parse(link.attributes('data-to')!)).toBe('/plugins/_acme__codec?tab=converters')
    // One line per converter out of force; a reason the console does not know is shown as its code.
    expect(link.attributes('title')).toBe('Chat Completions 入站：安装时选择了保留现有转换器\nacme.talk 出站：brand_new_code')
    expect(codec.get('[data-testid="plugin-answers"]').text()).toBe('回答经插件')
    // A plugin whose converters are all in force, or that has none, is not marked.
    expect(row(w, 'codex').find('[data-testid="plugin-inactive-converters"]').exists()).toBe(false)
    expect(row(w, 'codex').find('[data-testid="plugin-answers"]').exists()).toBe(false)
  })

  it('does not count the converters of a disabled plugin: its status says why they are out of force', async () => {
    // A converter chosen while the plugin was off waits for the same thing.
    const off = CONVERTERS.map((c, i) => ({ ...c, reason: i ? 'chosen_not_enabled' as const : 'plugin_disabled' as const }))
    mocks.firstPage.mockImplementation(serveStore({ installed: [...INSTALLED, installedPlugin('_acme__codec', '1.2.0', { status: 'disabled', converters: off })] }))
    const w = await render()
    expect(row(w, '_acme__codec').find('[data-testid="plugin-inactive-converters"]').exists()).toBe(false)
  })
})

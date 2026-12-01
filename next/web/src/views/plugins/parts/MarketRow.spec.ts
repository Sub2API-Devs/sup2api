import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { i18n } from '@/i18n'
import { channel, marketVersion, storePlugin } from '@/testing/marketFixtures'
import MarketRow from './MarketRow.vue'

const tool = storePlugin('acme', 'tool', {
  versions: [marketVersion('1.0.0'), marketVersion('0.9.0', { deprecated: { reason: { en: 'broken' } } })]
})

const render = (props: Partial<InstanceType<typeof MarketRow>['$props']> = {}) =>
  mount(MarketRow, {
    props: { plugin: tool, channel: channel(1), installedVersion: '', state: 'install', blocked: '', canInstall: true, ...props },
    global: { plugins: [i18n], stubs: { RouterLink: { props: ['to'], template: '<a><slot /></a>' } } }
  })

describe('MarketRow', () => {
  it('shows the id as publisher/key, the core it needs and installs the latest version', async () => {
    i18n.global.locale.value = 'en'
    const w = render()
    expect(w.get('[data-plugin-id]').text()).toBe('acme/tool')
    expect(w.text()).toContain(i18n.global.t('market.requiresCore', { range: '>=0.1.0' }))
    await w.get('[data-testid="market-install"]').trigger('click')
    expect(w.emitted('install')).toEqual([['1.0.0']])
  })
  it('notes the deprecated version', () => {
    expect(render().get('[data-testid="market-version-deprecated"]').text()).toContain('v0.9.0')
  })
  it('explains and disables a blocked install', () => {
    const w = render({ blocked: 'revoked' })
    expect(w.get('[data-testid="market-blocked"]').text()).toContain('revoked')
    expect(w.get('[data-testid="market-not-installable"]').attributes('disabled')).toBeDefined()
    expect(w.find('[data-testid="market-versions"]').exists()).toBe(false)
  })
  it('offers no install without plugin:install, only the versions', () => {
    const w = render({ canInstall: false })
    expect(w.find('[data-testid="market-install"]').exists()).toBe(false)
    expect(w.find('[data-testid="market-versions"]').exists()).toBe(true)
  })
  it('marks a plugin no version of which this cluster supports, with why', () => {
    i18n.global.locale.value = 'en'
    const issue = { code: 'node_platform_missing' as const, node_id: 'n2', platform: 'linux-arm64', message: '' }
    const plugin = storePlugin('acme', 'arm', { supported: false, unsupported_reasons: [issue], versions: [marketVersion('1.0.0', { supported: false, unsupported_reasons: [issue] })] })
    const w = render({ plugin, blocked: 'none supported' })
    expect(w.get('[data-testid="market-unsupported"]').attributes('title')).toBe('node n2 (linux-arm64) has no package')
    expect(w.get('[data-testid="market-not-installable"]').attributes('disabled')).toBeDefined()
  })
  it('explains a newer version this cluster does not support', () => {
    i18n.global.locale.value = 'en'
    const issue = { code: 'platform_unsupported' as const, platform: 'linux-arm64', message: '' }
    const plugin = storePlugin('acme', 'tool', { unsupported_reasons: [issue], unsupported_version: '2.0.0', versions: [marketVersion('2.0.0', { supported: false, unsupported_reasons: [issue] }), marketVersion('1.0.0')] })
    const w = render({ plugin, installedVersion: '1.0.0', state: 'installed' })
    expect(w.find('[data-testid="market-unsupported"]').exists()).toBe(false)
    expect(w.get('[data-testid="market-newer-unsupported"]').text()).toContain('v2.0.0 does not support this cluster: linux-arm64 is not supported')
  })
  it('offers no install of a plugin without an installable version, saying why', () => {
    i18n.global.locale.value = 'en'
    const plugin = storePlugin('acme', 'tool', { latest_version: '', versions: [marketVersion('1.0.0', { deprecated: { reason: { en: 'broken' } } })] })
    const w = render({ plugin, blocked: i18n.global.t('market.noInstallable') })
    expect(w.find('[data-testid="market-install"]').exists()).toBe(false)
    expect(w.get('[data-testid="market-not-installable"]').attributes('disabled')).toBeDefined()
    expect(w.get('[data-testid="market-blocked"]').text()).toBe('No version can be installed.')
    expect(w.find('[data-testid="market-newer-unsupported"]').exists()).toBe(false)
  })
})

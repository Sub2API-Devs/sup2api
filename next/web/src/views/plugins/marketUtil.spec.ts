import { describe, expect, it } from 'vitest'
import type { MarketPlugin } from '@/api/marketTypes'
import type { PluginSummary } from '@/api/types'
import { marketVersion as mv, storePlugin } from '@/testing/marketFixtures'
import {
  deprecatedVersion,
  marketStateOf,
  matches,
  newerIncompatible,
  noCompatible,
  noInstallable,
  offersVersion,
  platformReasons,
  pluginSource,
  pluginUnsupported,
  publisherBlocked,
  publisherOptions,
  releaseTag,
  repoURL,
  shortSha,
  stateMatches,
  unsupported,
  unsupportedNewest,
  upgradesByPlugin
} from './marketUtil'
import { i18n } from '@/i18n'
import type { PlatformIssue } from '@/api/marketTypes'

const reason = { reason: { en: 'old', zh: '旧' } }

function plugin(over: Partial<MarketPlugin> = {}): MarketPlugin {
  return storePlugin('acme', 'tool', {
    name: { en: 'Tool' },
    publisher_name: { en: 'Acme' },
    trust: 'verified',
    repo: 'acme/tool',
    versions: [mv('1.0.0'), mv('1.1.0', { deprecated: reason }), mv('2.0.0', { compatible: false })],
    ...over
  })
}

describe('market versions', () => {
  it('reports a newer version this core cannot run, beside the latest one the core reports', () => {
    expect(newerIncompatible(plugin())).toBe('2.0.0')
    expect(newerIncompatible(plugin({ latest_version: '' }))).toBe('')
    expect(newerIncompatible(plugin({ versions: [mv('1.0.0')] }))).toBe('')
  })
  it('reports a listing no version of which runs on this core', () => {
    expect(noCompatible(plugin())).toBe(false)
    expect(noCompatible(plugin({ versions: [mv('2.0.0', { compatible: false })] }))).toBe(true)
    expect(noCompatible(plugin({ versions: [] }))).toBe(false)
  })
})

describe('market publishers', () => {
  it('blocks the plugins of a revoked or unlisted publisher', () => {
    expect(publisherBlocked(plugin())).toBe(false)
    expect(publisherBlocked(plugin({ publisher_status: 'revoked' }))).toBe(true)
    expect(publisherBlocked(plugin({ publisher_status: 'missing' }))).toBe(true)
  })
  it('offers each publisher once, by name, and searches by it', () => {
    const items = [plugin(), plugin({ key: 'b' }), plugin({ key: 'c', publisher: 'zed', publisher_name: undefined }), plugin({ publisher: 'sub2api', publisher_name: { en: 'Sub2API' } })]
    expect(publisherOptions(items)).toEqual([
      { value: 'sub2api', label: 'Sub2API' },
      { value: 'acme', label: 'Acme' },
      { value: 'zed', label: 'zed' }
    ])
    expect(matches(plugin(), 'acme')).toBe(true)
    expect(matches(plugin(), 'acme/tool')).toBe(true)
    expect(matches(plugin(), 'nothing')).toBe(false)
  })
  it('links the GitHub repository', () => {
    expect(repoURL(plugin())).toBe('https://github.com/acme/tool')
    expect(repoURL(plugin({ repo: undefined }))).toBe('')
  })
})

const installed = (key: string, version: string | null, over: Partial<PluginSummary> = {}): PluginSummary =>
  ({ key, name: { en: key }, status: 'enabled', active_version: version, ...over }) as PluginSummary

describe('market state', () => {
  it('offers an upgrade only to the latest version, by the plugin row first', () => {
    expect(marketStateOf(plugin(), undefined)).toBe('install')
    expect(marketStateOf(plugin(), installed('_acme__tool', '0.9.0'))).toBe('upgrade')
    expect(marketStateOf(plugin(), installed('_acme__tool', '1.0.0'))).toBe('installed')
    expect(marketStateOf(plugin({ installed_version: '0.1.0' }), undefined)).toBe('upgrade')
    expect(marketStateOf(plugin(), installed('_acme__tool', null))).toBe('installed')
  })
  it('filters by state: updates, installed, not installed', () => {
    expect(['install', 'upgrade', 'installed'].filter(s => stateMatches(s as never, 'upgrade'))).toEqual(['upgrade'])
    expect(['install', 'upgrade', 'installed'].filter(s => stateMatches(s as never, 'installed'))).toEqual(['upgrade', 'installed'])
    expect(['install', 'upgrade', 'installed'].filter(s => stateMatches(s as never, 'notInstalled'))).toEqual(['install'])
    expect(['install', 'upgrade', 'installed'].filter(s => stateMatches(s as never, ''))).toHaveLength(3)
  })
  it('never offers a built-in plugin a version below the installed one', () => {
    const v = (version: string) => mv(version)
    expect(offersVersion(plugin({ builtin: true }), v('0.9.0'), '1.0.0')).toBe(false)
    expect(offersVersion(plugin(), v('0.9.0'), '1.0.0')).toBe(true)
    expect(offersVersion(plugin({ builtin: true }), v('1.1.0'), '1.0.0')).toBe(true)
    expect(offersVersion(plugin({ builtin: true }), v('1.0.0'), '1.0.0')).toBe(false)
    expect(offersVersion(plugin(), mv('2.0.0', { compatible: false }), '')).toBe(false)
  })
  it('notes the newest deprecated version, unless the whole plugin is deprecated', () => {
    expect(deprecatedVersion(plugin())?.version).toBe('1.1.0')
    expect(deprecatedVersion(plugin({ deprecated: reason }))).toBeUndefined()
  })
  it('counts the upgrades of installed plugins by plugin id, skipping blocked publishers', () => {
    const items = [plugin(), plugin({ id: 'codex', key: 'codex', publisher: 'sub2api' }), plugin({ id: '_bad__x', publisher_status: 'revoked' })]
    const rows = [installed('_acme__tool', '0.9.0'), installed('codex', '1.0.0'), installed('_bad__x', '0.1.0'), installed('_other__tool', '0.1.0')]
    expect(Object.keys(upgradesByPlugin(items, rows))).toEqual(['_acme__tool'])
  })
})

describe('market text', () => {
  it('shortens a sha256 and names a release by its tag', () => {
    expect(shortSha('9f3a6d0be41c7a28f5e0d93b1c66a4e2b8d17f0c5a93e4d2b16c78a0e5f4c21e')).toBe('9f3a…c21e')
    expect(releaseTag('https://github.com/a/b/releases/tag/plugin-codex-v0.2.3')).toBe('plugin-codex-v0.2.3')
    expect(releaseTag(undefined)).toBe('')
  })
})

describe('installed source', () => {
  it('is built-in for a built-in plugin, else the store for an indexed version, else a manual upload', () => {
    expect(pluginSource({ signature_status: 'indexed', builtin: true })).toBe('builtin')
    expect(pluginSource({ signature_status: 'valid', builtin: true })).toBe('builtin')
    expect(pluginSource({ signature_status: 'indexed', builtin: false })).toBe('market')
    expect(pluginSource({ signature_status: 'valid', builtin: false })).toBe('upload')
    expect(pluginSource({ signature_status: 'unsigned' })).toBe('upload')
  })
})

describe('platform support (CONTRACTS §146)', () => {
  const issues: PlatformIssue[] = [
    { code: 'platform_unsupported', platform: 'linux-arm64', message: 'linux-arm64 is not supported' },
    { code: 'node_platform_missing', node_id: 'n2', platform: 'linux-arm64', message: 'node n2 (linux-arm64) has no package' },
    { code: 'node_platform_unknown', node_id: 'n3', message: 'node n3 does not report its platform' }
  ]
  const arm = mv('3.0.0', { supported: false, unsupported_reasons: issues })

  it('reads whether a version and a plugin are supported', () => {
    expect(unsupported(mv('1.0.0'))).toBe(false)
    expect(unsupported(arm)).toBe(true)
    expect(pluginUnsupported(plugin())).toBe(false)
    expect(pluginUnsupported(plugin({ supported: false }))).toBe(true)
  })
  it('never offers an unsupported version', () => {
    expect(offersVersion(plugin(), arm, '1.0.0')).toBe(false)
  })
  it('names the version the plugin\'s reasons are of, as the core says', () => {
    expect(unsupportedNewest(plugin())).toBeUndefined()
    const versions = [mv('1.0.0'), arm, mv('4.0.0', { compatible: false })]
    expect(unsupportedNewest(plugin({ versions, unsupported_reasons: issues, unsupported_version: '3.0.0' }))?.version).toBe('3.0.0')
    // Not looked for again in the versions: without unsupported_version there is none.
    expect(unsupportedNewest(plugin({ versions, unsupported_reasons: issues }))).toBeUndefined()
  })
  it('finds no installable version only for a plugin not installed without latest_version', () => {
    expect(noInstallable(plugin({ latest_version: '' }), 'install')).toBe(true)
    expect(noInstallable(plugin({ latest_version: '1.0.0' }), 'install')).toBe(false)
    expect(noInstallable(plugin({ latest_version: '' }), 'installed')).toBe(false)
  })
  it('words each reason in the console language', () => {
    i18n.global.locale.value = 'zh'
    expect(platformReasons(i18n.global.t, issues)).toBe('不支持 linux-arm64；节点 n2（linux-arm64）无对应包；节点 n3 核心版本过旧，平台未知')
    i18n.global.locale.value = 'en'
    expect(platformReasons(i18n.global.t, [{ code: 'cluster_unknown', message: '' }])).toBe('the platforms of the live nodes could not be read')
  })
})

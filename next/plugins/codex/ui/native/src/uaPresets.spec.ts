import { describe, expect, it } from 'vitest'
import { localizedText } from '@sub2api/ui'
import { HEADER_VALUE } from './settings'
import {
  buildUserAgentForOS,
  CODEX_CLI_VERSION,
  DEFAULT_ORIGINATOR,
  findOSPreset,
  formatPresetUserAgent,
  parsePresetUserAgent,
  pickRandomPresetUserAgent,
  syncPresetOriginator,
  UA_OS_PRESETS
} from './uaPresets'

describe('uaPresets', () => {
  it('round-trips every built-in OS, version/arch, and terminal/shell preset cleanly with no unknown tokens', () => {
    expect(UA_OS_PRESETS.length).toBeGreaterThanOrEqual(6)
    for (const group of UA_OS_PRESETS) {
      expect(group.versions.length).toBeGreaterThan(0)
      expect(group.shells.length).toBeGreaterThan(0)
      expect(localizedText(group.shells[0]!.label, 'zh')).toContain('默认')
      expect(localizedText(group.shells[0]!.label, 'en')).toContain('Default')
      for (const ver of group.versions) {
        for (const shell of group.shells) {
          expect(shell.token).not.toBe('unknown')
          const ua = formatPresetUserAgent(group.id, ver.id, shell.token)
          expect(HEADER_VALUE.test(ua)).toBe(true)
          expect(ua).toBe(`${DEFAULT_ORIGINATOR}/${CODEX_CLI_VERSION} (${group.osType} ${ver.version}; ${ver.arch}) ${shell.token}`)
          expect(parsePresetUserAgent(ua)).toEqual({
            mode: group.id,
            osId: group.id,
            versionId: ver.id,
            shellToken: shell.token
          })
        }
      }
    }

    const winTokens = findOSPreset('windows')!.shells.map((s) => s.token)
    expect(winTokens).toEqual(expect.arrayContaining(['WindowsTerminal', 'powershell', 'pwsh', 'cmd']))
  })

  it('classifies empty, custom terminal/shell, and full custom User-Agent strings accurately', () => {
    expect(parsePresetUserAgent('')).toEqual({ mode: 'default' })
    expect(parsePresetUserAgent('   ')).toEqual({ mode: 'default' })
    expect(parsePresetUserAgent('my-custom-agent/2.0')).toEqual({ mode: 'custom' })
    expect(parsePresetUserAgent('codex_cli_rs/0.174.0 (FreeBSD 14.2; x86_64) xterm')).toEqual({ mode: 'custom' })
    expect(parsePresetUserAgent('codex_cli_rs/0.172.0 (Mac OS 15.5; arm64) Apple_Terminal/455')).toEqual({
      mode: 'macos',
      osId: 'macos',
      versionId: 'macos-15.5-arm64',
      shellToken: 'Apple_Terminal/455'
    })
    expect(parsePresetUserAgent('codex_cli_rs/0.174.0 (Windows 10.0.26100; x86_64) Tabby/1.0.215')).toEqual({
      mode: 'windows',
      osId: 'windows',
      versionId: 'win-10.0.26100-x86_64',
      shellToken: 'Tabby/1.0.215',
      customShell: true
    })
    expect(syncPresetOriginator('codex_cli_rs/0.174.0 (Windows 10.0.26100; x86_64) Tabby/1.0.215', 'codex_exec')).toBe(
      'codex_exec/0.174.0 (Windows 10.0.26100; x86_64) Tabby/1.0.215'
    )
  })

  it('preserves a shared terminal across OS switches and falls back when OS-exclusive', () => {
    const shared = buildUserAgentForOS('windows', 'vscode/1.105.1', 'codex_exec')
    expect(shared).toBe('codex_exec/0.174.0 (Windows 10.0.26100; x86_64) vscode/1.105.1')

    const fallback = buildUserAgentForOS('macos', 'WindowsTerminal')
    expect(fallback).toBe('codex_cli_rs/0.174.0 (Mac OS 15.5; arm64) Apple_Terminal/455')
  })

  it('supports custom originators containing spaces or slashes when parsing presets', () => {
    const customOrig = formatPresetUserAgent('macos', 'macos-15.5-arm64', 'Apple_Terminal/455', 'my team/cli')
    expect(parsePresetUserAgent(customOrig)).toEqual({
      mode: 'macos',
      osId: 'macos',
      versionId: 'macos-15.5-arm64',
      shellToken: 'Apple_Terminal/455'
    })
  })

  it('picks a valid built-in preset different from the current User-Agent', () => {
    const first = pickRandomPresetUserAgent('', undefined, () => 0)
    const second = pickRandomPresetUserAgent(first, undefined, () => 0)
    expect(second).not.toBe(first)
    expect(parsePresetUserAgent(first).osId).toBeDefined()
    expect(parsePresetUserAgent(second).osId).toBeDefined()
  })
})

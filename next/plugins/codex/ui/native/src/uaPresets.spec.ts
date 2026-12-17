import { describe, expect, it } from 'vitest'
import { localizedText } from '@sub2api/ui'
import { HEADER_VALUE } from './settings'
import {
  buildUserAgentForOS,
  CODEX_CLI_VERSION,
  DEFAULT_ORIGINATOR,
  findOSPreset,
  formatPresetUserAgent,
  isLinuxUserAgent,
  osInfoVersion,
  parsePresetUserAgent,
  pickRandomPresetUserAgent,
  syncPresetOriginator,
  UA_OS_PRESETS
} from './uaPresets'

describe('uaPresets', () => {
  it('round-trips every built-in OS, version/arch, and terminal/shell preset cleanly with no unknown tokens', () => {
    // Linux only: the TLS fingerprint is the official Linux build's.
    expect(UA_OS_PRESETS.map((g) => g.id)).toEqual(['ubuntu', 'debian', 'arch', 'fedora'])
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
          expect(isLinuxUserAgent(ua)).toBe(true)
          expect(ua).toBe(
            `${DEFAULT_ORIGINATOR}/${CODEX_CLI_VERSION} (${group.osType} ${osInfoVersion(ver.version)}; ${ver.arch}) ${shell.token} (${DEFAULT_ORIGINATOR}; ${CODEX_CLI_VERSION})`
          )
          expect(parsePresetUserAgent(ua)).toEqual({
            mode: group.id,
            osId: group.id,
            versionId: ver.id,
            shellToken: shell.token
          })
        }
      }
    }
    expect(findOSPreset('macos')).toBeUndefined()
    expect(findOSPreset('windows')).toBeUndefined()
  })

  it('classifies empty, custom terminal/shell, and full custom User-Agent strings accurately', () => {
    expect(parsePresetUserAgent('')).toEqual({ mode: 'default' })
    expect(parsePresetUserAgent('   ')).toEqual({ mode: 'default' })
    expect(parsePresetUserAgent('my-custom-agent/2.0')).toEqual({ mode: 'custom' })
    expect(parsePresetUserAgent('codex_cli_rs/0.178.0 (FreeBSD 14.2; x86_64) xterm')).toEqual({ mode: 'custom' })
    // macOS and Windows are no presets any more: a stored one reads as custom.
    expect(parsePresetUserAgent('codex_cli_rs/0.172.0 (Mac OS 15.5; arm64) Apple_Terminal/455')).toEqual({ mode: 'custom' })
    expect(parsePresetUserAgent('codex-tui/0.178.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.178.0)')).toEqual({ mode: 'custom' })
    expect(syncPresetOriginator('codex_cli_rs/0.174.0 (Windows 10.0.26100; x86_64) Tabby/1.0.215', 'codex_exec')).toBeUndefined()
    expect(parsePresetUserAgent('codex_cli_rs/0.174.0 (Ubuntu 24.4.0; x86_64) Tabby/1.0.215')).toEqual({
      mode: 'ubuntu',
      osId: 'ubuntu',
      versionId: 'ubuntu-24.04-x86_64',
      shellToken: 'Tabby/1.0.215',
      customShell: true
    })
    expect(syncPresetOriginator('codex_cli_rs/0.174.0 (Ubuntu 24.4.0; x86_64) Tabby/1.0.215', 'codex_exec')).toBe(
      'codex_exec/0.178.0 (Ubuntu 24.4.0; x86_64) Tabby/1.0.215 (codex_exec; 0.178.0)'
    )
    // The TUI form (os_info versions, client suffix) parses back to its preset (including 0.174.0 / 0.175.0 / 0.177.3 legacy presets).
    expect(parsePresetUserAgent('codex-tui/0.174.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.174.0)')).toEqual({
      mode: 'debian',
      osId: 'debian',
      versionId: 'debian-13-x86_64',
      shellToken: 'xterm-256color'
    })
    expect(parsePresetUserAgent('codex-tui/0.175.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.175.0)')).toEqual({
      mode: 'debian',
      osId: 'debian',
      versionId: 'debian-13-x86_64',
      shellToken: 'xterm-256color'
    })
    expect(parsePresetUserAgent('codex-tui/0.177.3 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.177.3)')).toEqual({
      mode: 'debian',
      osId: 'debian',
      versionId: 'debian-13-x86_64',
      shellToken: 'xterm-256color'
    })
    expect(parsePresetUserAgent('codex-tui/0.178.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.178.0)')).toEqual({
      mode: 'debian',
      osId: 'debian',
      versionId: 'debian-13-x86_64',
      shellToken: 'xterm-256color'
    })
    expect(parsePresetUserAgent('codex_cli_rs/0.173.0 (Arch Linux rolling; x86_64) kitty')).toEqual({
      mode: 'arch',
      osId: 'arch',
      versionId: 'arch-rolling-x86_64',
      shellToken: 'kitty'
    })
  })

  it('preserves a shared terminal across OS switches and falls back when OS-exclusive', () => {
    const shared = buildUserAgentForOS('fedora', 'vscode/1.105.1', 'codex_exec')
    expect(shared).toBe('codex_exec/0.178.0 (Fedora 41.0.0; x86_64) vscode/1.105.1 (codex_exec; 0.178.0)')

    const fallback = buildUserAgentForOS('debian', 'WindowsTerminal')
    expect(fallback).toBe('codex-tui/0.178.0 (Debian 12.0.0; x86_64) xterm-256color (codex-tui; 0.178.0)')
  })

  it('supports custom originators containing spaces or slashes when parsing presets', () => {
    const customOrig = formatPresetUserAgent('arch', 'arch-rolling-x86_64', 'kitty', 'my team/cli')
    expect(parsePresetUserAgent(customOrig)).toEqual({
      mode: 'arch',
      osId: 'arch',
      versionId: 'arch-rolling-x86_64',
      shellToken: 'kitty'
    })
  })

  // The same rule as the plugin's (Go: codex.isLinuxUserAgent, freeze_test.go).
  it('accepts only User-Agents whose system is Linux or a Linux distribution', () => {
    for (const ua of [
      'codex-tui/0.178.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.178.0)',
      'codex-tui/0.178.0 (Ubuntu 24.4.0; aarch64) tmux-256color (codex-tui; 0.178.0)',
      'codex_cli_rs/0.173.0 (Arch Linux rolling; x86_64) kitty',
      'codex-tui/0.178.0 (Fedora 41.0.0; x86_64) gnome-terminal (codex-tui; 0.178.0)',
      'my-agent/1 (Linux 6.12.0; x86_64) xterm',
      'my-agent/1 (Rocky Linux 9.5.0; x86_64)',
      'my-agent/1 (NixOS 24.11; aarch64) alacritty'
    ]) {
      expect(isLinuxUserAgent(ua), ua).toBe(true)
    }
    for (const ua of [
      'codex-tui/0.178.0 (Mac OS 15.5.0; arm64) Apple_Terminal/455 (codex-tui; 0.178.0)',
      'codex_cli_rs/0.178.0 (Windows 10.0.26100; x86_64) WindowsTerminal',
      'codex_cli_rs/0.178.0 (FreeBSD 14.2; x86_64) xterm',
      'Mozilla/5.0 (X11; Linux x86_64)',
      'my-custom-agent/2.0',
      'codex-tui/0.178.0',
      ''
    ]) {
      expect(isLinuxUserAgent(ua), ua).toBe(false)
    }
  })

  it('prints OS versions as os_info 3.14.0 does', () => {
    for (const [raw, want] of [
      ['13', '13.0.0'],
      ['24.04', '24.4.0'],
      ['15.4.1', '15.4.1'],
      ['10.0.26100', '10.0.26100'],
      ['1.2.3.4', '1.2.3.4'],
      ['Unknown', 'Unknown'],
      ['', 'Unknown'],
      ['+7', '7.0.0']
    ] as const) {
      expect(osInfoVersion(raw)).toBe(want)
    }
  })

  it('picks a valid built-in preset different from the current User-Agent', () => {
    const first = pickRandomPresetUserAgent('', undefined, () => 0)
    const second = pickRandomPresetUserAgent(first, undefined, () => 0)
    expect(second).not.toBe(first)
    expect(parsePresetUserAgent(first).osId).toBeDefined()
    expect(parsePresetUserAgent(second).osId).toBeDefined()
  })
})

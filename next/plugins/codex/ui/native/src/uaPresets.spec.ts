import { describe, expect, it } from 'vitest'
import { localizedText } from '@sub2api/ui'
import { HEADER_VALUE } from './settings'
import {
  CLI_ORIGINATOR,
  CODEX_CLI_VERSION,
  CODEX_DESKTOP_SUFFIX_VERSION,
  DEFAULT_CLIENT_PRESET_ID,
  DEFAULT_DESKTOP_TERMINAL,
  DESKTOP_ORIGINATOR,
  findClientPreset,
  LINUX_DISTRO_PREFIXES,
  normalizeOsInfoVersion,
  osInfoVersion,
  UA_CLIENT_PRESETS
} from './presets/catalog'
import {
  extractOSFamily,
  isFirstPartyOriginator,
  parsePresetUserAgent,
  sanitizeShellToken,
  upgradeFirstPartyUserAgent
} from './presets/parser'
import {
  defaultPresetIdentity,
  formatPresetIdentity,
  pickRandomPresetIdentity,
  switchClientPreset
} from './presets/selector'

describe('uaPresets', () => {
  it('generates exact official User-Agent and Originator defaults for all 5 official presets with linux-cli first', () => {
    expect(DEFAULT_CLIENT_PRESET_ID).toBe('linux-cli')
    expect(UA_CLIENT_PRESETS.map((p) => p.id)).toEqual([
      'linux-cli',
      'macos-desktop',
      'macos-cli',
      'windows-desktop',
      'windows-cli'
    ])
    expect(findClientPreset('linux-desktop')).toBeUndefined()

    expect(defaultPresetIdentity()).toEqual({
      originator: 'codex-tui',
      userAgent: 'codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
    })
    expect(defaultPresetIdentity('linux-cli')).toEqual({
      originator: 'codex-tui',
      userAgent: 'codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
    })
    expect(defaultPresetIdentity('macos-desktop')).toEqual({
      originator: 'Codex Desktop',
      userAgent: 'Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)'
    })
    expect(defaultPresetIdentity('macos-cli')).toEqual({
      originator: 'codex-tui',
      userAgent: 'codex-tui/0.179.0 (Mac OS 15.7.1; arm64) Apple_Terminal/455 (codex-tui; 0.179.0)'
    })
    expect(defaultPresetIdentity('windows-desktop')).toEqual({
      originator: 'Codex Desktop',
      userAgent: 'Codex Desktop/0.179.0 (Windows 10.0.26100; x86_64) unknown (Codex Desktop; 26.1215.22330)'
    })
    expect(defaultPresetIdentity('windows-cli')).toEqual({
      originator: 'codex-tui',
      userAgent: 'codex-tui/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.179.0)'
    })
  })

  it('round-trips every built-in preset, OS version/arch, and terminal identifier cleanly', () => {
    for (const preset of UA_CLIENT_PRESETS) {
      expect(preset.versions.length).toBeGreaterThan(0)
      expect(preset.shells.length).toBeGreaterThan(0)
      expect(localizedText(preset.shells[0]!.label, 'zh')).toContain('默认')
      expect(localizedText(preset.shells[0]!.label, 'en')).toContain('Default')

      if (preset.kind === 'desktop') {
        expect(preset.originator).toBe(DESKTOP_ORIGINATOR)
        expect(preset.suffixVersion).toBe(CODEX_DESKTOP_SUFFIX_VERSION)
        expect(preset.shells[0]!.token).toBe(DEFAULT_DESKTOP_TERMINAL)
      } else {
        expect(preset.originator).toBe(CLI_ORIGINATOR)
        expect(preset.suffixVersion).toBe(CODEX_CLI_VERSION)
        expect(preset.shells[0]!.token).not.toBe(DEFAULT_DESKTOP_TERMINAL)
      }

      for (const ver of preset.versions) {
        for (const shell of preset.shells) {
          const identity = formatPresetIdentity(preset.id, ver.id, shell.token)
          expect(HEADER_VALUE.test(identity.userAgent)).toBe(true)
          expect(HEADER_VALUE.test(identity.originator)).toBe(true)
          expect(identity.originator).toBe(preset.originator)
          expect(identity.userAgent).toBe(
            `${preset.originator}/${CODEX_CLI_VERSION} (${ver.osType} ${osInfoVersion(ver.version)}; ${ver.arch}) ${shell.token} (${preset.originator}; ${preset.suffixVersion})`
          )
          expect(parsePresetUserAgent(identity.userAgent, identity.originator)).toEqual({
            mode: 'preset',
            presetId: preset.id,
            versionId: ver.id,
            shellToken: shell.token
          })
        }
      }
    }

    // Empty custom terminal falls back to the preset's default (`unknown` on Desktop, OS default on CLI).
    expect(formatPresetIdentity('macos-desktop', 'macos-15.7.1-arm64', '   ').userAgent).toBe(
      'Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)'
    )
    expect(formatPresetIdentity('windows-cli', 'win-10.0.26100-x86_64', '').userAgent).toBe(
      'codex-tui/0.179.0 (Windows 10.0.26100; x86_64) WindowsTerminal (codex-tui; 0.179.0)'
    )

    const winTokens = findClientPreset('windows-cli')!.shells.map((s) => s.token)
    expect(winTokens).toEqual(expect.arrayContaining(['WindowsTerminal', 'powershell', 'pwsh', 'cmd']))
  })

  it('reverse-parses historical Desktop (alpha / 26.*) and CLI (codex-tui / codex_cli_rs 0.172..0.179) values and preserves unmatched custom UAs', () => {
    expect(parsePresetUserAgent('')).toEqual({ mode: 'empty' })
    expect(parsePresetUserAgent('   ', '')).toEqual({ mode: 'empty' })
    expect(parsePresetUserAgent('', 'custom-only-originator')).toEqual({ mode: 'legacy' })
    expect(parsePresetUserAgent('my-custom-agent/2.0')).toEqual({ mode: 'legacy' })
    expect(parsePresetUserAgent('codex_cli_rs/0.179.0 (FreeBSD 14.2; x86_64) xterm')).toEqual({ mode: 'legacy' })

    // Discontinued Linux Desktop User-Agent strings from previously saved accounts fall back safely to read-only legacy mode.
    expect(
      parsePresetUserAgent(
        'Codex Desktop/0.179.0 (Ubuntu 24.4.0; x86_64) unknown (Codex Desktop; 26.1215.22330)',
        'Codex Desktop'
      )
    ).toEqual({ mode: 'legacy' })
    expect(
      parsePresetUserAgent('Codex Desktop/0.179.0 (Ubuntu 24.4.0; x86_64) unknown (Codex Desktop; 26.1215.22330)')
    ).toEqual({ mode: 'legacy' })

    // Mismatched custom originator is preserved as legacy custom rather than silently overwritten.
    expect(
      parsePresetUserAgent(
        'Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)',
        'my-custom-orig'
      )
    ).toEqual({ mode: 'legacy' })

    // Codex Desktop with alpha kernel and older 26.* desktop build suffix
    expect(
      parsePresetUserAgent(
        'Codex Desktop/0.179.0-alpha.5 (Mac OS 26.2.0; arm64) unknown (Codex Desktop; 26.1102.10400)',
        'Codex Desktop'
      )
    ).toEqual({
      mode: 'preset',
      presetId: 'macos-desktop',
      versionId: 'macos-26.2-arm64',
      shellToken: 'unknown',
      legacyVersion: '0.179.0-alpha.5'
    })

    expect(
      parsePresetUserAgent(
        'Codex Desktop/0.179.0 (Windows 10.0.26200; x86_64) unknown (Codex Desktop; 26.1201.10000)'
      )
    ).toEqual({
      mode: 'preset',
      presetId: 'windows-desktop',
      versionId: 'win-10.0.26200-x86_64',
      shellToken: 'unknown',
      legacyVersion: '26.1201.10000'
    })

    // Historical codex_cli_rs without suffix
    expect(parsePresetUserAgent('codex_cli_rs/0.172.0 (Mac OS 15.5; arm64) Apple_Terminal/455')).toEqual({
      mode: 'preset',
      presetId: 'macos-cli',
      versionId: 'macos-15.5-arm64',
      shellToken: 'Apple_Terminal/455',
      legacyVersion: '0.172.0'
    })
    expect(parsePresetUserAgent('codex_cli_rs/0.174.0 (Windows 10.0.26100; x86_64) Tabby/1.0.215')).toEqual({
      mode: 'preset',
      presetId: 'windows-cli',
      versionId: 'win-10.0.26100-x86_64',
      shellToken: 'Tabby/1.0.215',
      customShell: true,
      legacyVersion: '0.174.0'
    })
    expect(parsePresetUserAgent('codex_cli_rs/0.173.0 (Arch Linux rolling; x86_64) kitty')).toEqual({
      mode: 'preset',
      presetId: 'linux-cli',
      versionId: 'arch-rolling-x86_64',
      shellToken: 'kitty',
      legacyVersion: '0.173.0'
    })

    // Historical and current codex-tui across Linux distros
    for (const ver of ['0.174.0', '0.175.0', '0.177.3']) {
      expect(
        parsePresetUserAgent(`codex-tui/${ver} (Debian 13.0.0; x86_64) xterm-256color (codex-tui; ${ver})`)
      ).toEqual({
        mode: 'preset',
        presetId: 'linux-cli',
        versionId: 'debian-13-x86_64',
        shellToken: 'xterm-256color',
        legacyVersion: ver
      })
    }
    expect(
      parsePresetUserAgent('codex-tui/0.179.0 (Debian 13.0.0; x86_64) xterm-256color (codex-tui; 0.179.0)')
    ).toEqual({
      mode: 'preset',
      presetId: 'linux-cli',
      versionId: 'debian-13-x86_64',
      shellToken: 'xterm-256color'
    })
  })

  it('preserves OS version within the same OS family and resets terminal when switching Desktop <-> CLI', () => {
    const macTahoeDesktop = formatPresetIdentity('macos-desktop', 'macos-26.2-arm64', 'unknown')
    const parsedDesktop = parsePresetUserAgent(macTahoeDesktop.userAgent, macTahoeDesktop.originator)

    // Switching MacOS Desktop -> MacOS CLI keeps macOS Tahoe 26.2 and selects CLI's default Apple_Terminal/455
    const toCli = switchClientPreset('macos-cli', parsedDesktop)
    expect(toCli).toEqual({
      originator: 'codex-tui',
      userAgent: 'codex-tui/0.179.0 (Mac OS 26.2.0; arm64) Apple_Terminal/455 (codex-tui; 0.179.0)'
    })

    // Switching back MacOS CLI -> MacOS Desktop keeps macOS Tahoe 26.2 and selects Desktop's default unknown
    const backToDesktop = switchClientPreset('macos-desktop', parsePresetUserAgent(toCli.userAgent, toCli.originator))
    expect(backToDesktop).toEqual(macTahoeDesktop)

    // Switching CLI -> CLI preserves a shared non-default terminal (vscode/1.105.1)
    const macVscode = formatPresetIdentity('macos-cli', 'macos-15.7.1-arm64', 'vscode/1.105.1')
    const winVscode = switchClientPreset('windows-cli', parsePresetUserAgent(macVscode.userAgent, macVscode.originator))
    expect(winVscode).toEqual({
      originator: 'codex-tui',
      userAgent: 'codex-tui/0.179.0 (Windows 10.0.26100; x86_64) vscode/1.105.1 (codex-tui; 0.179.0)'
    })
  })

  it('prints OS versions as os_info 3.14.0 does', () => {
    for (const [raw, want] of [
      ['13', '13.0.0'],
      ['24.04', '24.4.0'],
      ['15.7.1', '15.7.1'],
      ['15.4.1', '15.4.1'],
      ['10.0.26100', '10.0.26100'],
      ['1.2.3.4', '1.2.3.4'],
      ['Unknown', 'Unknown'],
      ['', 'Unknown'],
      ['   ', 'Unknown'],
      ['\t\n', 'Unknown'],
      ['+7', '7.0.0']
    ] as const) {
      expect(osInfoVersion(raw)).toBe(want)
      expect(normalizeOsInfoVersion(raw)).toBe(want)
    }
  })

  it('classifies OS families including mac_os and all 47 Linux distro prefixes, and upgrades unpinned first-party UAs to 0.179.0', () => {
    expect(LINUX_DISTRO_PREFIXES.length).toBeGreaterThanOrEqual(47)
    expect(extractOSFamily('Codex Desktop/0.179.0 (mac_os 15.7.1; arm64) unknown')).toBe('macos')
    expect(extractOSFamily('Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown')).toBe('macos')
    expect(extractOSFamily('codex-tui/0.179.0 (Darwin 24.1.0; arm64) zsh')).toBe('macos')
    expect(extractOSFamily('codex-tui/0.179.0 (Windows 10.0.26100; x86_64) pwsh')).toBe('windows')
    for (const prefix of LINUX_DISTRO_PREFIXES) {
      expect(extractOSFamily(`codex-tui/0.179.0 (${prefix} 1.0.0; x86_64) xterm-256color`)).toBe('linux')
      expect(extractOSFamily(`codex-tui/0.179.0 (${prefix.replace(/ /g, '_')} 1.0.0; x86_64) xterm-256color`)).toBe('linux')
    }
    expect(extractOSFamily('codex-tui/0.179.0 (FreeBSD 14.2; x86_64) xterm')).toBe('')

    const legacyDesktop = 'Codex Desktop/0.179.0-alpha.3 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1100.1)'
    expect(upgradeFirstPartyUserAgent(legacyDesktop, false)).toBe(
      'Codex Desktop/0.179.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1100.1)'
    )
    expect(upgradeFirstPartyUserAgent(legacyDesktop, true)).toBe(legacyDesktop)

    const legacyTui = 'codex-tui/0.177.3 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.177.3)'
    expect(upgradeFirstPartyUserAgent(legacyTui, false)).toBe(
      'codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.179.0)'
    )
    expect(upgradeFirstPartyUserAgent(legacyTui, true)).toBe(legacyTui)

    for (const orig of [
      'codex-tui',
      'Codex Desktop',
      'Codex CLI',
      'codex_cli_rs',
      'codex_vscode',
      'codex_exec',
      'codex_atlas',
      'codex_chatgpt_desktop'
    ]) {
      expect(isFirstPartyOriginator(orig)).toBe(true)
      expect(
        upgradeFirstPartyUserAgent(`${orig}/0.177.0 (Ubuntu 24.4.0; x86_64) dumb (${orig}; 0.177.0)`, false)
      ).toBe(`${orig}/0.179.0 (Ubuntu 24.4.0; x86_64) dumb (${orig}; 0.179.0)`)
    }
    expect(isFirstPartyOriginator('my-custom-agent')).toBe(false)
    expect(isFirstPartyOriginator('')).toBe(false)
  })

  it('picks weighted random presets (macOS 60%, Windows 30%, Linux 10%) different from the current User-Agent', () => {
    const first = pickRandomPresetIdentity('', () => 0)
    const second = pickRandomPresetIdentity(first.userAgent, () => 0)
    expect(second.userAgent).not.toBe(first.userAgent)
    expect(parsePresetUserAgent(first.userAgent, first.originator).mode).toBe('preset')
    expect(parsePresetUserAgent(second.userAgent, second.originator).mode).toBe('preset')

    // Sampling uniformly across [0, 1) hits all 5 presets with 60% macOS / 30% Windows / 10% Linux
    const seenPresets = new Set<string>()
    const famCounts: Record<string, number> = { macos: 0, windows: 0, linux: 0 }
    for (let i = 0; i < 100; i++) {
      const sample = pickRandomPresetIdentity('', () => (i + 0.5) / 100)
      const p = parsePresetUserAgent(sample.userAgent, sample.originator)
      expect(p.mode).toBe('preset')
      seenPresets.add(p.presetId!)
      famCounts[extractOSFamily(sample.userAgent)] = (famCounts[extractOSFamily(sample.userAgent)] ?? 0) + 1
    }
    expect(seenPresets).toEqual(
      new Set(['linux-cli', 'macos-desktop', 'macos-cli', 'windows-desktop', 'windows-cli'])
    )
    expect(famCounts).toEqual({ macos: 60, windows: 30, linux: 10 })
  })

  it('sanitizes custom terminal tokens containing spaces or parentheses so User-Agent stays parseable', () => {
    expect(sanitizeShellToken('  My Term (Beta)/1.2  ')).toBe('My_Term__Beta_/1.2')
    const ident = formatPresetIdentity('macos-cli', 'macos-15.7.1-arm64', 'My Term (Beta)/1.2')
    expect(ident.userAgent).toBe(
      'codex-tui/0.179.0 (Mac OS 15.7.1; arm64) My_Term__Beta_/1.2 (codex-tui; 0.179.0)'
    )
    expect(parsePresetUserAgent(ident.userAgent, ident.originator)).toEqual({
      mode: 'preset',
      presetId: 'macos-cli',
      versionId: 'macos-15.7.1-arm64',
      shellToken: 'My_Term__Beta_/1.2',
      customShell: true
    })
  })
})

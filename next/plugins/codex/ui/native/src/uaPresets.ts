// Built-in official Codex CLI (`codex-rs` 0.172.0) User-Agent presets:
// `{originator}/0.172.0 ({os_type} {os_version}; {arch}) {terminal_token}`
//
// Every OS type, version string, architecture token, and terminal/shell token
// matches `codex-rs/login/src/auth/default_client.rs` (`os_info::get()`) and
// `codex-rs/terminal-detection/src/lib.rs` (`user_agent()`), paired only with
// combinations that occur on real machines of that operating system.
import type { LocalizedText } from '@sub2api/host'

export const CODEX_CLI_VERSION = '0.172.0'
export const DEFAULT_ORIGINATOR = 'codex_cli_rs'

export type PresetOSId = 'macos' | 'windows' | 'ubuntu' | 'debian' | 'arch' | 'fedora'
export type UserAgentMode = 'default' | PresetOSId | 'custom'

export interface OSVersionPreset {
  id: string
  version: string
  arch: string
  label: LocalizedText
}

export interface ShellPreset {
  token: string
  label: LocalizedText
}

export interface OSPresetGroup {
  id: PresetOSId
  osType: string
  label: LocalizedText
  versions: readonly OSVersionPreset[]
  shells: readonly ShellPreset[]
}

const SHELL_XTERM: ShellPreset = {
  token: 'xterm-256color',
  label: { zh: 'SSH / 标准终端 · bash / zsh (xterm-256color)', en: 'SSH / xterm · bash / zsh (xterm-256color)' }
}
const SHELL_TMUX: ShellPreset = {
  token: 'tmux-256color',
  label: { zh: 'tmux · bash / zsh (tmux-256color)', en: 'tmux · bash / zsh (tmux-256color)' }
}
const SHELL_VSCODE: ShellPreset = {
  token: 'vscode/1.105.1',
  label: { zh: 'VS Code / Cursor · bash / zsh (vscode/1.105.1)', en: 'VS Code / Cursor · bash / zsh (vscode/1.105.1)' }
}
const SHELL_GNOME: ShellPreset = {
  token: 'gnome-terminal',
  label: { zh: 'GNOME 终端 · bash (gnome-terminal)', en: 'GNOME Terminal · bash (gnome-terminal)' }
}
const SHELL_KONSOLE: ShellPreset = {
  token: 'Konsole/241203',
  label: { zh: 'KDE Konsole · bash / zsh (Konsole/241203)', en: 'KDE Konsole · bash / zsh (Konsole/241203)' }
}
const SHELL_GHOSTTY: ShellPreset = {
  token: 'ghostty/1.1.3',
  label: { zh: 'Ghostty · zsh / bash (ghostty/1.1.3)', en: 'Ghostty · zsh / bash (ghostty/1.1.3)' }
}
const SHELL_KITTY: ShellPreset = {
  token: 'kitty',
  label: { zh: 'kitty · zsh / fish (kitty)', en: 'kitty · zsh / fish (kitty)' }
}
const SHELL_ALACRITTY: ShellPreset = {
  token: 'Alacritty',
  label: { zh: 'Alacritty · zsh / bash (Alacritty)', en: 'Alacritty · zsh / bash (Alacritty)' }
}
const SHELL_WEZTERM: ShellPreset = {
  token: 'WezTerm/20240203-110809-5046fc22',
  label: { zh: 'WezTerm · zsh / bash (WezTerm)', en: 'WezTerm · zsh / bash (WezTerm)' }
}

const LINUX_COMMON_SHELLS: readonly ShellPreset[] = [
  SHELL_XTERM,
  SHELL_TMUX,
  SHELL_VSCODE,
  SHELL_GNOME,
  SHELL_KONSOLE,
  SHELL_GHOSTTY,
  SHELL_KITTY,
  SHELL_ALACRITTY,
  SHELL_WEZTERM
]

export const UA_OS_PRESETS: readonly OSPresetGroup[] = [
  {
    id: 'macos',
    osType: 'Mac OS',
    label: { zh: 'macOS', en: 'macOS' },
    versions: [
      {
        id: 'macos-15.5-arm64',
        version: '15.5',
        arch: 'arm64',
        label: { zh: 'macOS Sequoia 15.5 · Apple Silicon (arm64)', en: 'macOS Sequoia 15.5 · Apple Silicon (arm64)' }
      },
      {
        id: 'macos-15.4.1-arm64',
        version: '15.4.1',
        arch: 'arm64',
        label: { zh: 'macOS Sequoia 15.4.1 · Apple Silicon (arm64)', en: 'macOS Sequoia 15.4.1 · Apple Silicon (arm64)' }
      },
      {
        id: 'macos-15.3.2-arm64',
        version: '15.3.2',
        arch: 'arm64',
        label: { zh: 'macOS Sequoia 15.3.2 · Apple Silicon (arm64)', en: 'macOS Sequoia 15.3.2 · Apple Silicon (arm64)' }
      },
      {
        id: 'macos-26.2-arm64',
        version: '26.2',
        arch: 'arm64',
        label: { zh: 'macOS Tahoe 26.2 · Apple Silicon (arm64)', en: 'macOS Tahoe 26.2 · Apple Silicon (arm64)' }
      },
      {
        id: 'macos-14.7.4-arm64',
        version: '14.7.4',
        arch: 'arm64',
        label: { zh: 'macOS Sonoma 14.7.4 · Apple Silicon (arm64)', en: 'macOS Sonoma 14.7.4 · Apple Silicon (arm64)' }
      },
      {
        id: 'macos-15.5-x86_64',
        version: '15.5',
        arch: 'x86_64',
        label: { zh: 'macOS Sequoia 15.5 · Intel (x86_64)', en: 'macOS Sequoia 15.5 · Intel (x86_64)' }
      },
      {
        id: 'macos-14.7.4-x86_64',
        version: '14.7.4',
        arch: 'x86_64',
        label: { zh: 'macOS Sonoma 14.7.4 · Intel (x86_64)', en: 'macOS Sonoma 14.7.4 · Intel (x86_64)' }
      }
    ],
    shells: [
      {
        token: 'Apple_Terminal/455',
        label: { zh: '系统终端 Terminal.app · zsh (Apple_Terminal/455)', en: 'Terminal.app · zsh (Apple_Terminal/455)' }
      },
      {
        token: 'iTerm.app/3.5.11',
        label: { zh: 'iTerm2 · zsh (iTerm.app/3.5.11)', en: 'iTerm2 · zsh (iTerm.app/3.5.11)' }
      },
      {
        token: 'ghostty/1.1.3',
        label: { zh: 'Ghostty · zsh (ghostty/1.1.3)', en: 'Ghostty · zsh (ghostty/1.1.3)' }
      },
      {
        token: 'vscode/1.105.1',
        label: { zh: 'VS Code / Cursor · zsh (vscode/1.105.1)', en: 'VS Code / Cursor · zsh (vscode/1.105.1)' }
      },
      {
        token: 'WarpTerminal',
        label: { zh: 'Warp · zsh (WarpTerminal)', en: 'Warp · zsh (WarpTerminal)' }
      },
      {
        token: 'WezTerm/20240203-110809-5046fc22',
        label: { zh: 'WezTerm · zsh (WezTerm)', en: 'WezTerm · zsh (WezTerm)' }
      },
      {
        token: 'kitty',
        label: { zh: 'kitty · zsh (kitty)', en: 'kitty · zsh (kitty)' }
      },
      {
        token: 'Alacritty',
        label: { zh: 'Alacritty · zsh (Alacritty)', en: 'Alacritty · zsh (Alacritty)' }
      },
      {
        token: 'tmux-256color',
        label: { zh: 'tmux · zsh / bash (tmux-256color)', en: 'tmux · zsh / bash (tmux-256color)' }
      },
      {
        token: 'xterm-256color',
        label: { zh: 'SSH / 标准终端 · zsh / bash (xterm-256color)', en: 'SSH / xterm · zsh / bash (xterm-256color)' }
      }
    ]
  },
  {
    id: 'windows',
    osType: 'Windows',
    label: { zh: 'Windows', en: 'Windows' },
    versions: [
      {
        id: 'win-10.0.26100-x86_64',
        version: '10.0.26100',
        arch: 'x86_64',
        label: { zh: 'Windows 11 24H2 · x86_64 (10.0.26100)', en: 'Windows 11 24H2 · x86_64 (10.0.26100)' }
      },
      {
        id: 'win-10.0.26200-x86_64',
        version: '10.0.26200',
        arch: 'x86_64',
        label: { zh: 'Windows 11 25H2 · x86_64 (10.0.26200)', en: 'Windows 11 25H2 · x86_64 (10.0.26200)' }
      },
      {
        id: 'win-10.0.22631-x86_64',
        version: '10.0.22631',
        arch: 'x86_64',
        label: { zh: 'Windows 11 23H2 · x86_64 (10.0.22631)', en: 'Windows 11 23H2 · x86_64 (10.0.22631)' }
      },
      {
        id: 'win-10.0.19045-x86_64',
        version: '10.0.19045',
        arch: 'x86_64',
        label: { zh: 'Windows 10 22H2 · x86_64 (10.0.19045)', en: 'Windows 10 22H2 · x86_64 (10.0.19045)' }
      },
      {
        id: 'win-10.0.26100-arm64',
        version: '10.0.26100',
        arch: 'arm64',
        label: { zh: 'Windows 11 24H2 · ARM64 (10.0.26100)', en: 'Windows 11 24H2 · ARM64 (10.0.26100)' }
      }
    ],
    shells: [
      {
        token: 'WindowsTerminal',
        label: { zh: 'Windows Terminal · PowerShell / CMD (WindowsTerminal)', en: 'Windows Terminal · PowerShell / CMD (WindowsTerminal)' }
      },
      {
        token: 'vscode/1.105.1',
        label: { zh: 'VS Code / Cursor · PowerShell (vscode/1.105.1)', en: 'VS Code / Cursor · PowerShell (vscode/1.105.1)' }
      },
      {
        token: 'WezTerm/20240203-110809-5046fc22',
        label: { zh: 'WezTerm · PowerShell (WezTerm)', en: 'WezTerm · PowerShell (WezTerm)' }
      },
      {
        token: 'mintty/3.7.7',
        label: { zh: 'Git Bash / MSYS2 · bash (mintty/3.7.7)', en: 'Git Bash / MSYS2 · bash (mintty/3.7.7)' }
      },
      {
        token: 'xterm-256color',
        label: { zh: 'SSH / WSL · bash (xterm-256color)', en: 'SSH / WSL · bash (xterm-256color)' }
      },
      {
        token: 'unknown',
        label: { zh: '原生 PowerShell / CMD 控制台 (unknown)', en: 'Native PowerShell / CMD console (unknown)' }
      }
    ]
  },
  {
    id: 'ubuntu',
    osType: 'Ubuntu',
    label: { zh: 'Ubuntu', en: 'Ubuntu' },
    versions: [
      {
        id: 'ubuntu-24.04-x86_64',
        version: '24.04',
        arch: 'x86_64',
        label: { zh: 'Ubuntu 24.04 LTS · x86_64', en: 'Ubuntu 24.04 LTS · x86_64' }
      },
      {
        id: 'ubuntu-22.04-x86_64',
        version: '22.04',
        arch: 'x86_64',
        label: { zh: 'Ubuntu 22.04 LTS · x86_64', en: 'Ubuntu 22.04 LTS · x86_64' }
      },
      {
        id: 'ubuntu-24.04-aarch64',
        version: '24.04',
        arch: 'aarch64',
        label: { zh: 'Ubuntu 24.04 LTS · aarch64', en: 'Ubuntu 24.04 LTS · aarch64' }
      },
      {
        id: 'ubuntu-22.04-aarch64',
        version: '22.04',
        arch: 'aarch64',
        label: { zh: 'Ubuntu 22.04 LTS · aarch64', en: 'Ubuntu 22.04 LTS · aarch64' }
      }
    ],
    shells: LINUX_COMMON_SHELLS
  },
  {
    id: 'debian',
    osType: 'Debian',
    label: { zh: 'Debian', en: 'Debian' },
    versions: [
      {
        id: 'debian-12-x86_64',
        version: '12',
        arch: 'x86_64',
        label: { zh: 'Debian 12 Bookworm · x86_64', en: 'Debian 12 Bookworm · x86_64' }
      },
      {
        id: 'debian-13-x86_64',
        version: '13',
        arch: 'x86_64',
        label: { zh: 'Debian 13 Trixie · x86_64', en: 'Debian 13 Trixie · x86_64' }
      },
      {
        id: 'debian-12-aarch64',
        version: '12',
        arch: 'aarch64',
        label: { zh: 'Debian 12 Bookworm · aarch64', en: 'Debian 12 Bookworm · aarch64' }
      }
    ],
    shells: LINUX_COMMON_SHELLS
  },
  {
    id: 'arch',
    osType: 'Arch Linux',
    label: { zh: 'Arch Linux', en: 'Arch Linux' },
    versions: [
      {
        id: 'arch-rolling-x86_64',
        version: 'rolling',
        arch: 'x86_64',
        label: { zh: 'Arch Linux Rolling · x86_64', en: 'Arch Linux Rolling · x86_64' }
      }
    ],
    shells: [
      SHELL_KITTY,
      SHELL_ALACRITTY,
      SHELL_GHOSTTY,
      SHELL_WEZTERM,
      SHELL_KONSOLE,
      SHELL_TMUX,
      SHELL_XTERM,
      SHELL_VSCODE
    ]
  },
  {
    id: 'fedora',
    osType: 'Fedora',
    label: { zh: 'Fedora', en: 'Fedora' },
    versions: [
      {
        id: 'fedora-41-x86_64',
        version: '41',
        arch: 'x86_64',
        label: { zh: 'Fedora 41 · x86_64', en: 'Fedora 41 · x86_64' }
      },
      {
        id: 'fedora-40-x86_64',
        version: '40',
        arch: 'x86_64',
        label: { zh: 'Fedora 40 · x86_64', en: 'Fedora 40 · x86_64' }
      },
      {
        id: 'fedora-41-aarch64',
        version: '41',
        arch: 'aarch64',
        label: { zh: 'Fedora 41 · aarch64', en: 'Fedora 41 · aarch64' }
      }
    ],
    shells: [
      SHELL_GNOME,
      SHELL_KONSOLE,
      SHELL_XTERM,
      SHELL_TMUX,
      SHELL_VSCODE,
      SHELL_GHOSTTY,
      SHELL_KITTY,
      SHELL_ALACRITTY
    ]
  }
]

interface PresetCombination {
  osId: PresetOSId
  versionId: string
  shellToken: string
}

const PRESET_COMBINATIONS: readonly PresetCombination[] = UA_OS_PRESETS.flatMap((group) =>
  group.versions.flatMap((ver) =>
    group.shells.map((shell) => ({
      osId: group.id,
      versionId: ver.id,
      shellToken: shell.token
    }))
  )
)

export interface ParsedPresetSelection {
  mode: UserAgentMode
  osId?: PresetOSId
  versionId?: string
  shellToken?: string
}

export function findOSPreset(osId: string | null | undefined): OSPresetGroup | undefined {
  return UA_OS_PRESETS.find((g) => g.id === osId)
}

function effectiveOriginator(originator: string | undefined): string {
  const trimmed = (originator ?? '').trim()
  return trimmed || DEFAULT_ORIGINATOR
}

/** Formats an official `codex-rs` User-Agent string from a built-in OS, version/arch, and shell/terminal preset. */
export function formatPresetUserAgent(
  osId: PresetOSId,
  versionId: string,
  shellToken: string,
  originator?: string
): string {
  const group = findOSPreset(osId) ?? UA_OS_PRESETS[0]
  const ver = group.versions.find((v) => v.id === versionId) ?? group.versions[0]
  const shell = group.shells.find((s) => s.token === shellToken) ?? group.shells[0]
  const orig = effectiveOriginator(originator)
  return `${orig}/${CODEX_CLI_VERSION} (${group.osType} ${ver.version}; ${ver.arch}) ${shell.token}`
}

const PRESET_UA_RE = /^(.+)\/([^\s(/]+)\s+\(([^;()]+);\s*([^;()]+)\)\s+(\S+)$/

/** Parses a stored `user_agent` back into a built-in `(osId, versionId, shellToken)` selection when it matches. */
export function parsePresetUserAgent(rawUA: string | null | undefined): ParsedPresetSelection {
  const trimmed = (rawUA ?? '').trim()
  if (!trimmed) return { mode: 'default' }
  const m = PRESET_UA_RE.exec(trimmed)
  if (!m) return { mode: 'custom' }
  const [, , verStr, osAndVer, archRaw, termRaw] = m
  if (verStr !== CODEX_CLI_VERSION) return { mode: 'custom' }
  const arch = archRaw.trim()
  const term = termRaw.trim()
  const sys = osAndVer.trim()

  for (const group of UA_OS_PRESETS) {
    const prefix = `${group.osType} `
    if (!sys.startsWith(prefix)) continue
    const osVersion = sys.slice(prefix.length).trim()
    const matchedVer = group.versions.find((v) => v.version === osVersion && v.arch === arch)
    const matchedShell = group.shells.find((s) => s.token === term)
    if (matchedVer && matchedShell) {
      return {
        mode: group.id,
        osId: group.id,
        versionId: matchedVer.id,
        shellToken: matchedShell.token
      }
    }
  }
  return { mode: 'custom' }
}

/** Updates the originator prefix of `currentUA` in lockstep when `currentUA` matches a built-in preset. */
export function syncPresetOriginator(currentUA: string, nextOriginator: string): string | undefined {
  const parsed = parsePresetUserAgent(currentUA)
  if (parsed.osId && parsed.versionId && parsed.shellToken) {
    return formatPresetUserAgent(parsed.osId, parsed.versionId, parsed.shellToken, nextOriginator)
  }
  return undefined
}

/** Switches to `nextOsId`, preserving `currentShellToken` only if valid on the target OS. */
export function buildUserAgentForOS(
  nextOsId: PresetOSId,
  currentShellToken?: string,
  originator?: string
): string {
  const group = findOSPreset(nextOsId) ?? UA_OS_PRESETS[0]
  const ver = group.versions[0]
  const shell = group.shells.find((s) => s.token === currentShellToken) ?? group.shells[0]
  return formatPresetUserAgent(group.id, ver.id, shell.token, originator)
}

/** Picks a realistic built-in `(OS, version/arch, shell/terminal)` User-Agent different from `currentUA`. */
export function pickRandomPresetUserAgent(
  currentUA: string,
  originator?: string,
  rand: () => number = Math.random
): string {
  const trimmedCurrent = currentUA.trim()
  const candidates: string[] = []
  for (const c of PRESET_COMBINATIONS) {
    const ua = formatPresetUserAgent(c.osId, c.versionId, c.shellToken, originator)
    if (ua !== trimmedCurrent) candidates.push(ua)
  }
  if (!candidates.length) {
    return formatPresetUserAgent('macos', UA_OS_PRESETS[0].versions[0].id, UA_OS_PRESETS[0].shells[0].token, originator)
  }
  const idx = Math.min(candidates.length - 1, Math.max(0, Math.floor(rand() * candidates.length)))
  return candidates[idx]
}

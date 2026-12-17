// Built-in official Codex CLI (`codex-rs` 0.178.0) User-Agent presets, as the
// interactive TUI sends them:
// `{originator}/0.178.0 ({os_type} {os_version}; {arch}) {terminal_token} ({originator}; 0.178.0)`
// (the app server's client suffix: the TUI initializes it as client
// `codex-tui`, tui/src/app_server_connection.rs).
//
// Every OS type, version string, architecture token, and built-in terminal/shell
// token matches `codex-rs/login/src/auth/default_client.rs` (`os_info::get()`,
// os_info 3.14.0: versions of at most three numeric parts print as
// `major.minor.patch`, see osInfoVersion) and
// `codex-rs/terminal-detection/src/lib.rs` (`user_agent()`). Each OS group's
// first shell entry (`shells[0]`) is that OS's built-in default terminal/shell,
// and operators can also enter any custom terminal/shell token while keeping
// the selected OS and version.
import type { LocalizedText } from '@sub2api/host'

export const CODEX_CLI_VERSION = '0.178.0'
const LEGACY_PRESET_VERSIONS = new Set(['0.172.0', '0.173.0', '0.174.0', '0.175.0', '0.177.3'])
export const DEFAULT_ORIGINATOR = 'codex-tui'
export const CUSTOM_SHELL_VALUE = '__custom__'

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
  shellPlaceholder: string
  versions: readonly OSVersionPreset[]
  shells: readonly ShellPreset[]
}

const SHELL_XTERM_DEFAULT: ShellPreset = {
  token: 'xterm-256color',
  label: {
    zh: '默认 · SSH / 标准终端 (xterm-256color)',
    en: 'Default · SSH / xterm (xterm-256color)'
  }
}
const SHELL_XTERM: ShellPreset = {
  token: 'xterm-256color',
  label: { zh: 'SSH / 标准终端 (xterm-256color)', en: 'SSH / xterm (xterm-256color)' }
}
const SHELL_BASH: ShellPreset = {
  token: 'bash',
  label: { zh: 'Bash (bash)', en: 'Bash (bash)' }
}
const SHELL_ZSH: ShellPreset = {
  token: 'zsh',
  label: { zh: 'Zsh (zsh)', en: 'Zsh (zsh)' }
}
const SHELL_FISH: ShellPreset = {
  token: 'fish',
  label: { zh: 'Fish (fish)', en: 'Fish (fish)' }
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
  SHELL_XTERM_DEFAULT,
  SHELL_BASH,
  SHELL_ZSH,
  SHELL_FISH,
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
    shellPlaceholder: 'Apple_Terminal/455 / zsh / bash / iTerm.app',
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
        label: {
          zh: '默认 · 系统终端 Terminal.app (Apple_Terminal/455)',
          en: 'Default · Terminal.app (Apple_Terminal/455)'
        }
      },
      {
        token: 'iTerm.app/3.5.11',
        label: { zh: 'iTerm2 · zsh (iTerm.app/3.5.11)', en: 'iTerm2 · zsh (iTerm.app/3.5.11)' }
      },
      SHELL_ZSH,
      SHELL_BASH,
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
      SHELL_XTERM
    ]
  },
  {
    id: 'windows',
    osType: 'Windows',
    label: { zh: 'Windows', en: 'Windows' },
    shellPlaceholder: 'powershell / pwsh / cmd / WindowsTerminal',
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
        label: {
          zh: '默认 · Windows Terminal (WindowsTerminal)',
          en: 'Default · Windows Terminal (WindowsTerminal)'
        }
      },
      {
        token: 'powershell',
        label: { zh: 'Windows PowerShell (powershell)', en: 'Windows PowerShell (powershell)' }
      },
      {
        token: 'pwsh',
        label: { zh: 'PowerShell 7 (pwsh)', en: 'PowerShell 7 (pwsh)' }
      },
      {
        token: 'cmd',
        label: { zh: '命令提示符 CMD (cmd)', en: 'Command Prompt CMD (cmd)' }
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
      }
    ]
  },
  {
    id: 'ubuntu',
    osType: 'Ubuntu',
    label: { zh: 'Ubuntu', en: 'Ubuntu' },
    shellPlaceholder: 'xterm-256color / bash / zsh / fish',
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
    shellPlaceholder: 'xterm-256color / bash / zsh / fish',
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
    shellPlaceholder: 'kitty / zsh / bash / fish / xterm-256color',
    versions: [
      {
        // os-release has no VERSION_ID on Arch: os_info reports Unknown.
        id: 'arch-rolling-x86_64',
        version: 'Unknown',
        arch: 'x86_64',
        label: { zh: 'Arch Linux Rolling · x86_64', en: 'Arch Linux Rolling · x86_64' }
      }
    ],
    shells: [
      {
        token: 'kitty',
        label: { zh: '默认 · kitty · zsh / fish (kitty)', en: 'Default · kitty · zsh / fish (kitty)' }
      },
      SHELL_ZSH,
      SHELL_BASH,
      SHELL_FISH,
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
    shellPlaceholder: 'gnome-terminal / bash / zsh / fish / xterm-256color',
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
      {
        token: 'gnome-terminal',
        label: { zh: '默认 · GNOME 终端 · bash (gnome-terminal)', en: 'Default · GNOME Terminal · bash (gnome-terminal)' }
      },
      SHELL_BASH,
      SHELL_ZSH,
      SHELL_FISH,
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
  customShell?: boolean
}

export function findOSPreset(osId: string | null | undefined): OSPresetGroup | undefined {
  return UA_OS_PRESETS.find((g) => g.id === osId)
}

/**
 * os_info 3.14.0's `Version::from_string` then Display: a string of at most
 * three dot-separated numbers prints as `major.minor.patch` (`13` → `13.0.0`,
 * `24.04` → `24.4.0`), anything else as it is, and an empty one as `Unknown`.
 */
export function osInfoVersion(raw: string): string {
  const s = raw.trim()
  if (!raw) return 'Unknown'
  const parts = s.split('.')
  if (parts.length > 0 && parts[parts.length - 1] === '') parts.pop()
  if (parts.length === 0 || parts.length > 3) return raw
  const nums: string[] = []
  for (const p of parts) {
    const d = p.startsWith('+') ? p.slice(1) : p
    if (!/^[0-9]+$/.test(d)) return raw
    nums.push(BigInt(d).toString())
  }
  while (nums.length < 3) nums.push('0')
  return nums.join('.')
}

function effectiveOriginator(originator: string | undefined): string {
  const trimmed = (originator ?? '').trim()
  return trimmed || DEFAULT_ORIGINATOR
}

/**
 * Formats an official `codex-rs` User-Agent string from a built-in OS, version/arch,
 * and either a built-in or custom terminal/shell token. When `shellToken` is empty,
 * falls back to the OS's default shell unless `allowEmptyShell` is true.
 */
export function formatPresetUserAgent(
  osId: PresetOSId,
  versionId: string,
  shellToken: string,
  originator?: string,
  allowEmptyShell = false
): string {
  const group = findOSPreset(osId) ?? UA_OS_PRESETS[0]
  const ver = group.versions.find((v) => v.id === versionId) ?? group.versions[0]
  const orig = effectiveOriginator(originator)
  const trimmedShell = shellToken.trim()
  const base = `${orig}/${CODEX_CLI_VERSION} (${group.osType} ${osInfoVersion(ver.version)}; ${ver.arch})`
  const suffix = ` (${orig}; ${CODEX_CLI_VERSION})`
  if (trimmedShell) return `${base} ${trimmedShell}${suffix}`
  if (allowEmptyShell) return base
  return `${base} ${group.shells[0].token}${suffix}`
}

const PRESET_UA_RE = /^(.+)\/([^\s(/]+)\s+\(([^;()]+);\s*([^;()]+)\)(?:\s+(.+))?$/
// The app server's client suffix ` ({client}; {version})` at the end.
const CLIENT_SUFFIX_RE = /\s+\(([^()]*);\s*(\d+\.\d+\.\d+[^()]*)\)$/

/**
 * Parses a stored `user_agent` back into a built-in `(osId, versionId, shellToken)`
 * selection when its OS and version/arch match a built-in preset. Any terminal/shell
 * token outside `group.shells` keeps the OS & version selected with `customShell: true`.
 */
export function parsePresetUserAgent(rawUA: string | null | undefined): ParsedPresetSelection {
  const trimmed = (rawUA ?? '').trim()
  if (!trimmed) return { mode: 'default' }
  const suffix = CLIENT_SUFFIX_RE.exec(trimmed)
  const m = PRESET_UA_RE.exec(suffix ? trimmed.slice(0, suffix.index) : trimmed)
  if (!m) return { mode: 'custom' }
  const [, , verStr, osAndVer, archRaw, termRaw] = m
  if (verStr !== CODEX_CLI_VERSION && !LEGACY_PRESET_VERSIONS.has(verStr)) return { mode: 'custom' }
  const arch = archRaw.trim()
  const term = (termRaw ?? '').trim()
  const sys = osAndVer.trim()

  for (const group of UA_OS_PRESETS) {
    const prefix = `${group.osType} `
    if (!sys.startsWith(prefix)) continue
    const osVersion = sys.slice(prefix.length).trim()
    // Both the os_info form and the raw one older presets stored (`13`,
    // `rolling` for Arch) select the preset.
    const matchedVer = group.versions.find(
      (v) =>
        v.arch === arch &&
        (v.version === osVersion || osInfoVersion(v.version) === osVersion || (group.id === 'arch' && osVersion === 'rolling'))
    )
    if (!matchedVer) continue
    const matchedShell = group.shells.find((s) => s.token === term)
    if (matchedShell) {
      return {
        mode: group.id,
        osId: group.id,
        versionId: matchedVer.id,
        shellToken: matchedShell.token
      }
    }
    return {
      mode: group.id,
      osId: group.id,
      versionId: matchedVer.id,
      shellToken: term,
      customShell: true
    }
  }
  return { mode: 'custom' }
}

/** Updates the originator prefix of `currentUA` in lockstep when `currentUA` matches a built-in OS preset. */
export function syncPresetOriginator(currentUA: string, nextOriginator: string): string | undefined {
  const parsed = parsePresetUserAgent(currentUA)
  if (parsed.osId && parsed.versionId) {
    return formatPresetUserAgent(
      parsed.osId,
      parsed.versionId,
      parsed.shellToken ?? '',
      nextOriginator,
      Boolean(parsed.customShell && !parsed.shellToken)
    )
  }
  return undefined
}

/** Switches to `nextOsId`, preserving `currentShellToken` if valid on the target OS else selecting its default shell. */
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

// Official Codex Desktop & Codex CLI (`codex-rs` 0.179.0) upstream identity presets:
// - Desktop: `Codex Desktop/0.179.0 ({os_type} {os_version}; {arch}) {terminal_token} (Codex Desktop; 26.1215.22330)`
//   with `Originator: Codex Desktop` and default terminal token `unknown`.
// - CLI (interactive TUI): `codex-tui/0.179.0 ({os_type} {os_version}; {arch}) {terminal_token} (codex-tui; 0.179.0)`
//   with `Originator: codex-tui` and each OS family's default terminal token.
//
// OS type, version string (`os_info` 3.14.0 formatting via `osInfoVersion`),
// architecture token, and terminal tokens match `codex-rs/login/src/auth/default_client.rs`
// and `codex-rs/terminal-detection/src/lib.rs`.
import type { LocalizedText } from '@sub2api/host'

export const CODEX_CLI_VERSION = '0.179.0'
export const CODEX_DESKTOP_SUFFIX_VERSION = '26.1215.22330'
export const DESKTOP_ORIGINATOR = 'Codex Desktop'
export const CLI_ORIGINATOR = 'codex-tui'
export const LEGACY_CLI_ORIGINATOR = 'codex_cli_rs'
export const DEFAULT_ORIGINATOR = CLI_ORIGINATOR
export const DEFAULT_DESKTOP_TERMINAL = 'unknown'
export const CUSTOM_SHELL_VALUE = '__custom__'

export type PresetOSFamily = 'macos' | 'linux' | 'windows'
export type PresetClientKind = 'desktop' | 'cli'
export type ClientPresetId =
  | 'macos-desktop'
  | 'macos-cli'
  | 'linux-desktop'
  | 'linux-cli'
  | 'windows-desktop'
  | 'windows-cli'

export const DEFAULT_CLIENT_PRESET_ID: ClientPresetId = 'macos-desktop'

export interface PresetIdentity {
  userAgent: string
  originator: string
}

export interface OSVersionPreset {
  id: string
  osType: string
  version: string
  arch: string
  label: LocalizedText
}

export interface ShellPreset {
  token: string
  label: LocalizedText
}

export interface ClientPreset {
  id: ClientPresetId
  family: PresetOSFamily
  kind: PresetClientKind
  originator: string
  suffixVersion: string
  label: LocalizedText
  shellPlaceholder: string
  versions: readonly OSVersionPreset[]
  shells: readonly ShellPreset[]
}

const SHELL_DESKTOP_DEFAULT: ShellPreset = {
  token: DEFAULT_DESKTOP_TERMINAL,
  label: {
    zh: '默认 · 桌面进程 (unknown)',
    en: 'Default · Desktop process (unknown)'
  }
}

const SHELL_APPLE_TERMINAL_DEFAULT: ShellPreset = {
  token: 'Apple_Terminal/455',
  label: {
    zh: '默认 · 系统终端 Terminal.app (Apple_Terminal/455)',
    en: 'Default · Terminal.app (Apple_Terminal/455)'
  }
}
const SHELL_APPLE_TERMINAL: ShellPreset = {
  token: 'Apple_Terminal/455',
  label: {
    zh: '系统终端 Terminal.app (Apple_Terminal/455)',
    en: 'Terminal.app (Apple_Terminal/455)'
  }
}
const SHELL_ITERM2: ShellPreset = {
  token: 'iTerm.app/3.5.11',
  label: { zh: 'iTerm2 · zsh (iTerm.app/3.5.11)', en: 'iTerm2 · zsh (iTerm.app/3.5.11)' }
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
  label: { zh: 'VS Code / Cursor (vscode/1.105.1)', en: 'VS Code / Cursor (vscode/1.105.1)' }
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
  label: { zh: 'WezTerm (WezTerm/20240203-110809-5046fc22)', en: 'WezTerm (WezTerm/20240203-110809-5046fc22)' }
}
const SHELL_WARP: ShellPreset = {
  token: 'WarpTerminal',
  label: { zh: 'Warp · zsh (WarpTerminal)', en: 'Warp · zsh (WarpTerminal)' }
}

const SHELL_WT_DEFAULT: ShellPreset = {
  token: 'WindowsTerminal',
  label: {
    zh: '默认 · Windows Terminal (WindowsTerminal)',
    en: 'Default · Windows Terminal (WindowsTerminal)'
  }
}
const SHELL_WT: ShellPreset = {
  token: 'WindowsTerminal',
  label: { zh: 'Windows Terminal (WindowsTerminal)', en: 'Windows Terminal (WindowsTerminal)' }
}
const SHELL_POWERSHELL: ShellPreset = {
  token: 'powershell',
  label: { zh: 'Windows PowerShell (powershell)', en: 'Windows PowerShell (powershell)' }
}
const SHELL_PWSH: ShellPreset = {
  token: 'pwsh',
  label: { zh: 'PowerShell 7 (pwsh)', en: 'PowerShell 7 (pwsh)' }
}
const SHELL_CMD: ShellPreset = {
  token: 'cmd',
  label: { zh: '命令提示符 CMD (cmd)', en: 'Command Prompt CMD (cmd)' }
}
const SHELL_MINTTY: ShellPreset = {
  token: 'mintty/3.7.7',
  label: { zh: 'Git Bash / MSYS2 · bash (mintty/3.7.7)', en: 'Git Bash / MSYS2 · bash (mintty/3.7.7)' }
}
const SHELL_WSL_XTERM: ShellPreset = {
  token: 'xterm-256color',
  label: { zh: 'SSH / WSL · bash (xterm-256color)', en: 'SSH / WSL · bash (xterm-256color)' }
}

const MACOS_VERSIONS: readonly OSVersionPreset[] = [
  {
    id: 'macos-15.7.1-arm64',
    osType: 'Mac OS',
    version: '15.7.1',
    arch: 'arm64',
    label: { zh: 'macOS Sequoia 15.7.1 · Apple Silicon (arm64)', en: 'macOS Sequoia 15.7.1 · Apple Silicon (arm64)' }
  },
  {
    id: 'macos-15.5-arm64',
    osType: 'Mac OS',
    version: '15.5',
    arch: 'arm64',
    label: { zh: 'macOS Sequoia 15.5 · Apple Silicon (arm64)', en: 'macOS Sequoia 15.5 · Apple Silicon (arm64)' }
  },
  {
    id: 'macos-26.2-arm64',
    osType: 'Mac OS',
    version: '26.2',
    arch: 'arm64',
    label: { zh: 'macOS Tahoe 26.2 · Apple Silicon (arm64)', en: 'macOS Tahoe 26.2 · Apple Silicon (arm64)' }
  },
  {
    id: 'macos-14.7.4-arm64',
    osType: 'Mac OS',
    version: '14.7.4',
    arch: 'arm64',
    label: { zh: 'macOS Sonoma 14.7.4 · Apple Silicon (arm64)', en: 'macOS Sonoma 14.7.4 · Apple Silicon (arm64)' }
  },
  {
    id: 'macos-15.4.1-arm64',
    osType: 'Mac OS',
    version: '15.4.1',
    arch: 'arm64',
    label: { zh: 'macOS Sequoia 15.4.1 · Apple Silicon (arm64)', en: 'macOS Sequoia 15.4.1 · Apple Silicon (arm64)' }
  },
  {
    id: 'macos-15.3.2-arm64',
    osType: 'Mac OS',
    version: '15.3.2',
    arch: 'arm64',
    label: { zh: 'macOS Sequoia 15.3.2 · Apple Silicon (arm64)', en: 'macOS Sequoia 15.3.2 · Apple Silicon (arm64)' }
  },
  {
    id: 'macos-15.7.1-x86_64',
    osType: 'Mac OS',
    version: '15.7.1',
    arch: 'x86_64',
    label: { zh: 'macOS Sequoia 15.7.1 · Intel (x86_64)', en: 'macOS Sequoia 15.7.1 · Intel (x86_64)' }
  },
  {
    id: 'macos-15.5-x86_64',
    osType: 'Mac OS',
    version: '15.5',
    arch: 'x86_64',
    label: { zh: 'macOS Sequoia 15.5 · Intel (x86_64)', en: 'macOS Sequoia 15.5 · Intel (x86_64)' }
  },
  {
    id: 'macos-14.7.4-x86_64',
    osType: 'Mac OS',
    version: '14.7.4',
    arch: 'x86_64',
    label: { zh: 'macOS Sonoma 14.7.4 · Intel (x86_64)', en: 'macOS Sonoma 14.7.4 · Intel (x86_64)' }
  }
]

const LINUX_VERSIONS: readonly OSVersionPreset[] = [
  {
    id: 'ubuntu-24.04-x86_64',
    osType: 'Ubuntu',
    version: '24.04',
    arch: 'x86_64',
    label: { zh: 'Ubuntu 24.04 LTS · x86_64', en: 'Ubuntu 24.04 LTS · x86_64' }
  },
  {
    id: 'ubuntu-22.04-x86_64',
    osType: 'Ubuntu',
    version: '22.04',
    arch: 'x86_64',
    label: { zh: 'Ubuntu 22.04 LTS · x86_64', en: 'Ubuntu 22.04 LTS · x86_64' }
  },
  {
    id: 'ubuntu-24.04-aarch64',
    osType: 'Ubuntu',
    version: '24.04',
    arch: 'aarch64',
    label: { zh: 'Ubuntu 24.04 LTS · aarch64', en: 'Ubuntu 24.04 LTS · aarch64' }
  },
  {
    id: 'ubuntu-22.04-aarch64',
    osType: 'Ubuntu',
    version: '22.04',
    arch: 'aarch64',
    label: { zh: 'Ubuntu 22.04 LTS · aarch64', en: 'Ubuntu 22.04 LTS · aarch64' }
  },
  {
    id: 'debian-12-x86_64',
    osType: 'Debian',
    version: '12',
    arch: 'x86_64',
    label: { zh: 'Debian 12 Bookworm · x86_64', en: 'Debian 12 Bookworm · x86_64' }
  },
  {
    id: 'debian-13-x86_64',
    osType: 'Debian',
    version: '13',
    arch: 'x86_64',
    label: { zh: 'Debian 13 Trixie · x86_64', en: 'Debian 13 Trixie · x86_64' }
  },
  {
    id: 'debian-12-aarch64',
    osType: 'Debian',
    version: '12',
    arch: 'aarch64',
    label: { zh: 'Debian 12 Bookworm · aarch64', en: 'Debian 12 Bookworm · aarch64' }
  },
  {
    id: 'debian-13-aarch64',
    osType: 'Debian',
    version: '13',
    arch: 'aarch64',
    label: { zh: 'Debian 13 Trixie · aarch64', en: 'Debian 13 Trixie · aarch64' }
  },
  {
    // os-release has no VERSION_ID on Arch: os_info reports Unknown.
    id: 'arch-rolling-x86_64',
    osType: 'Arch Linux',
    version: 'Unknown',
    arch: 'x86_64',
    label: { zh: 'Arch Linux Rolling · x86_64', en: 'Arch Linux Rolling · x86_64' }
  },
  {
    id: 'fedora-41-x86_64',
    osType: 'Fedora',
    version: '41',
    arch: 'x86_64',
    label: { zh: 'Fedora 41 · x86_64', en: 'Fedora 41 · x86_64' }
  },
  {
    id: 'fedora-40-x86_64',
    osType: 'Fedora',
    version: '40',
    arch: 'x86_64',
    label: { zh: 'Fedora 40 · x86_64', en: 'Fedora 40 · x86_64' }
  },
  {
    id: 'fedora-41-aarch64',
    osType: 'Fedora',
    version: '41',
    arch: 'aarch64',
    label: { zh: 'Fedora 41 · aarch64', en: 'Fedora 41 · aarch64' }
  }
]

const WINDOWS_VERSIONS: readonly OSVersionPreset[] = [
  {
    id: 'win-10.0.26100-x86_64',
    osType: 'Windows',
    version: '10.0.26100',
    arch: 'x86_64',
    label: { zh: 'Windows 11 24H2 · x86_64 (10.0.26100)', en: 'Windows 11 24H2 · x86_64 (10.0.26100)' }
  },
  {
    id: 'win-10.0.26200-x86_64',
    osType: 'Windows',
    version: '10.0.26200',
    arch: 'x86_64',
    label: { zh: 'Windows 11 25H2 · x86_64 (10.0.26200)', en: 'Windows 11 25H2 · x86_64 (10.0.26200)' }
  },
  {
    id: 'win-10.0.22631-x86_64',
    osType: 'Windows',
    version: '10.0.22631',
    arch: 'x86_64',
    label: { zh: 'Windows 11 23H2 · x86_64 (10.0.22631)', en: 'Windows 11 23H2 · x86_64 (10.0.22631)' }
  },
  {
    id: 'win-10.0.19045-x86_64',
    osType: 'Windows',
    version: '10.0.19045',
    arch: 'x86_64',
    label: { zh: 'Windows 10 22H2 · x86_64 (10.0.19045)', en: 'Windows 10 22H2 · x86_64 (10.0.19045)' }
  },
  {
    id: 'win-10.0.26100-arm64',
    osType: 'Windows',
    version: '10.0.26100',
    arch: 'arm64',
    label: { zh: 'Windows 11 24H2 · ARM64 (10.0.26100)', en: 'Windows 11 24H2 · ARM64 (10.0.26100)' }
  }
]

const MACOS_NONDEFAULT_SHELLS: readonly ShellPreset[] = [
  SHELL_ITERM2,
  SHELL_ZSH,
  SHELL_BASH,
  SHELL_GHOSTTY,
  SHELL_VSCODE,
  SHELL_WARP,
  SHELL_WEZTERM,
  SHELL_KITTY,
  SHELL_ALACRITTY,
  SHELL_TMUX,
  SHELL_XTERM
]

const LINUX_NONDEFAULT_SHELLS: readonly ShellPreset[] = [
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

const WINDOWS_NONDEFAULT_SHELLS: readonly ShellPreset[] = [
  SHELL_POWERSHELL,
  SHELL_PWSH,
  SHELL_CMD,
  SHELL_VSCODE,
  SHELL_WEZTERM,
  SHELL_MINTTY,
  SHELL_WSL_XTERM
]

export const UA_CLIENT_PRESETS: readonly ClientPreset[] = [
  {
    id: 'macos-desktop',
    family: 'macos',
    kind: 'desktop',
    originator: DESKTOP_ORIGINATOR,
    suffixVersion: CODEX_DESKTOP_SUFFIX_VERSION,
    label: { zh: 'MacOS · Desktop', en: 'MacOS · Desktop' },
    shellPlaceholder: 'unknown / Apple_Terminal/455 / iTerm.app/3.5.11',
    versions: MACOS_VERSIONS,
    shells: [SHELL_DESKTOP_DEFAULT, SHELL_APPLE_TERMINAL, ...MACOS_NONDEFAULT_SHELLS]
  },
  {
    id: 'macos-cli',
    family: 'macos',
    kind: 'cli',
    originator: CLI_ORIGINATOR,
    suffixVersion: CODEX_CLI_VERSION,
    label: { zh: 'MacOS · CLI', en: 'MacOS · CLI' },
    shellPlaceholder: 'Apple_Terminal/455 / zsh / bash / iTerm.app',
    versions: MACOS_VERSIONS,
    shells: [SHELL_APPLE_TERMINAL_DEFAULT, ...MACOS_NONDEFAULT_SHELLS]
  },
  {
    id: 'linux-desktop',
    family: 'linux',
    kind: 'desktop',
    originator: DESKTOP_ORIGINATOR,
    suffixVersion: CODEX_DESKTOP_SUFFIX_VERSION,
    label: { zh: 'Linux · Desktop', en: 'Linux · Desktop' },
    shellPlaceholder: 'unknown / xterm-256color / gnome-terminal / kitty',
    versions: LINUX_VERSIONS,
    shells: [SHELL_DESKTOP_DEFAULT, SHELL_XTERM, ...LINUX_NONDEFAULT_SHELLS]
  },
  {
    id: 'linux-cli',
    family: 'linux',
    kind: 'cli',
    originator: CLI_ORIGINATOR,
    suffixVersion: CODEX_CLI_VERSION,
    label: { zh: 'Linux · CLI', en: 'Linux · CLI' },
    shellPlaceholder: 'xterm-256color / bash / zsh / fish',
    versions: LINUX_VERSIONS,
    shells: [SHELL_XTERM_DEFAULT, ...LINUX_NONDEFAULT_SHELLS]
  },
  {
    id: 'windows-desktop',
    family: 'windows',
    kind: 'desktop',
    originator: DESKTOP_ORIGINATOR,
    suffixVersion: CODEX_DESKTOP_SUFFIX_VERSION,
    label: { zh: 'Windows · Desktop', en: 'Windows · Desktop' },
    shellPlaceholder: 'unknown / WindowsTerminal / pwsh / powershell',
    versions: WINDOWS_VERSIONS,
    shells: [SHELL_DESKTOP_DEFAULT, SHELL_WT, ...WINDOWS_NONDEFAULT_SHELLS]
  },
  {
    id: 'windows-cli',
    family: 'windows',
    kind: 'cli',
    originator: CLI_ORIGINATOR,
    suffixVersion: CODEX_CLI_VERSION,
    label: { zh: 'Windows · CLI', en: 'Windows · CLI' },
    shellPlaceholder: 'WindowsTerminal / pwsh / powershell / cmd',
    versions: WINDOWS_VERSIONS,
    shells: [SHELL_WT_DEFAULT, ...WINDOWS_NONDEFAULT_SHELLS]
  }
]

export type ParsedPresetMode = 'empty' | 'preset' | 'legacy'

export interface ParsedPresetSelection {
  mode: ParsedPresetMode
  presetId?: ClientPresetId
  versionId?: string
  shellToken?: string
  customShell?: boolean
  /** Historical kernel or suffix version when a stored preset pre-dates `CODEX_CLI_VERSION`. */
  legacyVersion?: string
}

export function findClientPreset(presetId: string | null | undefined): ClientPreset | undefined {
  return UA_CLIENT_PRESETS.find((p) => p.id === presetId)
}

/**
 * os_info 3.14.0's `Version::from_string` then Display: a string of at most
 * three dot-separated numbers prints as `major.minor.patch` (`13` -> `13.0.0`,
 * `24.04` -> `24.4.0`), anything else as it is, and an empty one as `Unknown`.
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

/**
 * Sanitizes a terminal token to the official `codex-rs/terminal-detection` character
 * whitelist (`[A-Za-z0-9._-/]`), replacing spaces, parentheses, or unsupported characters
 * with `_` so the generated `User-Agent` always matches official UA parsers.
 */
export function sanitizeShellToken(raw?: string): string {
  const trimmed = (raw ?? '').trim()
  if (!trimmed) return ''
  return trimmed.replace(/[^A-Za-z0-9._\-/]/g, '_')
}

/**
 * Formats an official Codex Desktop or Codex CLI `(userAgent, originator)` pair
 * for the latest built-in kernel (`CODEX_CLI_VERSION`). Empty `shellToken`
 * falls back to the preset's default (`unknown` for Desktop, OS default terminal for CLI).
 */
export function formatPresetIdentity(
  presetId: ClientPresetId,
  versionId?: string,
  shellToken?: string
): PresetIdentity {
  const preset = findClientPreset(presetId) ?? UA_CLIENT_PRESETS[0]
  const ver = preset.versions.find((v) => v.id === versionId) ?? preset.versions[0]
  const term = sanitizeShellToken(shellToken) || preset.shells[0].token
  const userAgent = `${preset.originator}/${CODEX_CLI_VERSION} (${ver.osType} ${osInfoVersion(ver.version)}; ${ver.arch}) ${term} (${preset.originator}; ${preset.suffixVersion})`
  return {
    userAgent,
    originator: preset.originator
  }
}

export function defaultPresetIdentity(presetId: ClientPresetId = DEFAULT_CLIENT_PRESET_ID): PresetIdentity {
  return formatPresetIdentity(presetId)
}

const PRESET_UA_RE = /^(.+?)\/([^\s(/]+)\s+\(([^;()]+);\s*([^;()]+)\)(?:\s+(.+))?$/
// App-server client suffix ` ({client}; {version})` at the end of official User-Agents.
const CLIENT_SUFFIX_RE = /\s+\(([^;()]+);\s*(\d+(?:\.\d+)+[^()]*)\)$/
// Current (`0.179.0`), pre-release (`0.179.0-alpha.*`), and legacy `0.17x.y` Codex CLI/Desktop kernels.
const RECOGNIZED_KERNEL_VER_RE = /^0\.17[0-9]\.\d+(?:-(?:alpha|beta|rc)\.[0-9A-Za-z.-]+)?$/
const RECOGNIZED_DESKTOP_SUFFIX_VER_RE = /^26\.\d+(?:\.\d+)*[^()]*$/

/**
 * Reverse-parses a stored `(user_agent, originator)` back into one of the 6 official
 * Desktop / CLI presets when its client originator, kernel version, OS/version and
 * architecture match. Unrecognized custom strings return `{ mode: 'legacy' }` so the
 * UI can display them read-only without losing data until the operator picks a preset.
 */
export function parsePresetUserAgent(
  rawUA: string | null | undefined,
  rawOriginator?: string | null
): ParsedPresetSelection {
  const trimmedUA = (rawUA ?? '').trim()
  const trimmedOrig = (rawOriginator ?? '').trim()
  if (!trimmedUA && !trimmedOrig) return { mode: 'empty' }
  if (!trimmedUA) return { mode: 'legacy' }

  const suffix = CLIENT_SUFFIX_RE.exec(trimmedUA)
  const m = PRESET_UA_RE.exec(suffix ? trimmedUA.slice(0, suffix.index) : trimmedUA)
  if (!m) return { mode: 'legacy' }

  const [, uaOrigRaw, verStr, osAndVer, archRaw, termRaw] = m
  const uaOrig = uaOrigRaw.trim()
  if (verStr !== CODEX_CLI_VERSION && !RECOGNIZED_KERNEL_VER_RE.test(verStr)) {
    return { mode: 'legacy' }
  }

  let kind: PresetClientKind
  let legacyVersion: string | undefined

  if (uaOrig === DESKTOP_ORIGINATOR) {
    if (trimmedOrig && trimmedOrig !== DESKTOP_ORIGINATOR) return { mode: 'legacy' }
    if (suffix) {
      const suffixClient = suffix[1].trim()
      const suffixVer = suffix[2].trim()
      if (
        suffixClient !== DESKTOP_ORIGINATOR ||
        (!RECOGNIZED_DESKTOP_SUFFIX_VER_RE.test(suffixVer) && !RECOGNIZED_KERNEL_VER_RE.test(suffixVer))
      ) {
        return { mode: 'legacy' }
      }
      if (verStr !== CODEX_CLI_VERSION) {
        legacyVersion = verStr
      } else if (suffixVer !== CODEX_DESKTOP_SUFFIX_VERSION) {
        legacyVersion = suffixVer
      }
    } else {
      legacyVersion = verStr
    }
    kind = 'desktop'
  } else if (uaOrig === CLI_ORIGINATOR || uaOrig === LEGACY_CLI_ORIGINATOR) {
    if (trimmedOrig && trimmedOrig !== CLI_ORIGINATOR && trimmedOrig !== LEGACY_CLI_ORIGINATOR) {
      return { mode: 'legacy' }
    }
    if (suffix) {
      const suffixClient = suffix[1].trim()
      const suffixVer = suffix[2].trim()
      if (
        (suffixClient !== CLI_ORIGINATOR && suffixClient !== LEGACY_CLI_ORIGINATOR) ||
        !RECOGNIZED_KERNEL_VER_RE.test(suffixVer)
      ) {
        return { mode: 'legacy' }
      }
      if (verStr !== CODEX_CLI_VERSION) {
        legacyVersion = verStr
      } else if (
        uaOrig !== CLI_ORIGINATOR ||
        suffixClient !== CLI_ORIGINATOR ||
        suffixVer !== CODEX_CLI_VERSION ||
        trimmedOrig === LEGACY_CLI_ORIGINATOR
      ) {
        legacyVersion = `${LEGACY_CLI_ORIGINATOR}/${verStr}`
      }
    } else {
      legacyVersion = verStr
    }
    kind = 'cli'
  } else {
    return { mode: 'legacy' }
  }

  const arch = archRaw.trim()
  const term = (termRaw ?? '').trim()
  const sys = osAndVer.trim()

  for (const preset of UA_CLIENT_PRESETS) {
    if (preset.kind !== kind) continue
    const matchedVer = preset.versions.find((v) => {
      const prefix = `${v.osType} `
      if (!sys.startsWith(prefix)) return false
      const osVersion = sys.slice(prefix.length).trim()
      return (
        v.arch === arch &&
        (v.version === osVersion ||
          osInfoVersion(v.version) === osVersion ||
          (v.osType === 'Arch Linux' && osVersion === 'rolling'))
      )
    })
    if (!matchedVer) continue

    const extra = legacyVersion ? { legacyVersion } : {}
    if (!term) {
      return {
        mode: 'preset',
        presetId: preset.id,
        versionId: matchedVer.id,
        shellToken: preset.shells[0].token,
        ...extra
      }
    }
    const matchedShell = preset.shells.find((s) => s.token === term)
    if (matchedShell) {
      return {
        mode: 'preset',
        presetId: preset.id,
        versionId: matchedVer.id,
        shellToken: matchedShell.token,
        ...extra
      }
    }
    return {
      mode: 'preset',
      presetId: preset.id,
      versionId: matchedVer.id,
      shellToken: term,
      customShell: true,
      ...extra
    }
  }
  return { mode: 'legacy' }
}

/**
 * Switches to `nextPresetId`, preserving the selected OS version when staying within
 * the same OS family (`MacOS · Desktop` <-> `MacOS · CLI`) and preserving a shared
 * non-default terminal only when staying within the same client kind (`CLI` <-> `CLI`).
 */
export function switchClientPreset(
  nextPresetId: ClientPresetId,
  current?: ParsedPresetSelection
): PresetIdentity {
  const next = findClientPreset(nextPresetId) ?? UA_CLIENT_PRESETS[0]
  const prev = current?.presetId ? findClientPreset(current.presetId) : undefined

  const keepVersion =
    prev &&
    prev.family === next.family &&
    current?.versionId &&
    next.versions.some((v) => v.id === current.versionId)
      ? current.versionId
      : next.versions[0].id

  let nextShell = next.shells[0].token
  if (prev && prev.kind === next.kind && current?.shellToken) {
    if (
      !current.customShell &&
      current.shellToken !== prev.shells[0].token &&
      next.shells.some((s) => s.token === current.shellToken)
    ) {
      nextShell = current.shellToken
    }
  }

  return formatPresetIdentity(next.id, keepVersion, nextShell)
}

const RANDOM_BUCKETS: readonly (readonly PresetIdentity[])[] = UA_CLIENT_PRESETS.map((preset) => {
  if (preset.kind === 'desktop') {
    return preset.versions.map((ver) => formatPresetIdentity(preset.id, ver.id, DEFAULT_DESKTOP_TERMINAL))
  }
  return preset.versions.flatMap((ver) =>
    preset.shells.map((shell) => formatPresetIdentity(preset.id, ver.id, shell.token))
  )
})

/**
 * Picks a realistic `(userAgent, originator)` combination different from `currentUA`,
 * stratified evenly across all 6 official Desktop and CLI presets.
 */
export function pickRandomPresetIdentity(
  currentUA: string,
  rand: () => number = Math.random
): PresetIdentity {
  const trimmedCurrent = currentUA.trim()
  const nonEmptyBuckets = RANDOM_BUCKETS.map((bucket) =>
    bucket.filter((c) => c.userAgent !== trimmedCurrent)
  ).filter((b) => b.length > 0)

  if (!nonEmptyBuckets.length) {
    return defaultPresetIdentity()
  }
  const r = Math.min(0.999999999, Math.max(0, rand()))
  const scaled = r * nonEmptyBuckets.length
  const bucketIdx = Math.min(nonEmptyBuckets.length - 1, Math.floor(scaled))
  const bucket = nonEmptyBuckets[bucketIdx]
  const innerFrac = Math.max(0, scaled - bucketIdx)
  const itemIdx = Math.min(bucket.length - 1, Math.floor(innerFrac * bucket.length))
  return bucket[itemIdx]
}

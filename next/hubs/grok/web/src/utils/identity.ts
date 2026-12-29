import type { ClientIdentity } from '@/api/types'
import { t } from '@/kit'

export const GROK_CLIENT_VERSION = '1.0.45'
const CLIENT_IDENTIFIER = 'grok-shell'

export type PlatformPresetKey = 'linux-x64' | 'linux-arm64' | 'macos-arm64' | 'windows-x64'
export type IdentityPresetKey = 'inherit' | PlatformPresetKey | 'custom'

export interface IdentityPreset {
  key: PlatformPresetKey
  label: string
  identity: ClientIdentity
}

const platformPreset = (key: PlatformPresetKey, label: string, os: string, arch: string): IdentityPreset => ({
  key,
  label,
  identity: {
    client_version: GROK_CLIENT_VERSION,
    client_identifier: CLIENT_IDENTIFIER,
    user_agent: `${CLIENT_IDENTIFIER}/${GROK_CLIENT_VERSION} (${os}; ${arch})`
  }
})

export const IDENTITY_PRESETS: readonly IdentityPreset[] = [
  platformPreset('linux-x64', 'Linux · x86_64', 'linux', 'x86_64'),
  platformPreset('linux-arm64', 'Linux · ARM64', 'linux', 'aarch64'),
  platformPreset('macos-arm64', 'macOS · ARM64', 'macos', 'aarch64'),
  platformPreset('windows-x64', 'Windows · x86_64', 'windows', 'x86_64')
]

/** Shown as the default until the Hub reports its own. */
export const BUILT_IN_IDENTITY = IDENTITY_PRESETS[0].identity

export const emptyIdentity = (): ClientIdentity => ({ client_version: '', client_identifier: '', user_agent: '' })

export const trimIdentity = (v: ClientIdentity): ClientIdentity => ({
  client_version: v.client_version.trim(),
  client_identifier: v.client_identifier.trim(),
  user_agent: v.user_agent.trim()
})

export const pickIdentity = ({ client_version, client_identifier, user_agent }: ClientIdentity): ClientIdentity => ({
  client_version,
  client_identifier,
  user_agent
})

export const isEmptyIdentity = (v: ClientIdentity): boolean =>
  !v.client_version.trim() && !v.client_identifier.trim() && !v.user_agent.trim()

export const sameIdentity = (a: ClientIdentity, b: ClientIdentity): boolean =>
  a.client_version === b.client_version && a.client_identifier === b.client_identifier && a.user_agent === b.user_agent

const findMatchingPreset = (v: ClientIdentity): IdentityPreset | undefined =>
  IDENTITY_PRESETS.find((p) => sameIdentity(p.identity, trimIdentity(v)))

export function detectIdentityPreset(v: ClientIdentity): IdentityPresetKey {
  if (isEmptyIdentity(v)) return 'inherit'
  return findMatchingPreset(v)?.key ?? 'custom'
}

/** Short and full text of an account's identity for tables and banners. */
export function summarizeIdentity(v: ClientIdentity): { badge: string; detail: string } {
  if (isEmptyIdentity(v)) return { badge: t('common.followGlobal'), detail: t('identity.followGlobalDetail') }
  const preset = findMatchingPreset(v)
  if (preset) return { badge: preset.label, detail: preset.identity.user_agent }
  const name = [v.client_identifier, v.client_version].filter(Boolean).join('/')
  return { badge: name || v.user_agent.split(' ')[0], detail: v.user_agent || name }
}

export const DEFAULT_BASE_URL = 'https://cli-chat-proxy.grok.com/v1'

/** The upstream addresses an account may use. */
export const OFFICIAL_BASE_URLS: readonly string[] = [
  DEFAULT_BASE_URL,
  'https://api.x.ai/v1',
  'https://us-east-1.api.x.ai/v1',
  'https://us-west-2.api.x.ai/v1',
  'https://eu-west-1.api.x.ai/v1'
]

const isOfficialBaseUrl = (raw: string): boolean => {
  const url = raw.trim().replace(/\/+$/, '')
  return OFFICIAL_BASE_URLS.some((base) => url === base || url === base.replace(/\/v1$/, ''))
}

/** Error text for an address, '' when it is fine. Empty and unchanged values are always accepted. */
export function baseUrlError(value: string, current = ''): string {
  const url = value.trim()
  return !url || url === current || isOfficialBaseUrl(url) ? '' : t('identity.baseUrlInvalid')
}

const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i

/** Error text for an agent id, '' when it is fine. Empty and unchanged values are always accepted. */
export function agentIdError(value: string, current = ''): string {
  const id = value.trim()
  return !id || id === current || UUID_V4.test(id) ? '' : t('identity.agentIdInvalid')
}

/** crypto.randomUUID exists only on HTTPS pages, and a Hub is often opened over plain HTTP. */
export function randomUuidV4(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join('-')
}

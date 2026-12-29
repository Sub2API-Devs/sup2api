import { SECRET_MASK, type Rule } from '@sub2api/ui'

/** A header value: no control character other than tab. */
export const HEADER_VALUE = /^[^\x00-\x08\x0A-\x1F\x7F]*$/

const MAX_LENGTH = 512
// new URL() resolves ".." away, so it is looked for in what was typed.
const PARENT_SEGMENT = /[/\\](?:\.|%2e){2}(?:[/\\?#]|$)/i

export interface HubKeyPrefixes {
  /** Prefix of the Hub's management keys, e.g. "ach_adm_". */
  adminPrefix: string
  /** Prefix of the keys of its single accounts, e.g. "ach_ak_". */
  accountPrefix: string
}

/** An empty address, host:port or an http(s) URL without credentials, query, fragment or "..". */
export function isValidHubBaseUrl(raw: unknown): boolean {
  if (raw === undefined || raw === null) return true
  if (typeof raw !== 'string') return false
  const s = raw.trim()
  if (!s) return true
  if (s.length > MAX_LENGTH || !HEADER_VALUE.test(s) || /\s/.test(s) || PARENT_SEGMENT.test(s)) return false
  try {
    const u = new URL(s.includes('://') ? s : `http://${s}`)
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return false
    return Boolean(u.hostname) && !u.username && !u.password && !u.search && !u.hash && u.port !== '0'
  } catch {
    return false
  }
}

/** An empty key, the mask of a stored one, or one without spaces that does not start with `otherPrefix`. */
function isValidKey(raw: unknown, otherPrefix: string): boolean {
  if (raw === undefined || raw === null) return true
  if (typeof raw !== 'string') return false
  const s = raw.trim()
  if (!s || s === SECRET_MASK) return true
  return s.length <= MAX_LENGTH && HEADER_VALUE.test(s) && !/\s/.test(s) && !s.startsWith(otherPrefix)
}

/** Checks of what connects a plugin to its Hub: neither key is taken for the other. */
export function hubRules({ adminPrefix, accountPrefix }: HubKeyPrefixes) {
  const isAdminKey = (raw: unknown) => isValidKey(raw, accountPrefix)
  const isAccountKey = (raw: unknown) => isValidKey(raw, adminPrefix)
  return {
    adminPrefix,
    accountPrefix,
    isBaseUrl: isValidHubBaseUrl,
    isAdminKey,
    isAccountKey,
    /** The rules of the connection fields of a settings form. */
    connection: (t: (key: string) => string): { hub_base_url: Rule; hub_api_key: Rule } => ({
      hub_base_url: { type: 'string', max: MAX_LENGTH, validator: (v) => isValidHubBaseUrl(v) || t('settings.hubBaseUrlInvalid') },
      hub_api_key: { type: 'string', max: MAX_LENGTH, validator: (v) => isAdminKey(v) || t('settings.hubApiKeyInvalid') }
    })
  }
}

export type HubRules = ReturnType<typeof hubRules>

import { parseTimestampMs } from '@subhub/web-kit'
import type { ClientIdentity } from '@/api/types'

export type CallbackValidation = 'empty' | 'invalid' | 'denied' | 'no_code' | 'ok'

/** Checks a pasted OAuth callback address (or its bare query) the way the Hub reads it. */
export function validateCallbackUrl(raw: string): CallbackValidation {
  const text = raw.trim().replace(/^["'<>`\s]+|["'<>`\s]+$/g, '').replace(/&amp;/g, '&')
  if (!text) return 'empty'
  const [address, fragment = ''] = text.split(/#(.*)/s)
  const at = address.indexOf('?')
  const query = at >= 0 ? address.slice(at + 1) : address.includes('://') ? '' : address
  if (query.includes(';') || /%(?![0-9a-f]{2})/i.test(query)) return 'invalid'
  let params = new URLSearchParams(query)
  if (!params.get('code') && !params.get('error') && fragment) params = new URLSearchParams(fragment)
  if (params.get('error')?.trim()) return 'denied'
  return params.get('code')?.trim() ? 'ok' : 'no_code'
}

export interface ImportedTokens {
  access_token: string
  refresh_token: string
  id_token: string
  /** Unix seconds; undefined when the file does not tell. */
  expires_at?: number
}

/** What an exported account keeps besides its tokens. */
export interface ImportedProfile extends ClientIdentity {
  agent_id: string
  base_url: string
}

export interface ImportedCredentials {
  tokens: ImportedTokens
  profile: ImportedProfile
}

type Raw = Record<string, unknown>

const isRecord = (v: unknown): v is Raw => Boolean(v) && typeof v === 'object' && !Array.isArray(v)

/** The entry ~/.grok/auth.json keeps for the regular Grok sign-in. */
const OFFICIAL_SCOPE = 'https://auth.x.ai::b1a00492-073a-47ea-816f-4c329264a828'

/** ~/.grok/auth.json maps a sign-in scope to its tokens; `key` is the access token. API keys are no sign-in. */
function pickOfficialEntry(root: Raw): Raw | undefined {
  const usable = (v: unknown): v is Raw => isRecord(v) && typeof v.key === 'string' && v.auth_mode !== 'api_key'
  return [root[OFFICIAL_SCOPE], ...Object.values(root)].find(usable)
}

function findCredentials(root: Raw): Raw | undefined {
  const nested = [root, root.tokens, root.credentials].find(
    (v): v is Raw => isRecord(v) && (typeof v.access_token === 'string' || typeof v.refresh_token === 'string')
  )
  return nested ?? pickOfficialEntry(root)
}

/** Reads ~/.grok/auth.json or an exported credentials object; null when the text is neither. */
export function parseCredentialsJson(raw: string): ImportedCredentials | null {
  let root: unknown
  try {
    root = JSON.parse(raw)
  } catch {
    return null
  }
  const source = isRecord(root) ? findCredentials(root) : undefined
  if (!source) return null
  const read = (key: string): string => {
    const value = source[key] ?? (root as Raw)[key]
    return typeof value === 'string' ? value.trim() : ''
  }
  const expiry = source.expires_at
  const expiresMs = typeof expiry === 'string' || typeof expiry === 'number' ? parseTimestampMs(expiry) : null
  return {
    tokens: {
      access_token: read('access_token') || read('key'),
      refresh_token: read('refresh_token'),
      id_token: read('id_token'),
      expires_at: expiresMs ? Math.floor(expiresMs / 1000) : undefined
    },
    profile: {
      agent_id: read('agent_id'),
      base_url: read('base_url'),
      client_version: read('client_version'),
      client_identifier: read('client_identifier'),
      user_agent: read('user_agent')
    }
  }
}

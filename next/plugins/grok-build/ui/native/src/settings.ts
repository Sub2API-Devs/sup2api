import type { Rules } from '@sub2api/ui'

export interface GrokBuildSettingsValue extends Record<string, unknown> {
  client_version: string
  client_identifier: string
  user_agent: string
}

export const SETTINGS_DEFAULTS: GrokBuildSettingsValue = {
  client_version: '',
  client_identifier: '',
  user_agent: '',
}

/** Valid HTTP header value: no control characters other than tab (Go: paramoverride.ValidHeaderValue). */
export const HEADER_VALUE = /^[^\x00-\x08\x0A-\x1F\x7F]*$/

/** Valid optional Base URL matching Go apikey.NormalizeBaseURL. */
export const BASE_URL_PATTERN = /^\s*(https?:\/\/[^\s/?#@]+(\/[^\s?#]*)?)?\s*$/i

/** Canonical RFC 9562 UUID v4 string (Go: grokbuild.isUUIDv4). */
export const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i

export const SETTINGS_RULES: Rules<GrokBuildSettingsValue> = {
  client_version: { type: 'string', pattern: HEADER_VALUE },
  client_identifier: { type: 'string', pattern: HEADER_VALUE },
  user_agent: { type: 'string', pattern: HEADER_VALUE },
}

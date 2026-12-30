import type { Rules } from '@sub2api/ui'
import { HEADER_VALUE, hubRules, type HubConnection } from '@subhub/plugin-ui'
import type { HubRemoteSettings } from './host'

/** The settings form: the connection Sup2API stores and the settings Grok Hub owns. */
export type GrokBuildSettingsValue = HubConnection & HubRemoteSettings & Record<string, unknown>

export const REMOTE_DEFAULTS: HubRemoteSettings = {
  default_base_url: '',
  client_version: '',
  client_identifier: '',
  user_agent: '',
  session_pool_size: 4,
  session_ttl_minutes: 240,
  proactive_refresh_enabled: true,
  require_proxy: false,
  web_sso_enabled: false,
}

/** Checks of the connection to Grok Hub and of its keys. */
export const GROK_HUB = hubRules({ adminPrefix: 'gkh_adm_', accountPrefix: 'gkh_ak_' })

/** Valid optional Base URL matching Go apikey.NormalizeBaseURL. */
export const BASE_URL_PATTERN = /^\s*(https?:\/\/[^\s/?#@]+(\/[^\s?#]*)?)?\s*$/i

/** Canonical RFC 9562 UUID string of any version (Go: grokbuild.isUUID). */
export const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i

export const settingsRules = (t: (key: string) => string): Rules<GrokBuildSettingsValue> => {
  const header = { type: 'string', pattern: HEADER_VALUE, message: () => t('auth.headerInvalid') } as const
  return {
    ...GROK_HUB.connection(t),
    default_base_url: { type: 'string', pattern: BASE_URL_PATTERN, message: () => t('auth.baseUrlInvalid') },
    client_version: header,
    client_identifier: header,
    user_agent: header,
    session_pool_size: { type: 'integer', min: 0, max: 64 },
    session_ttl_minutes: { type: 'integer', min: 5, max: 1440 },
    proactive_refresh_enabled: { type: 'boolean' },
    require_proxy: { type: 'boolean' },
    web_sso_enabled: { type: 'boolean' },
  }
}

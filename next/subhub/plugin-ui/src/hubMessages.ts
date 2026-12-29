import { ApiError, isApiError, type PluginHost } from '@sub2api/host'
import { pickBilingualClauses, type BilingualSide } from './bilingual'

const INVALID_CONFIG_PREFIX = 'invalid configuration: '

export type HubMessages = ReturnType<typeof createHubMessages>

/**
 * The backend's "English / 中文" messages in the console's language. They read the locale reactively: keep the raw
 * message or error and call these where it is shown, so a message that stays on screen follows a language switch.
 * The plugin's messages need error.invalidConfig and error.separator.
 */
export function createHubMessages(useHost: () => PluginHost) {
  const side = (): BilingualSide => (useHost().i18n.locale?.value === 'zh' ? 'zh' : 'en')

  /** A message, or several "field: English / 中文" clauses; one in a single language is returned as it is. */
  function localizeMessage(raw: string): string {
    const { t } = useHost()
    const isConfigError = raw.startsWith(INVALID_CONFIG_PREFIX)
    const clauses = pickBilingualClauses(isConfigError ? raw.slice(INVALID_CONFIG_PREFIX.length) : raw, side())
    if (!clauses) return raw
    return (isConfigError ? t('error.invalidConfig') : '') + clauses.join(t('error.separator'))
  }

  /**
   * What a failed call, or a message the backend answered, says; else `fallback`. The messages of wrong fields are
   * shown rather than the generic "invalid request" around them.
   */
  function errorMessage(e: unknown, fallback: string): string {
    if (isApiError(e)) {
      const fields = Object.values(e.fields).filter(Boolean)
      if (fields.length) return fields.map(localizeMessage).join(useHost().t('error.separator'))
    }
    const raw = typeof e === 'string' ? e.trim() : e instanceof Error ? e.message : ''
    return raw ? localizeMessage(raw) : fallback
  }

  /** `e` with its messages localized, for shared components that show an ApiError's own texts. */
  function localizedError(e: unknown): unknown {
    if (!isApiError(e)) return e
    const fields = Object.entries(e.fields).map(([field, message]) => ({
      field,
      code: e.fieldCodes[field],
      message: localizeMessage(message)
    }))
    return new ApiError(e.status, {
      code: e.code,
      message: localizeMessage(e.message),
      details: { ...e.details, ...(fields.length ? { fields } : {}) }
    })
  }

  return { side, localizeMessage, errorMessage, localizedError }
}

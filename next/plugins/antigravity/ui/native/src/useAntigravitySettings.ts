import { computed, ref, watch } from 'vue'
import { isApiError, isSilentError, type ApiClient } from '@sub2api/host'
import { usePluginSettings } from '@sub2api/ui'
import {
  errorMessage,
  fetchHubRemoteSettings,
  localizedError,
  saveHubRemoteSettings,
  useAntigravityHost,
  type HubRemoteSettings
} from './host'
import {
  changedRemoteSettings,
  HEADER_SAFE_PATTERN,
  isValidHubBaseUrl,
  isValidProxyHostsList,
  isValidSecretKey,
  isValidSessionIdleTimeoutSec,
  isValidSessionRecycleTurns,
  MAX_SESSION_IDLE_TIMEOUT_SEC,
  MAX_SESSION_RECYCLE_TURNS,
  pickRemoteSettings,
  SETTINGS_DEFAULTS,
  SETTINGS_RULES,
  type AntigravitySettingsValue
} from './settings'

type RemoteState = 'loaded' | 'unconfigured' | 'failed'

/**
 * The plugin settings as one form: the connection is stored in the core, the rest is the hub's own (/hub/settings) and
 * can only be edited once it was read from the address that is saved.
 */
export function useAntigravitySettings() {
  const host = useAntigravityHost()
  const t = host.t

  const remoteState = ref<RemoteState>('unconfigured')
  const loadedHubUrl = ref('')
  const remoteFailure = ref<unknown>(null)
  const remoteSaveFailure = ref<unknown>(null)
  // What the hub has, as the form shows it; null while its settings are not loaded.
  let baseline: HubRemoteSettings | null = null

  const hubUrlOf = (values: Record<string, unknown> | null | undefined) =>
    typeof values?.hub_base_url === 'string' ? values.hub_base_url.trim() : ''

  async function loadRemote(hubUrl: string): Promise<HubRemoteSettings | null> {
    remoteState.value = 'unconfigured'
    remoteFailure.value = null
    if (!hubUrl) return null
    try {
      const res = await fetchHubRemoteSettings()
      if (res?.reachable && res.settings) {
        remoteState.value = 'loaded'
        return pickRemoteSettings(res.settings)
      }
      if (res?.configured === false) return null
      remoteFailure.value = res?.warning
    } catch (e) {
      remoteFailure.value = e
    }
    remoteState.value = 'failed'
    return null
  }

  async function saveRemote(changed: Partial<HubRemoteSettings>) {
    let failure: unknown
    try {
      const res = await saveHubRemoteSettings(changed)
      if (res?.reachable) {
        baseline = pickRemoteSettings(res.settings ?? { ...baseline, ...changed })
        return
      }
      failure = res?.warning
    } catch (e) {
      if (isSilentError(e)) throw e
      failure = e
    }
    remoteSaveFailure.value = failure || new Error()
    if (isApiError(failure) && Object.keys(failure.fields).length) throw localizedError(failure)
    throw new Error(`${t('settings.remoteSaveFailedTitle')}: ${remoteSaveFailureText.value}`)
  }

  const settingsApi: ApiClient = {
    ...(host.api as ApiClient),
    get: (async (path: string) => {
      const localView = await host.api.get<{ values: Record<string, unknown> | null; permission?: string }>(path)
      const hubUrl = hubUrlOf(localView?.values)
      const remote = await loadRemote(hubUrl)
      loadedHubUrl.value = hubUrl
      baseline = remote
      return { ...localView, values: { ...(localView?.values ?? {}), ...remote } }
    }) as ApiClient['get'],
    put: (async (path: string, body?: unknown) => {
      const values = ((body as { values?: AntigravitySettingsValue })?.values ?? {}) as AntigravitySettingsValue
      remoteSaveFailure.value = null
      let putRes: unknown
      try {
        putRes = await host.api.put(path, {
          values: { hub_base_url: values.hub_base_url ?? '', hub_api_key: values.hub_api_key ?? '' }
        })
      } catch (e) {
        throw localizedError(e)
      }
      const hubUrl = hubUrlOf(values)
      if (hubUrl !== loadedHubUrl.value) {
        loadedHubUrl.value = hubUrl
        remoteState.value = 'failed'
        remoteFailure.value = null
      }
      if (remoteState.value === 'loaded' && baseline) {
        const changed = changedRemoteSettings(baseline, pickRemoteSettings(values))
        if (Object.keys(changed).length) await saveRemote(changed)
      }
      return putRes
    }) as ApiClient['put']
  }

  const settings = usePluginSettings<AntigravitySettingsValue>({
    pluginKey: host.plugin.key,
    api: settingsApi,
    rules: {
      ...SETTINGS_RULES,
      hub_base_url: {
        type: 'string',
        max: 512,
        validator: (v) => isValidHubBaseUrl(v) || t('settings.hubBaseUrlInvalid')
      },
      hub_api_key: {
        type: 'string',
        max: 512,
        validator: (v) => isValidSecretKey(v) || t('settings.hubApiKeyInvalid')
      },
      upstream_base_url: { type: 'string', pattern: HEADER_SAFE_PATTERN, message: () => t('settings.controlCharsInvalid') },
      fallback_project_id: { type: 'string', pattern: HEADER_SAFE_PATTERN, message: () => t('settings.controlCharsInvalid') },
      client_version: { type: 'string', pattern: HEADER_SAFE_PATTERN, message: () => t('settings.controlCharsInvalid') },
      egress_check_url: { type: 'string', pattern: HEADER_SAFE_PATTERN, message: () => t('settings.controlCharsInvalid') },
      session_idle_timeout_sec: {
        type: 'integer',
        min: 0,
        max: MAX_SESSION_IDLE_TIMEOUT_SEC,
        validator: (v) => isValidSessionIdleTimeoutSec(v) || t('settings.sessionIdleTimeoutInvalid')
      },
      session_recycle_turns: {
        type: 'integer',
        min: 0,
        max: MAX_SESSION_RECYCLE_TURNS,
        validator: (v) => isValidSessionRecycleTurns(v) || t('settings.sessionRecycleTurnsInvalid')
      },
      high_risk_proxy_hosts: {
        validator: (v) => isValidProxyHostsList(v) || t('settings.highRiskProxyHostsInvalid')
      }
    },
    defaults: SETTINGS_DEFAULTS
  })

  watch(settings.dirty, (dirty) => {
    if (!dirty) remoteSaveFailure.value = null
  })

  const hubUrlEdited = computed(() => hubUrlOf(settings.value()) !== loadedHubUrl.value)
  const remoteLocked = computed(() => remoteState.value !== 'loaded' || hubUrlEdited.value)
  const canEditRemote = computed(() => settings.canEdit.value && !remoteLocked.value)
  const remoteFailureText = computed(() => errorMessage(remoteFailure.value, t('settings.remoteUnknownReason')))
  const remoteSaveFailureText = computed(() => errorMessage(remoteSaveFailure.value, t('settings.remoteUnknownReason')))

  return {
    settings,
    remoteState,
    remoteLocked,
    canEditRemote,
    remoteFailureText,
    remoteSaveFailed: computed(() => remoteSaveFailure.value !== null),
    remoteSaveFailureText
  }
}

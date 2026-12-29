import { computed, onScopeDispose, ref, shallowRef, watch } from 'vue'
import { isApiError, isSilentError, type ApiClient } from '@sub2api/host'
import { usePluginSettings, type Rules } from '@sub2api/ui'
import type { HubUi } from './hubUi'

export interface HubConnection {
  hub_base_url: string
  hub_api_key: string
}

/** What the plugin's POST /hub/test answers. */
export interface HubTestAnswer {
  normalized_url: string
  total_accounts?: number
  active_accounts?: number
  message: string
}

/** What the plugin's GET and PUT /hub/settings answer. */
export interface HubSettingsAnswer<TRemote> {
  configured?: boolean
  reachable: boolean
  warning?: string
  settings?: Partial<TRemote>
}

/**
 * Whether the form holds the settings of the Hub at the saved address. In every other state it shows defaults, not the
 * Hub's values: they are locked and never sent.
 */
export type RemoteState = 'loaded' | 'unconfigured' | 'failed'

export interface HubPluginSettingsOptions<TRemote extends object> {
  ui: HubUi
  /** Every setting the Hub owns, with what the form shows while it is unknown. */
  remoteDefaults: TRemote
  rules: Rules<HubConnection & TRemote & Record<string, unknown>>
  fetchRemote: () => Promise<HubSettingsAnswer<TRemote>>
  /** Changes the given settings on the Hub only. */
  saveRemote: (changed: Partial<TRemote>) => Promise<HubSettingsAnswer<TRemote>>
  /** Brings values to the form the Hub stores, e.g. trimmed. */
  normalize?: (values: TRemote) => TRemote
  /** Settings shown but never sent. */
  readOnly?: readonly (keyof TRemote)[]
  /** Runs with the Hub's settings after each read and save. */
  onRemote?: (remote: TRemote) => void
}

const sameKind = (a: unknown, b: unknown) => typeof a === typeof b && Array.isArray(a) === Array.isArray(b) && a !== null

/** The Hub's settings among `values`: a missing one, or one of another type, has its default and is listed. */
export function readRemoteSettings<TRemote extends object>(values: object | null | undefined, defaults: TRemote) {
  const from = (values ?? {}) as Record<string, unknown>
  const missing: string[] = []
  const settings = Object.fromEntries(
    Object.entries(defaults).map(([key, fallback]) => {
      if (sameKind(from[key], fallback)) return [key, from[key]]
      // How Go writes an empty list.
      if (Array.isArray(fallback) && from[key] === null) return [key, []]
      missing.push(key)
      return [key, fallback]
    })
  ) as TRemote
  return { settings, missing }
}

/** The settings of `next` that differ from `base`: the only ones worth sending. */
export function changedSettings<TRemote extends object>(base: TRemote, next: TRemote, readOnly: readonly (keyof TRemote)[] = []) {
  const same = (key: keyof TRemote) => JSON.stringify(next[key]) === JSON.stringify(base[key])
  const keys = (Object.keys(next) as (keyof TRemote)[]).filter((key) => !readOnly.includes(key) && !same(key))
  return Object.fromEntries(keys.map((key) => [key, next[key]])) as Partial<TRemote>
}

const urlOf = (values: object | null | undefined): string => {
  const url = (values as Partial<HubConnection> | null | undefined)?.hub_base_url
  return typeof url === 'string' ? url.trim() : ''
}

/**
 * The plugin settings as one form: the core stores the connection, the Hub owns the rest. Only what was edited is sent
 * to the Hub, so a save neither undoes another administrator's change nor replaces a setting that a Hub of another
 * version did not report by the default the form shows for it.
 */
export function useHubPluginSettings<TRemote extends object>(options: HubPluginSettingsOptions<TRemote>) {
  type Values = HubConnection & TRemote & Record<string, unknown>
  const { ui, remoteDefaults, fetchRemote, saveRemote, readOnly, onRemote, normalize = (v: TRemote) => v } = options
  const host = ui.host()

  const remoteState = ref<RemoteState>('unconfigured')
  const loadedHubUrl = ref('')
  /** Settings the Hub did not report: the form shows their defaults. */
  const missing = ref<string[]>([])
  // Raw failures: localized where they are shown, so they follow a language switch.
  const remoteFailure = shallowRef<unknown>(null)
  const remoteSaveFailure = shallowRef<unknown>(null)
  let baseline: TRemote | null = null

  const pick = (values: object | null | undefined) => normalize(readRemoteSettings(values, remoteDefaults).settings)

  async function loadRemote(hubUrl: string): Promise<TRemote | null> {
    remoteState.value = 'unconfigured'
    remoteFailure.value = null
    missing.value = []
    if (!hubUrl) return null
    try {
      const res = await fetchRemote()
      if (res?.reachable && res.settings) {
        missing.value = readRemoteSettings(res.settings, remoteDefaults).missing
        remoteState.value = 'loaded'
        return pick(res.settings)
      }
      if (res?.configured === false) return null
      remoteFailure.value = res?.warning ?? null
    } catch (e) {
      remoteFailure.value = e
    }
    remoteState.value = 'failed'
    return null
  }

  /** The connection is stored by now, so a failure has to say what was not. */
  async function pushRemote(changed: Partial<TRemote>) {
    let failure: unknown
    try {
      const res = await saveRemote(changed)
      if (res?.reachable) {
        baseline = pick({ ...baseline, ...changed, ...res.settings })
        onRemote?.(baseline)
        return
      }
      failure = res?.warning
    } catch (e) {
      if (isSilentError(e)) throw e
      failure = e
    }
    // An empty failure still counts as one.
    remoteSaveFailure.value = failure || new Error()
    // Field errors go to their fields, the rest is the toast of usePluginSettings.
    if (isApiError(failure) && Object.keys(failure.fields).length) throw ui.localizedError(failure)
    throw new Error(`${ui.t('settings.remoteSaveFailedTitle')}: ${remoteSaveFailureText.value}`)
  }

  const api: ApiClient = {
    ...host.api,
    get: (async (path: string) => {
      const local = await host.api.get<{ values: Partial<HubConnection> | null }>(path)
      const hubUrl = urlOf(local?.values)
      const remote = await loadRemote(hubUrl)
      loadedHubUrl.value = hubUrl
      baseline = remote
      if (remote) onRemote?.(remote)
      // Hub settings an earlier version stored in the core are not shown: the Hub has its own.
      const { hub_base_url = '', hub_api_key = '' } = local?.values ?? {}
      return { ...local, values: { hub_base_url, hub_api_key, ...remote } }
    }) as ApiClient['get'],
    put: (async (path: string, body?: unknown) => {
      const values = (body as { values: Values }).values
      remoteSaveFailure.value = null
      let saved: unknown
      try {
        saved = await host.api.put(path, {
          values: { hub_base_url: values.hub_base_url ?? '', hub_api_key: values.hub_api_key ?? '' }
        })
      } catch (e) {
        throw ui.localizedError(e)
      }
      const hubUrl = urlOf(values)
      if (hubUrl !== loadedHubUrl.value) {
        // The form still holds the previous Hub's values: they must not reach the new one. Locked until the read
        // that follows a save has loaded the new Hub's own.
        loadedHubUrl.value = hubUrl
        remoteState.value = 'failed'
        remoteFailure.value = null
      }
      if (remoteState.value === 'loaded' && baseline) {
        const changed = changedSettings(baseline, pick(values), readOnly)
        if (Object.keys(changed).length) await pushRemote(changed)
      }
      return saved
    }) as ApiClient['put']
  }

  const settings = usePluginSettings<Values>({
    pluginKey: host.plugin.key,
    api,
    rules: options.rules as Rules<Values>,
    defaults: { hub_base_url: '', hub_api_key: '', ...remoteDefaults } as unknown as Partial<Values>
  })

  // Edits stay in the form after a failed save; the failure is over once they are gone.
  onScopeDispose(
    watch(settings.dirty, (dirty) => {
      if (!dirty) remoteSaveFailure.value = null
    })
  )

  const remoteLocked = computed(() => remoteState.value !== 'loaded' || urlOf(settings.value()) !== loadedHubUrl.value)
  const reasonOf = (failure: unknown) => ui.errorMessage(failure, ui.t('settings.remoteUnknownReason'))
  const remoteSaveFailureText = computed(() => (remoteSaveFailure.value === null ? '' : reasonOf(remoteSaveFailure.value)))

  return {
    settings,
    remoteState,
    remoteLocked,
    canEditRemote: computed(() => settings.canEdit.value && !remoteLocked.value),
    missing,
    remoteFailureText: computed(() => (remoteState.value === 'failed' ? reasonOf(remoteFailure.value) : '')),
    remoteSaveFailureText
  }
}

export type HubPluginSettings<TRemote extends object = object> = ReturnType<typeof useHubPluginSettings<TRemote>>

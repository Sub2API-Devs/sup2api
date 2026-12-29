<script setup lang="ts">
// Plugin settings (manifest ui.settings.component): the connection to Grok Hub,
// which Sup2API stores, the import of older accounts, and the settings Grok
// Hub owns, which are read from it and written to it.
import { computed, ref, watch } from 'vue'
import { isApiError, isSilentError, type ApiClient } from '@sub2api/host'
import {
  SAlert,
  SButton,
  SHint,
  SInput,
  SSecretInput,
  SSettingRow,
  SSettingsGroup,
  SSettingsPage,
  SSwitch,
  usePluginSettings,
} from '@sub2api/ui'
import GrokLegacySync from './GrokLegacySync.vue'
import {
  errorMessage,
  fetchHubSettings,
  localizedError,
  localizeMessage,
  saveHubSettings,
  testHubConnection,
  useGrokBuildHost,
  type HubRemoteSettings,
  type HubTestResponse,
} from './host'
import { pickRemoteSettings, SETTINGS_DEFAULTS, settingsRules, type GrokBuildSettingsValue } from './settings'

const host = useGrokBuildHost()
const t = host.t

/**
 * Whether the form holds the settings of the hub at `loadedHubUrl`. In every
 * other state it shows defaults, not the hub's values: they are locked and
 * never sent.
 */
const remoteState = ref<'loaded' | 'unconfigured' | 'failed'>('unconfigured')
const loadedHubUrl = ref('')
// Raw failures: localized where they are shown, so they follow a language switch.
const remoteFailure = ref<unknown>(null)
const remoteSaveFailure = ref<unknown>(null)
let loadedRemote = ''

const hubUrlOf = (values: object | null | undefined) => {
  const v = (values as Record<string, unknown> | null | undefined)?.hub_base_url
  return typeof v === 'string' ? v.trim() : ''
}

async function loadRemote(hubUrl: string): Promise<HubRemoteSettings | null> {
  remoteState.value = 'unconfigured'
  remoteFailure.value = null
  if (!hubUrl) return null
  try {
    const res = await fetchHubSettings()
    if (res.reachable && res.settings) {
      remoteState.value = 'loaded'
      return pickRemoteSettings(res.settings)
    }
    if (!res.configured) return null
    remoteFailure.value = res.warning
  } catch (e) {
    remoteFailure.value = e
  }
  remoteState.value = 'failed'
  return null
}

/** The connection is stored by now, so a failure has to say what was not. */
async function saveRemote(remote: HubRemoteSettings) {
  try {
    await saveHubSettings(remote)
    loadedRemote = JSON.stringify(remote)
  } catch (e) {
    if (isSilentError(e)) throw e
    remoteSaveFailure.value = e
    // Field errors go to their fields, the rest is the toast of usePluginSettings.
    if (isApiError(e) && Object.keys(e.fields).length) throw localizedError(e)
    throw new Error(`${t('settings.remoteSaveFailed')}: ${errorMessage(e, t('actionFailed'))}`)
  }
}

const settingsApi: ApiClient = {
  ...host.api,
  get: (async (path: string) => {
    const local = await host.api.get<{ values: Record<string, unknown> | null }>(path)
    const hubUrl = hubUrlOf(local?.values)
    const remote = await loadRemote(hubUrl)
    loadedHubUrl.value = hubUrl
    loadedRemote = JSON.stringify(remote)
    // Settings stored before 0.4.0 are not shown: Grok Hub has its own.
    const { hub_base_url = '', hub_api_key = '' } = local?.values ?? {}
    return { ...local, values: { hub_base_url, hub_api_key, ...remote } }
  }) as ApiClient['get'],
  put: (async (path: string, body?: unknown) => {
    const values = (body as { values: GrokBuildSettingsValue }).values
    remoteSaveFailure.value = null
    let saved: unknown
    try {
      saved = await host.api.put(path, { values: { hub_base_url: values.hub_base_url ?? '', hub_api_key: values.hub_api_key ?? '' } })
    } catch (e) {
      throw localizedError(e)
    }
    const hubUrl = hubUrlOf(values)
    if (hubUrl !== loadedHubUrl.value) {
      // The form still holds the previous hub's values: they must not reach
      // the new one. Locked until the read after a save has loaded its own.
      loadedHubUrl.value = hubUrl
      remoteState.value = 'failed'
      remoteFailure.value = null
    }
    const remote = pickRemoteSettings(values)
    if (remoteState.value === 'loaded' && JSON.stringify(remote) !== loadedRemote) await saveRemote(remote)
    return saved
  }) as ApiClient['put'],
}

const settings = usePluginSettings<GrokBuildSettingsValue>({
  pluginKey: host.plugin.key,
  api: settingsApi,
  rules: settingsRules(t),
  defaults: SETTINGS_DEFAULTS,
})

watch(settings.dirty, (dirty) => {
  if (!dirty) remoteSaveFailure.value = null
})

const hubUrl = computed(() => String(settings.get('hub_base_url') ?? '').trim())
const remoteLocked = computed(() => remoteState.value !== 'loaded' || hubUrl.value !== loadedHubUrl.value)

const testing = ref(false)
const testResult = ref<HubTestResponse | null>(null)
const testFailure = ref<unknown>(null)
const testSummary = computed(() => {
  const r = testResult.value
  if (!r) return ''
  const counts = r.total_accounts === undefined ? '' : ` ${t('settings.testAccounts', { total: r.total_accounts, active: r.active_accounts ?? 0 })}`
  return `${r.normalized_url} — ${localizeMessage(r.message)}${counts}`
})

async function onTest() {
  testResult.value = null
  testFailure.value = null
  if (!(await settings.validate())) return
  testing.value = true
  try {
    // The core lets the plugin reach a saved address only.
    if (settings.dirty.value && settings.canEdit.value && !(await settings.save())) return
    testResult.value = await testHubConnection({
      hub_base_url: hubUrl.value,
      hub_api_key: String(settings.get('hub_api_key') ?? ''),
    })
  } catch (e) {
    testFailure.value = e
  } finally {
    testing.value = false
  }
}

watch(
  () => [settings.get('hub_base_url'), settings.get('hub_api_key')],
  () => {
    if (testing.value) return
    testResult.value = null
    testFailure.value = null
  }
)
</script>

<template>
  <SSettingsPage :settings="settings">
    <SSettingsGroup :title="t('settings.hubGroup')" :description="t('settings.hubGroupHint')">
      <SAlert
        v-if="remoteState === 'failed'"
        tone="warning"
        dense
        class="grok-build-group-alert"
        :title="t('settings.remoteFailed')"
        data-testid="grok-build-settings-remote-warning"
      >
        <span class="grok-build-break">{{ errorMessage(remoteFailure, t('settings.remoteUnknown')) }}</span>
        <template #actions>
          <SButton
            size="sm"
            icon="refresh"
            :disabled="settings.dirty.value || settings.saving.value"
            data-testid="grok-build-settings-remote-retry"
            @click="settings.reload()"
          >
            {{ t('settings.retry') }}
          </SButton>
        </template>
      </SAlert>
      <SSettingRow prop="hub_base_url" :label="t('settings.hubBaseUrl')" :description="t('settings.hubBaseUrlHint')">
        <div class="grok-build-stack">
          <SInput
            v-bind="settings.bind('hub_base_url')"
            mono
            autocomplete="off"
            spellcheck="false"
            placeholder="http://127.0.0.1:18910"
            data-testid="grok-build-settings-hub-base-url"
          />
          <SHint size="xs" data-testid="grok-build-settings-private-hint">{{ t('settings.privateHint') }}</SHint>
        </div>
      </SSettingRow>
      <SSettingRow prop="hub_api_key" :label="t('settings.hubApiKey')" :description="t('settings.hubApiKeyHint')">
        <SSecretInput
          v-bind="settings.bind('hub_api_key')"
          clearable
          placeholder="gkh_adm_..."
          data-testid="grok-build-settings-hub-api-key"
        />
      </SSettingRow>
      <SSettingRow stacked :label="t('settings.test')" :description="t('settings.testHint')">
        <div class="grok-build-stack">
          <div class="grok-build-row">
            <SButton
              size="sm"
              variant="secondary"
              icon="refresh"
              :loading="testing"
              :disabled="!hubUrl || testing"
              data-testid="grok-build-settings-test"
              @click="onTest"
            >
              {{ t('settings.test') }}
            </SButton>
          </div>
          <SAlert v-if="testResult" tone="success" dense data-testid="grok-build-settings-test-ok">
            <span class="grok-build-break">{{ testSummary }}</span>
          </SAlert>
          <SAlert v-if="testFailure" tone="danger" dense data-testid="grok-build-settings-test-error">
            <span class="grok-build-break">{{ errorMessage(testFailure, t('actionFailed')) }}</span>
          </SAlert>
        </div>
      </SSettingRow>
    </SSettingsGroup>

    <GrokLegacySync :disabled="remoteLocked" />

    <SAlert v-if="remoteSaveFailure" tone="danger" dense :title="t('settings.remoteSaveFailed')" data-testid="grok-build-settings-remote-save-error">
      <span class="grok-build-break">{{ errorMessage(remoteSaveFailure, t('actionFailed')) }}</span>
    </SAlert>
    <SAlert v-if="remoteLocked" tone="info" dense data-testid="grok-build-settings-remote-locked">
      {{ t(remoteState === 'loaded' ? 'settings.lockedUrlChanged' : 'settings.lockedNotLoaded') }}
    </SAlert>

    <fieldset class="grok-build-fieldset" :disabled="remoteLocked" data-testid="grok-build-settings-remote">
      <SSettingsGroup :title="t('settings.remoteGroup')" :description="t('settings.remoteGroupHint')">
        <SSettingRow prop="default_base_url" :label="t('settings.defaultBaseUrl')" :description="t('settings.defaultBaseUrlHint')">
          <SInput
            v-bind="settings.bind('default_base_url')"
            mono
            autocomplete="off"
            spellcheck="false"
            placeholder="https://cli-chat-proxy.grok.com/v1"
            data-testid="grok-build-settings-default-base-url"
          />
        </SSettingRow>
        <SSettingRow prop="client_version" :label="t('settings.clientVersion')" :description="t('settings.clientVersionHint')">
          <SInput
            v-bind="settings.bind('client_version')"
            mono
            autocomplete="off"
            spellcheck="false"
            placeholder="1.0.45"
            data-testid="grok-build-settings-client-version"
          />
        </SSettingRow>
        <SSettingRow prop="client_identifier" :label="t('settings.clientIdentifier')" :description="t('settings.clientIdentifierHint')">
          <SInput
            v-bind="settings.bind('client_identifier')"
            mono
            autocomplete="off"
            spellcheck="false"
            placeholder="grok-shell"
            data-testid="grok-build-settings-client-identifier"
          />
        </SSettingRow>
        <SSettingRow prop="user_agent" :label="t('settings.userAgent')" :description="t('settings.userAgentHint')">
          <SInput
            v-bind="settings.bind('user_agent')"
            mono
            autocomplete="off"
            spellcheck="false"
            placeholder="grok-shell/1.0.45 (linux; x86_64)"
            data-testid="grok-build-settings-user-agent"
          />
        </SSettingRow>
        <SSettingRow prop="session_pool_size" :label="t('settings.sessionPoolSize')" :description="t('settings.sessionPoolSizeHint')">
          <SInput
            v-bind="settings.bindNumber('session_pool_size')"
            type="number"
            :min="0"
            :max="64"
            placeholder="4"
            data-testid="grok-build-settings-session-pool-size"
          />
        </SSettingRow>
        <SSettingRow prop="session_ttl_minutes" :label="t('settings.sessionTtlMinutes')" :description="t('settings.sessionTtlMinutesHint')">
          <SInput
            v-bind="settings.bindNumber('session_ttl_minutes')"
            type="number"
            :min="5"
            :max="1440"
            placeholder="240"
            data-testid="grok-build-settings-session-ttl-minutes"
          />
        </SSettingRow>
        <SSettingRow
          prop="proactive_refresh_enabled"
          :label="t('settings.proactiveRefresh')"
          :description="t('settings.proactiveRefreshHint')"
        >
          <SSwitch v-bind="settings.bind('proactive_refresh_enabled')" data-testid="grok-build-settings-proactive-refresh" />
        </SSettingRow>
      </SSettingsGroup>
    </fieldset>
  </SSettingsPage>
</template>

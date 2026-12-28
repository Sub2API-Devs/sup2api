<script setup lang="ts">
// Codex plugin settings (manifest ui.settings.component):
// Group 1 — External Codex Hub service connection (`hub_base_url`, `hub_api_key`, `POST /hub/test`).
// Group 2 — Client emulation & session pools (default `user_agent` / `originator`,
//   session/turn pools, native WebSocket, `ws_max_connections`, telemetry, encrypted rectify).
// Group 3 — Quota & credits automation defaults.
import { computed, onScopeDispose, ref, watch } from 'vue'
import { isApiError, type ApiClient } from '@sub2api/host'
import {
  SAlert,
  SButton,
  SHint,
  SInput,
  SSecretInput,
  SSegmented,
  SSettingRow,
  SSettingsGroup,
  SSettingsPage,
  SSwitch,
  usePluginSettings,
  type SelectOption
} from '@sub2api/ui'
import {
  errorMessage,
  fetchHubRemoteSettings,
  saveHubRemoteSettings,
  testHubConnection,
  useCodexHost,
  type HubTestResponse,
  type ThresholdDir
} from './host'
import {
  DEFAULT_AUTOMATION,
  HEADER_VALUE,
  isValidHubApiKey,
  isValidHubBaseUrl,
  pickRemoteSettings,
  SETTINGS_DEFAULTS,
  SETTINGS_RULES,
  type CodexSettingsValue
} from './settings'
import { formatDays, invalidateAutomation, setAutomationDefaults } from './automation'
import {
  CODEX_CLI_VERSION,
  CODEX_DESKTOP_SUFFIX_VERSION,
  DESKTOP_ORIGINATOR,
  type PresetIdentity
} from './presets/catalog'
import { defaultPresetIdentity } from './presets/selector'
import UserAgentPresetPicker from './UserAgentPresetPicker.vue'

const host = useCodexHost()
const t = host.t

const remoteStatus = ref<{ configured: boolean; reachable: boolean; warning: string }>({
  configured: false,
  reachable: true,
  warning: ''
})
let loadedRemoteBaseline = JSON.stringify(pickRemoteSettings(SETTINGS_DEFAULTS))

const settingsApi: ApiClient = {
  ...(host.api as ApiClient),
  get: (async (path: string) => {
    const localView = await host.api.get<{ values: Record<string, unknown> | null; permission?: string }>(path)
    const mergedValues: Record<string, unknown> = { ...(localView?.values ?? {}) }
    const hubUrl = typeof mergedValues.hub_base_url === 'string' ? mergedValues.hub_base_url.trim() : ''
    if (hubUrl && typeof host.pluginApi?.get === 'function') {
      try {
        const res = await fetchHubRemoteSettings()
        remoteStatus.value = {
          configured: Boolean(res?.configured ?? true),
          reachable: Boolean(res?.reachable),
          warning: res?.warning?.trim() ?? ''
        }
        if (res?.reachable && res.settings) {
          const remote = pickRemoteSettings(res.settings)
          Object.assign(mergedValues, remote)
          setAutomationDefaults({
            auto_reset_enabled: remote.auto_reset_enabled,
            auto_reset_threshold_dir: remote.auto_reset_threshold_dir,
            auto_reset_days: remote.auto_reset_days,
            auto_credits_enabled: remote.auto_credits_enabled
          })
        }
      } catch (e) {
        remoteStatus.value = {
          configured: true,
          reachable: false,
          warning: isApiError(e) ? errorMessage(e, '') : ''
        }
      }
    } else {
      remoteStatus.value = { configured: Boolean(hubUrl), reachable: true, warning: '' }
    }
    loadedRemoteBaseline = JSON.stringify(pickRemoteSettings(mergedValues as CodexSettingsValue))
    return { ...localView, values: mergedValues }
  }) as ApiClient['get'],
  put: (async (path: string, body?: unknown) => {
    const values = ((body as { values?: CodexSettingsValue })?.values ?? {}) as CodexSettingsValue
    const hubBaseUrl = typeof values.hub_base_url === 'string' ? values.hub_base_url : ''
    const hubApiKey = typeof values.hub_api_key === 'string' ? values.hub_api_key : ''
    const putRes = await host.api.put(path, {
      values: { hub_base_url: hubBaseUrl, hub_api_key: hubApiKey }
    })
    const currentRemote = pickRemoteSettings(values)
    if (
      hubBaseUrl.trim() !== '' &&
      JSON.stringify(currentRemote) !== loadedRemoteBaseline &&
      typeof host.pluginApi?.put === 'function'
    ) {
      const remoteRes = await saveHubRemoteSettings(currentRemote)
      if (remoteRes?.reachable && remoteRes.settings) {
        loadedRemoteBaseline = JSON.stringify(pickRemoteSettings(remoteRes.settings))
        remoteStatus.value = {
          configured: Boolean(remoteRes.configured ?? true),
          reachable: true,
          warning: ''
        }
      } else if (remoteRes && !remoteRes.reachable) {
        remoteStatus.value = {
          configured: Boolean(remoteRes.configured ?? true),
          reachable: false,
          warning: remoteRes.warning?.trim() ?? ''
        }
      }
    }
    return putRes
  }) as ApiClient['put']
}

const settings = usePluginSettings<CodexSettingsValue>({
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
      validator: (v) => isValidHubApiKey(v) || t('settings.hubApiKeyInvalid')
    },
    user_agent: { type: 'string', pattern: HEADER_VALUE, message: () => t('agent.invalid') },
    originator: { type: 'string', pattern: HEADER_VALUE, message: () => t('agent.invalid') }
  },
  defaults: SETTINGS_DEFAULTS
})
const releaseOrig = settings.claim('originator', () => t('settings.upstreamIdentity'))
const releaseAutoDir = settings.claim('auto_reset_threshold_dir', () => t('settings.autoResetThreshold'))
onScopeDispose(() => {
  releaseOrig()
  releaseAutoDir()
})

const testingHub = ref(false)
const testResult = ref<HubTestResponse | null>(null)
const testError = ref('')

const hubBaseUrlTrimmed = computed(() => String(settings.get('hub_base_url') ?? '').trim())
const uaValue = computed(() => String(settings.get('user_agent') ?? ''))
const originatorValue = computed(() => String(settings.get('originator') ?? ''))
const identityError = computed(() => settings.error('user_agent') || settings.error('originator'))

type SettingsIdentityMode = 'host' | 'preset'
const identityMode = computed<SettingsIdentityMode>(() =>
  uaValue.value.trim() === '' && originatorValue.value.trim() === '' ? 'host' : 'preset'
)
const identityModeOptions = computed<SelectOption[]>(() => [
  { value: 'host', label: t('settings.modeHost') },
  { value: 'preset', label: t('settings.modePreset') }
])

function onIdentityChange(next: PresetIdentity) {
  settings.set('user_agent', next.userAgent)
  settings.set('originator', next.originator)
}

function onSelectIdentityMode(raw: SelectOption['value']) {
  const nextMode = raw === 'preset' ? 'preset' : 'host'
  if (nextMode === 'host') {
    onIdentityChange({ userAgent: '', originator: '' })
    return
  }
  if (uaValue.value.trim() === '' && originatorValue.value.trim() === '') {
    onIdentityChange(defaultPresetIdentity())
  }
}

const autoResetEnabled = computed(() => Boolean(settings.get('auto_reset_enabled')))
const autoResetDir = computed<ThresholdDir>(() => (settings.get('auto_reset_threshold_dir') === 'lte' ? 'lte' : 'gte'))
const autoResetDaysDisplay = computed(() => {
  const raw = settings.get('auto_reset_days')
  const n = typeof raw === 'number' && Number.isFinite(raw) ? raw : DEFAULT_AUTOMATION.auto_reset_days
  return formatDays(n)
})
const autoResetThresholdError = computed(
  () => settings.error('auto_reset_days') || settings.error('auto_reset_threshold_dir')
)
const thresholdDirOptions = computed<SelectOption[]>(() => [
  { value: 'gte', label: t('automation.dirGte') },
  { value: 'lte', label: t('automation.dirLte') }
])
const autoResetExplainText = computed(() => {
  const base = t(
    autoResetDir.value === 'lte' ? 'settings.autoResetExplainLte' : 'settings.autoResetExplainGte',
    { days: autoResetDaysDisplay.value }
  )
  return autoResetEnabled.value ? base : `${base} ${t('settings.autoResetSavedAsDefault')}`
})

const testSuccessDetail = computed(() => {
  const r = testResult.value
  if (!r) return ''
  const counts =
    typeof r.total_accounts === 'number' && typeof r.active_accounts === 'number'
      ? t('settings.testAccountsSummary', { total: r.total_accounts, active: r.active_accounts })
      : ''
  return `${r.normalized_url} — ${r.message}${counts}`
})

function onSelectAutoResetDir(raw: SelectOption['value']) {
  settings.set('auto_reset_threshold_dir', raw === 'lte' ? 'lte' : 'gte')
}

async function onTestConnection() {
  testResult.value = null
  testError.value = ''
  if (!(await settings.validate())) return
  testingHub.value = true
  try {
    if (settings.dirty.value && settings.canEdit.value) {
      const saved = await settings.save()
      if (!saved) return
    }
    testResult.value = await testHubConnection({
      hub_base_url: String(settings.get('hub_base_url') ?? ''),
      hub_api_key: String(settings.get('hub_api_key') ?? '')
    })
  } catch (e) {
    testError.value = errorMessage(e, t('actionFailed'))
  } finally {
    testingHub.value = false
  }
}

watch(
  () => [settings.get('hub_base_url'), settings.get('hub_api_key')] as const,
  () => {
    if (!testingHub.value) {
      testResult.value = null
      testError.value = ''
    }
  }
)

watch(
  () => settings.saving.value,
  (isSaving, wasSaving) => {
    if (wasSaving && !isSaving && !settings.dirty.value) {
      invalidateAutomation()
      setAutomationDefaults({
        auto_reset_enabled: autoResetEnabled.value,
        auto_reset_threshold_dir: autoResetDir.value,
        auto_reset_days: Number(autoResetDaysDisplay.value),
        auto_credits_enabled: Boolean(settings.get('auto_credits_enabled'))
      })
    }
  }
)
</script>

<template>
  <SSettingsPage :settings="settings">
    <SSettingsGroup :title="t('settings.hubGroup')" :description="t('settings.hubGroupHint')">
      <div
        v-if="remoteStatus.configured && !remoteStatus.reachable && remoteStatus.warning"
        class="cx-group-alert"
      >
        <SAlert
          tone="warning"
          dense
          :title="t('settings.remoteWarningTitle')"
          data-testid="codex-settings-remote-warning"
        >
          <span class="cx-break">{{ remoteStatus.warning }}</span>
        </SAlert>
      </div>
      <SSettingRow prop="hub_base_url" :label="t('settings.hubBaseUrl')" :description="t('settings.hubBaseUrlHint')">
        <div class="cx-auto-threshold">
          <SInput
            v-bind="settings.bind('hub_base_url')"
            mono
            autocomplete="off"
            spellcheck="false"
            placeholder="51.81.184.226:18900"
            data-testid="codex-settings-hub-base-url"
          />
          <SHint size="xs" data-testid="codex-settings-private-ip-hint">{{ t('settings.hubPrivateIpHint') }}</SHint>
        </div>
      </SSettingRow>
      <SSettingRow prop="hub_api_key" :label="t('settings.hubApiKey')" :description="t('settings.hubApiKeyHint')">
        <SSecretInput
          v-bind="settings.bind('hub_api_key')"
          clearable
          placeholder="cxh_adm_..."
          data-testid="codex-settings-hub-api-key"
        />
      </SSettingRow>
      <SSettingRow
        stacked
        :label="t('settings.testConnection')"
        :description="t('settings.testConnectionHint')"
      >
        <div class="cx-auto-threshold">
          <div class="cx-actions">
            <SButton
              size="sm"
              variant="secondary"
              icon="refresh"
              :loading="testingHub"
              :disabled="!hubBaseUrlTrimmed || testingHub"
              data-testid="codex-settings-test-btn"
              @click="onTestConnection"
            >
              {{ t('settings.testConnection') }}
            </SButton>
          </div>
          <SAlert
            v-if="testResult"
            tone="success"
            dense
            :title="t('settings.testSuccessTitle')"
            data-testid="codex-settings-test-ok"
          >
            <span class="cx-break">{{ testSuccessDetail }}</span>
          </SAlert>
          <SAlert
            v-if="testError"
            tone="danger"
            dense
            :title="t('settings.testFailedTitle')"
            data-testid="codex-settings-test-error"
          >
            <span class="cx-break">{{ testError }}</span>
          </SAlert>
        </div>
      </SSettingRow>
    </SSettingsGroup>

    <SSettingsGroup :title="t('settings.clientGroup')" :description="t('settings.clientGroupHint')">
      <SSettingRow
        stacked
        prop="user_agent"
        :label="t('settings.upstreamIdentity')"
        :description="t('settings.upstreamIdentityHint')"
        :error="identityError"
      >
        <div class="cx-settings-ua">
          <div>
            <SSegmented
              :model-value="identityMode"
              :options="identityModeOptions"
              :aria-label="t('settings.upstreamIdentity')"
              :disabled="!settings.canEdit.value"
              size="sm"
              data-testid="codex-settings-ua-mode"
              @update:model-value="onSelectIdentityMode"
            />
          </div>
          <SHint v-if="identityMode === 'host'" size="xs" data-testid="codex-settings-ua-host-hint">
            {{
              t('settings.hostModeHint', {
                version: CODEX_CLI_VERSION,
                desktopVersion: CODEX_DESKTOP_SUFFIX_VERSION,
                originator: DESKTOP_ORIGINATOR
              })
            }}
          </SHint>
          <UserAgentPresetPicker
            v-else
            :user-agent="uaValue"
            :originator="originatorValue"
            :disabled="!settings.canEdit.value"
            testid-prefix="codex-settings-ua"
            @change="onIdentityChange"
          />
        </div>
      </SSettingRow>
      <SSettingRow prop="session_pool_size" :label="t('settings.sessionPoolSize')" :description="t('settings.sessionPoolSizeHint')">
        <SInput
          v-bind="settings.bindNumber('session_pool_size')"
          type="number"
          :min="0"
          :max="64"
          placeholder="4"
          data-testid="codex-settings-session-pool-size"
        />
      </SSettingRow>
      <SSettingRow prop="session_ttl_minutes" :label="t('settings.sessionTtlMinutes')" :description="t('settings.sessionTtlMinutesHint')">
        <SInput
          v-bind="settings.bindNumber('session_ttl_minutes')"
          type="number"
          :min="5"
          :max="1440"
          placeholder="240"
          data-testid="codex-settings-session-ttl-minutes"
        />
      </SSettingRow>
      <SSettingRow prop="turn_pool_size" :label="t('settings.turnPoolSize')" :description="t('settings.turnPoolSizeHint')">
        <SInput
          v-bind="settings.bindNumber('turn_pool_size')"
          type="number"
          :min="0"
          :max="128"
          placeholder="5"
          data-testid="codex-settings-turn-pool-size"
        />
      </SSettingRow>
      <SSettingRow prop="turn_ttl_minutes" :label="t('settings.turnTtlMinutes')" :description="t('settings.turnTtlMinutesHint')">
        <SInput
          v-bind="settings.bindNumber('turn_ttl_minutes')"
          type="number"
          :min="1"
          :max="1440"
          placeholder="10"
          data-testid="codex-settings-turn-ttl-minutes"
        />
      </SSettingRow>
      <SSettingRow
        prop="native_websocket_enabled"
        :label="t('settings.nativeWebSocket')"
        :description="t('settings.nativeWebSocketHint')"
      >
        <SSwitch v-bind="settings.bind('native_websocket_enabled')" data-testid="codex-settings-native-websocket" />
      </SSettingRow>
      <SSettingRow prop="ws_max_connections" :label="t('settings.wsMaxConnections')" :description="t('settings.wsMaxConnectionsHint')">
        <SInput
          v-bind="settings.bindNumber('ws_max_connections')"
          type="number"
          :min="1"
          :max="1024"
          placeholder="8"
          data-testid="codex-settings-ws-max-connections"
        />
      </SSettingRow>
      <SSettingRow prop="telemetry_enabled" :label="t('settings.telemetryEnabled')" :description="t('settings.telemetryEnabledHint')">
        <SSwitch v-bind="settings.bind('telemetry_enabled')" data-testid="codex-settings-telemetry-enabled" />
      </SSettingRow>
      <SSettingRow prop="encrypted_rectify_enabled" :label="t('settings.encryptedRectifyEnabled')" :description="t('settings.encryptedRectifyEnabledHint')">
        <SSwitch v-bind="settings.bind('encrypted_rectify_enabled')" data-testid="codex-settings-encrypted-rectify-enabled" />
      </SSettingRow>
    </SSettingsGroup>

    <SSettingsGroup :title="t('settings.automationGroup')" :description="t('settings.automationGroupHint')">
      <SSettingRow prop="auto_reset_enabled" :label="t('settings.autoResetEnabled')" :description="t('settings.autoResetEnabledHint')">
        <SSwitch v-bind="settings.bind('auto_reset_enabled')" data-testid="codex-settings-auto-reset-enabled" />
      </SSettingRow>
      <SSettingRow
        stacked
        prop="auto_reset_days"
        :label="t('settings.autoResetThreshold')"
        :description="t('settings.autoResetThresholdHint')"
        :error="autoResetThresholdError"
      >
        <div class="cx-auto-threshold" :class="{ 'cx-auto-threshold--dim': !autoResetEnabled }">
          <div class="cx-threshold-row">
            <SSegmented
              :model-value="autoResetDir"
              :options="thresholdDirOptions"
              :aria-label="t('settings.autoResetThreshold')"
              :disabled="!settings.canEdit.value"
              size="sm"
              data-testid="codex-settings-auto-reset-dir"
              @update:model-value="onSelectAutoResetDir"
            />
            <SInput
              v-bind="settings.bindNumber('auto_reset_days')"
              type="number"
              size="sm"
              class="cx-days-input cx-num"
              :min="0"
              :max="7"
              :step="0.5"
              placeholder="3"
              :suffix="t('automation.daysUnit')"
              :disabled="!settings.canEdit.value"
              data-testid="codex-settings-auto-reset-days"
            />
          </div>
          <SHint size="xs" data-testid="codex-settings-auto-reset-hint">{{ autoResetExplainText }}</SHint>
        </div>
      </SSettingRow>
      <SSettingRow prop="auto_credits_enabled" :label="t('settings.autoCreditsEnabled')" :description="t('settings.autoCreditsEnabledHint')">
        <SSwitch v-bind="settings.bind('auto_credits_enabled')" data-testid="codex-settings-auto-credits-enabled" />
      </SSettingRow>
    </SSettingsGroup>
  </SSettingsPage>
</template>

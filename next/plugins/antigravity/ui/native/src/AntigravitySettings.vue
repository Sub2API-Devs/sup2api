<script setup lang="ts">
// Antigravity plugin settings (manifest ui.settings.component = "AntigravitySettings"):
// Group 1 — Antigravity Hub service connection (`hub_base_url`, `hub_api_key`, `POST /hub/test`).
// Group 2 — Remote client & session lifecycle settings (`GET/PUT /hub/settings`).
// Group 3 — Remote egress health, quota reserve gate, and family group protection settings.
import { computed, ref, watch } from 'vue'
import { isApiError, isSilentError, type ApiClient } from '@sub2api/host'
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
  STagInput,
  usePluginSettings,
  type SelectOption
} from '@sub2api/ui'
import {
  errorMessage,
  fetchHubRemoteSettings,
  localizedError,
  localizeMessage,
  saveHubRemoteSettings,
  testHubConnection,
  useAntigravityHost,
  type HubRemoteSettings,
  type HubTestResponse
} from './host'
import {
  HEADER_SAFE_PATTERN,
  isValidHubBaseUrl,
  isValidProxyHostsList,
  isValidSecretKey,
  isValidSessionIdleTimeoutSec,
  isValidSessionRecycleTurns,
  MAX_ACTIVE_SESSIONS_LIMIT,
  MAX_GZIP_REQUEST_MIN_BYTES,
  MAX_SESSION_IDLE_TIMEOUT_SEC,
  MAX_SESSION_RECYCLE_TURNS,
  pickRemoteSettings,
  SETTINGS_DEFAULTS,
  SETTINGS_RULES,
  type AntigravitySettingsValue
} from './settings'

const host = useAntigravityHost()
const t = host.t

type RemoteState = 'loaded' | 'unconfigured' | 'failed'
const remoteState = ref<RemoteState>('unconfigured')
const loadedHubUrl = ref('')
const remoteFailure = ref<unknown>(null)
const remoteSaveFailure = ref<unknown>(null)
let loadedRemoteBaseline = ''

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

async function saveRemote(remote: HubRemoteSettings) {
  let failure: unknown
  try {
    const res = await saveHubRemoteSettings(remote)
    if (res?.reachable) {
      loadedRemoteBaseline = JSON.stringify(remote)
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
    loadedRemoteBaseline = JSON.stringify(remote)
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
    const remote = pickRemoteSettings(values)
    if (remoteState.value === 'loaded' && JSON.stringify(remote) !== loadedRemoteBaseline) {
      await saveRemote(remote)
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
    agy_bin: { type: 'string', pattern: HEADER_SAFE_PATTERN, message: () => t('settings.controlCharsInvalid') },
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

const testingHub = ref(false)
const testResult = ref<HubTestResponse | null>(null)
const testFailure = ref<unknown>(null)
const testError = computed(() => (testFailure.value === null ? '' : errorMessage(testFailure.value, t('actionFailed'))))

const hubBaseUrlTrimmed = computed(() => String(settings.get('hub_base_url') ?? '').trim())
const hubUrlEdited = computed(() => hubBaseUrlTrimmed.value !== loadedHubUrl.value)
const remoteLocked = computed(() => remoteState.value !== 'loaded' || hubUrlEdited.value)
const canEditRemote = computed(() => settings.canEdit.value && !remoteLocked.value)
const remoteFailureText = computed(() => errorMessage(remoteFailure.value, t('settings.remoteUnknownReason')))
const remoteSaveFailureText = computed(() => errorMessage(remoteSaveFailure.value, t('settings.remoteUnknownReason')))

const engineOptions = computed<SelectOption[]>(() => [
  { value: 'auto', label: t('settings.engineAuto') },
  { value: 'utls', label: t('settings.engineUtls') },
  { value: 'acp', label: t('settings.engineAcp') }
])

const personaOptions = computed<SelectOption[]>(() => [
  { value: 'cli', label: t('settings.personaCli') },
  { value: 'hub', label: t('settings.personaHub') }
])

const utlsProfileOptions = computed<SelectOption[]>(() => [
  { value: 'golang', label: t('settings.utlsProfileGolang') },
  { value: 'chrome', label: t('settings.utlsProfileChrome') },
  { value: 'randomized', label: t('settings.utlsProfileRandomized') }
])

const testSuccessDetail = computed(() => {
  const r = testResult.value
  if (!r) return ''
  const counts =
    typeof r.total_accounts === 'number' && typeof r.active_accounts === 'number'
      ? t('settings.testAccountsSummary', { total: r.total_accounts, active: r.active_accounts })
      : ''
  return `${r.normalized_url} — ${localizeMessage(r.message)}${counts}`
})

async function onTestConnection() {
  testResult.value = null
  testFailure.value = null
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
    testFailure.value = e
  } finally {
    testingHub.value = false
  }
}

watch(
  () => [settings.get('hub_base_url'), settings.get('hub_api_key')] as const,
  () => {
    if (!testingHub.value) {
      testResult.value = null
      testFailure.value = null
    }
  }
)
</script>

<template>
  <SSettingsPage :settings="settings">
    <SSettingsGroup :title="t('settings.hubGroup')" :description="t('settings.hubGroupHint')">
      <div v-if="remoteState === 'failed'" class="antigravity-group-alert">
        <SAlert
          tone="warning"
          dense
          :title="t('settings.remoteWarningTitle')"
          data-testid="antigravity-settings-remote-warning"
        >
          <span class="antigravity-break">{{ remoteFailureText }}</span>
          <template #actions>
            <SButton
              size="sm"
              icon="refresh"
              :disabled="settings.dirty.value || settings.saving.value"
              data-testid="antigravity-settings-remote-retry"
              @click="settings.reload()"
            >
              {{ t('settings.remoteRetry') }}
            </SButton>
          </template>
        </SAlert>
      </div>

      <SSettingRow prop="hub_base_url" :label="t('settings.hubBaseUrl')" :description="t('settings.hubBaseUrlHint')">
        <div class="antigravity-field-stack">
          <SInput
            v-bind="settings.bind('hub_base_url')"
            mono
            autocomplete="off"
            spellcheck="false"
            placeholder="http://127.0.0.1:18920"
            data-testid="antigravity-settings-hub-base-url"
          />
          <SHint size="xs" data-testid="antigravity-settings-private-ip-hint">{{ t('settings.hubPrivateIpHint') }}</SHint>
        </div>
      </SSettingRow>

      <SSettingRow prop="hub_api_key" :label="t('settings.hubApiKey')" :description="t('settings.hubApiKeyHint')">
        <SSecretInput
          v-bind="settings.bind('hub_api_key')"
          clearable
          placeholder="agh_adm_..."
          data-testid="antigravity-settings-hub-api-key"
        />
      </SSettingRow>

      <SSettingRow stacked :label="t('settings.testConnection')" :description="t('settings.testConnectionHint')">
        <div class="antigravity-field-stack">
          <div class="antigravity-row">
            <SButton
              size="sm"
              variant="secondary"
              icon="refresh"
              :loading="testingHub"
              :disabled="!hubBaseUrlTrimmed || testingHub"
              data-testid="antigravity-settings-test-btn"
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
            data-testid="antigravity-settings-test-ok"
          >
            <span class="antigravity-break">{{ testSuccessDetail }}</span>
          </SAlert>
          <SAlert
            v-if="testError"
            tone="danger"
            dense
            :title="t('settings.testFailedTitle')"
            data-testid="antigravity-settings-test-error"
          >
            <span class="antigravity-break">{{ testError }}</span>
          </SAlert>
        </div>
      </SSettingRow>
    </SSettingsGroup>

    <SAlert
      v-if="remoteSaveFailure"
      tone="danger"
      dense
      :title="t('settings.remoteSaveFailedTitle')"
      data-testid="antigravity-settings-remote-save-error"
    >
      <span class="antigravity-break">{{ remoteSaveFailureText }}</span>
    </SAlert>
    <SAlert v-if="remoteLocked" tone="info" dense data-testid="antigravity-settings-remote-locked">
      {{ t(remoteState === 'loaded' ? 'settings.lockedUrlChanged' : 'settings.lockedNotLoaded') }}
    </SAlert>

    <fieldset class="antigravity-remote-groups" :disabled="remoteLocked" data-testid="antigravity-settings-remote-groups">
      <SSettingsGroup :title="t('settings.sessionGroup')" :description="t('settings.sessionGroupHint')">
        <SSettingRow prop="upstream_engine" :label="t('settings.upstreamEngine')" :description="t('settings.upstreamEngineHint')">
          <SSegmented
            v-bind="settings.bind('upstream_engine')"
            :options="engineOptions"
            :aria-label="t('settings.upstreamEngine')"
            :disabled="!canEditRemote"
            size="sm"
            data-testid="antigravity-settings-upstream-engine"
          />
        </SSettingRow>

        <SSettingRow prop="agy_bin" :label="t('settings.agyBin')" :description="t('settings.agyBinHint')">
          <SInput
            v-bind="settings.bind('agy_bin')"
            mono
            placeholder="/usr/local/bin/agy"
            data-testid="antigravity-settings-agy-bin"
          />
        </SSettingRow>

        <SSettingRow prop="upstream_base_url" :label="t('settings.upstreamBaseUrl')" :description="t('settings.upstreamBaseUrlHint')">
          <SInput
            v-bind="settings.bind('upstream_base_url')"
            mono
            placeholder="https://daily-cloudcode-pa.googleapis.com"
            data-testid="antigravity-settings-upstream-base-url"
          />
        </SSettingRow>

        <SSettingRow prop="fallback_project_id" :label="t('settings.fallbackProjectId')" :description="t('settings.fallbackProjectIdHint')">
          <SInput
            v-bind="settings.bind('fallback_project_id')"
            mono
            placeholder="bamboo-precept-lgxtn"
            data-testid="antigravity-settings-fallback-project-id"
          />
        </SSettingRow>

        <SSettingRow prop="client_persona" :label="t('settings.clientPersona')" :description="t('settings.clientPersonaHint')">
          <SSegmented
            v-bind="settings.bind('client_persona')"
            :options="personaOptions"
            :aria-label="t('settings.clientPersona')"
            :disabled="!canEditRemote"
            size="sm"
            data-testid="antigravity-settings-client-persona"
          />
        </SSettingRow>

        <SSettingRow prop="client_version" :label="t('settings.clientVersion')" :description="t('settings.clientVersionHint')">
          <SInput
            v-bind="settings.bind('client_version')"
            mono
            placeholder="1.6.0"
            data-testid="antigravity-settings-client-version"
          />
        </SSettingRow>

        <SSettingRow prop="utls_profile" :label="t('settings.utlsProfile')" :description="t('settings.utlsProfileHint')">
          <SSegmented
            v-bind="settings.bind('utls_profile')"
            :options="utlsProfileOptions"
            :aria-label="t('settings.utlsProfile')"
            :disabled="!canEditRemote"
            size="sm"
            data-testid="antigravity-settings-utls-profile"
          />
        </SSettingRow>

        <SSettingRow prop="utls_http2" :label="t('settings.utlsHttp2')" :description="t('settings.utlsHttp2Hint')">
          <SSwitch v-bind="settings.bind('utls_http2')" data-testid="antigravity-settings-utls-http2" />
        </SSettingRow>

        <SSettingRow prop="session_idle_timeout_sec" :label="t('settings.sessionIdleTimeout')" :description="t('settings.sessionIdleTimeoutHint')">
          <SInput
            v-bind="settings.bindNumber('session_idle_timeout_sec')"
            type="number"
            :min="0"
            :max="MAX_SESSION_IDLE_TIMEOUT_SEC"
            placeholder="900"
            data-testid="antigravity-settings-session-idle-timeout"
          />
        </SSettingRow>

        <SSettingRow prop="max_active_sessions" :label="t('settings.maxActiveSessions')" :description="t('settings.maxActiveSessionsHint')">
          <SInput
            v-bind="settings.bindNumber('max_active_sessions')"
            type="number"
            :min="0"
            :max="MAX_ACTIVE_SESSIONS_LIMIT"
            placeholder="0"
            data-testid="antigravity-settings-max-active-sessions"
          />
        </SSettingRow>

        <SSettingRow prop="session_recycle_turns" :label="t('settings.sessionRecycleTurns')" :description="t('settings.sessionRecycleTurnsHint')">
          <SInput
            v-bind="settings.bindNumber('session_recycle_turns')"
            type="number"
            :min="0"
            :max="MAX_SESSION_RECYCLE_TURNS"
            placeholder="250"
            data-testid="antigravity-settings-session-recycle-turns"
          />
        </SSettingRow>

        <SSettingRow prop="normalize_requests" :label="t('settings.normalizeRequests')" :description="t('settings.normalizeRequestsHint')">
          <SSwitch v-bind="settings.bind('normalize_requests')" data-testid="antigravity-settings-normalize-requests" />
        </SSettingRow>

        <SSettingRow prop="strip_billing_headers" :label="t('settings.stripBillingHeaders')" :description="t('settings.stripBillingHeadersHint')">
          <SSwitch v-bind="settings.bind('strip_billing_headers')" data-testid="antigravity-settings-strip-billing-headers" />
        </SSettingRow>

        <SSettingRow prop="gzip_request_min_bytes" :label="t('settings.gzipRequestMinBytes')" :description="t('settings.gzipRequestMinBytesHint')">
          <SInput
            v-bind="settings.bindNumber('gzip_request_min_bytes')"
            type="number"
            :min="0"
            :max="MAX_GZIP_REQUEST_MIN_BYTES"
            placeholder="0"
            data-testid="antigravity-settings-gzip-request-min-bytes"
          />
        </SSettingRow>
      </SSettingsGroup>

      <SSettingsGroup :title="t('settings.protectionGroup')" :description="t('settings.protectionGroupHint')">
        <SSettingRow prop="require_proxy" :label="t('settings.requireProxy')" :description="t('settings.requireProxyHint')">
          <SSwitch v-bind="settings.bind('require_proxy')" data-testid="antigravity-settings-require-proxy" />
        </SSettingRow>

        <SSettingRow prop="verify_egress_on_login" :label="t('settings.verifyEgressOnLogin')" :description="t('settings.verifyEgressOnLoginHint')">
          <SSwitch v-bind="settings.bind('verify_egress_on_login')" data-testid="antigravity-settings-verify-egress-on-login" />
        </SSettingRow>

        <SSettingRow prop="block_datacenter_asn" :label="t('settings.blockDatacenterAsn')" :description="t('settings.blockDatacenterAsnHint')">
          <SSwitch v-bind="settings.bind('block_datacenter_asn')" data-testid="antigravity-settings-block-datacenter-asn" />
        </SSettingRow>

        <SSettingRow prop="block_same_subnet24" :label="t('settings.blockSameSubnet24')" :description="t('settings.blockSameSubnet24Hint')">
          <SSwitch v-bind="settings.bind('block_same_subnet24')" data-testid="antigravity-settings-block-same-subnet24" />
        </SSettingRow>

        <SSettingRow prop="block_tainted_ip" :label="t('settings.blockTaintedIp')" :description="t('settings.blockTaintedIpHint')">
          <SSwitch v-bind="settings.bind('block_tainted_ip')" data-testid="antigravity-settings-block-tainted-ip" />
        </SSettingRow>

        <SSettingRow stacked prop="high_risk_proxy_hosts" :label="t('settings.highRiskProxyHosts')" :description="t('settings.highRiskProxyHostsHint')">
          <STagInput
            v-bind="settings.bind('high_risk_proxy_hosts')"
            :disabled="!canEditRemote"
            :placeholder="t('settings.highRiskProxyHostsPlaceholder')"
            data-testid="antigravity-settings-high-risk-proxy-hosts"
          />
        </SSettingRow>

        <SSettingRow prop="egress_check_url" :label="t('settings.egressCheckUrl')" :description="t('settings.egressCheckUrlHint')">
          <SInput
            v-bind="settings.bind('egress_check_url')"
            mono
            placeholder="https://ipinfo.io/json"
            data-testid="antigravity-settings-egress-check-url"
          />
        </SSettingRow>

        <SSettingRow prop="quota_gate_enabled" :label="t('settings.quotaGateEnabled')" :description="t('settings.quotaGateEnabledHint')">
          <SSwitch v-bind="settings.bind('quota_gate_enabled')" data-testid="antigravity-settings-quota-gate-enabled" />
        </SSettingRow>

        <SSettingRow prop="min_remaining_fraction" :label="t('settings.minRemainingFraction')" :description="t('settings.minRemainingFractionHint')">
          <SInput
            v-bind="settings.bindNumber('min_remaining_fraction')"
            type="number"
            :min="0"
            :max="1"
            :step="0.05"
            placeholder="0"
            data-testid="antigravity-settings-min-remaining-fraction"
          />
        </SSettingRow>

        <SSettingRow prop="block_banned_family_group" :label="t('settings.blockBannedFamilyGroup')" :description="t('settings.blockBannedFamilyGroupHint')">
          <SSwitch v-bind="settings.bind('block_banned_family_group')" data-testid="antigravity-settings-block-banned-family-group" />
        </SSettingRow>
      </SSettingsGroup>
    </fieldset>
  </SSettingsPage>
</template>

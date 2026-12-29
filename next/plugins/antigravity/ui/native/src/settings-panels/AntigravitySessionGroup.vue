<script setup lang="ts">
// Upstream transport, client profile and session settings of the hub.
import { computed } from 'vue'
import { SInput, SSegmented, SSettingRow, SSettingsGroup, SSwitch, type PluginSettingsForm, type SelectOption } from '@sub2api/ui'
import { useAntigravityHost } from '../host'
import {
  MAX_ACTIVE_SESSIONS_LIMIT,
  MAX_GZIP_REQUEST_MIN_BYTES,
  MAX_SESSION_IDLE_TIMEOUT_SEC,
  MAX_SESSION_RECYCLE_TURNS,
  type AntigravitySettingsValue
} from '../settings'

defineProps<{ settings: PluginSettingsForm<AntigravitySettingsValue>; canEdit: boolean }>()
const { t } = useAntigravityHost()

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
</script>

<template>
  <SSettingsGroup :title="t('settings.sessionGroup')" :description="t('settings.sessionGroupHint')">
    <SSettingRow prop="upstream_engine" :label="t('settings.upstreamEngine')" :description="t('settings.upstreamEngineHint')">
      <SSegmented
        v-bind="settings.bind('upstream_engine')"
        :options="engineOptions"
        :aria-label="t('settings.upstreamEngine')"
        :disabled="!canEdit"
        size="sm"
        data-testid="antigravity-settings-upstream-engine"
      />
    </SSettingRow>

    <SSettingRow prop="agy_bin" :label="t('settings.agyBin')" :description="t('settings.agyBinHint')">
      <SInput
        :model-value="settings.get('agy_bin') as string"
        disabled
        mono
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
        :disabled="!canEdit"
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
        :disabled="!canEdit"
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
</template>

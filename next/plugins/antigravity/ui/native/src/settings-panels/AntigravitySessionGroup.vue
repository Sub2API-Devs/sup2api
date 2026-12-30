<script setup lang="ts">
// Client program, session and request settings of the hub.
import { SInput, SSettingRow, SSettingsGroup, SSwitch, type PluginSettingsForm } from '@sub2api/ui'
import { useAntigravityHost } from '../host'
import {
  MAX_ACTIVE_SESSIONS_LIMIT,
  MAX_SESSION_IDLE_TIMEOUT_SEC,
  MAX_SESSION_RECYCLE_TURNS,
  type AntigravitySettingsValue
} from '../settings'

defineProps<{ settings: PluginSettingsForm<AntigravitySettingsValue> }>()
const { t } = useAntigravityHost()
</script>

<template>
  <SSettingsGroup :title="t('settings.sessionGroup')" :description="t('settings.sessionGroupHint')">
    <SSettingRow prop="agy_bin" :label="t('settings.agyBin')" :description="t('settings.agyBinHint')">
      <SInput
        :model-value="settings.get('agy_bin') as string"
        disabled
        mono
        data-testid="antigravity-settings-agy-bin"
      />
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
  </SSettingsGroup>
</template>

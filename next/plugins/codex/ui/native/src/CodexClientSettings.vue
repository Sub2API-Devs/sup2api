<script setup lang="ts">
// Default client identity, session and turn pools, and the upstream connection of Codex Hub.
import { computed } from 'vue'
import {
  SInput,
  SSelect,
  SSettingRow,
  SSettingsGroup,
  SSwitch,
  type PluginSettingsForm
} from '@sub2api/ui'
import { useCodexHost } from './host'
import type { PresetIdentity } from './presets/catalog'
import { TIMEZONE_OPTIONS, type CodexSettingsValue } from './settings'
import UserAgentPresetPicker from './UserAgentPresetPicker.vue'

const props = defineProps<{ settings: PluginSettingsForm<CodexSettingsValue>; canEdit: boolean; hasTimezone: boolean; serverTimezone: string }>()
const { t } = useCodexHost()

const uaValue = computed(() => String(props.settings.get('user_agent') ?? ''))
const originatorValue = computed(() => String(props.settings.get('originator') ?? ''))
const identityError = computed(() => props.settings.error('user_agent') || props.settings.error('originator'))

const timezoneOptions = computed(() => [
  { value: 'server', label: t('settings.timezoneServer', { zone: props.serverTimezone || '—' }) },
  ...TIMEZONE_OPTIONS
])

function onIdentityChange(next: PresetIdentity) {
  props.settings.set('user_agent', next.userAgent)
  props.settings.set('originator', next.originator)
}
</script>

<template>
  <SSettingsGroup :title="t('settings.clientGroup')" :description="t('settings.clientGroupHint')">
    <SSettingRow
      stacked
      prop="user_agent"
      :label="t('settings.upstreamIdentity')"
      :description="t('settings.upstreamIdentityHint')"
      :error="identityError"
    >
      <div class="codex-settings-ua">
        <UserAgentPresetPicker
          :user-agent="uaValue"
          :originator="originatorValue"
          :disabled="!canEdit"
          testid-prefix="codex-settings-ua"
          @change="onIdentityChange"
        />
      </div>
    </SSettingRow>
    <SSettingRow v-if="hasTimezone" prop="timezone" :label="t('timezone.label')" :description="t('settings.timezoneHint')">
      <SSelect
        v-bind="settings.bind('timezone')"
        :options="timezoneOptions"
        searchable
        class="codex-timezone-select"
        data-testid="codex-settings-timezone"
      />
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
    <SSettingRow prop="require_proxy" :label="t('settings.requireProxy')" :description="t('settings.requireProxyHint')">
      <SSwitch v-bind="settings.bind('require_proxy')" data-testid="codex-settings-require-proxy" />
    </SSettingRow>
  </SSettingsGroup>
</template>

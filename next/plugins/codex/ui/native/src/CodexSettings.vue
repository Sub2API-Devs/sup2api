<script setup lang="ts">
// The codex plugin settings (manifest ui.settings.component), shown in the
// plugin's settings tab: the client headers of the accounts that set none of
// their own (GET / PUT /plugins/codex/settings through usePluginSettings).
// The plugin checks them again (ValidateSettings), as an account's own; a
// User-Agent must name Linux there too (linuxUserAgentRule).
import { computed, nextTick, ref } from 'vue'
import { SInput, SSettingRow, SSettingsGroup, SSettingsPage, SSwitch, usePluginSettings } from '@sub2api/ui'
import { useCodexHost } from './host'
import { linuxUserAgentRule, SETTINGS_DEFAULTS, SETTINGS_RULES, type CodexSettingsValue } from './settings'
import { syncPresetOriginator } from './uaPresets'
import UserAgentPresetPicker from './UserAgentPresetPicker.vue'

const host = useCodexHost()
const t = host.t
const rules = { ...SETTINGS_RULES, user_agent: [SETTINGS_RULES.user_agent, linuxUserAgentRule(() => t('agent.notLinux'))].flat() }
const settings = usePluginSettings<CodexSettingsValue>({ pluginKey: host.plugin.key, api: host.api, rules, defaults: SETTINGS_DEFAULTS })
const uaValue = computed(() => String(settings.get('user_agent') ?? ''))
const originatorValue = computed(() => String(settings.get('originator') ?? ''))
const settingsUaInput = ref<{ focus?: () => void; $el?: HTMLElement }>()

function onPresetUpdate(nextUA: string) {
  settings.set('user_agent', nextUA)
}

function focusCustomUA() {
  nextTick(() => {
    if (typeof settingsUaInput.value?.focus === 'function') {
      settingsUaInput.value.focus()
      return
    }
    settingsUaInput.value?.$el?.querySelector?.('input')?.focus()
  })
}

function onOriginatorUpdate(raw: unknown) {
  const nextOrig = String(raw ?? '')
  settings.set('originator', nextOrig)
  const synced = syncPresetOriginator(uaValue.value, nextOrig)
  if (synced !== undefined) {
    settings.set('user_agent', synced)
  }
}
</script>

<template>
  <SSettingsPage :settings="settings">
    <SSettingsGroup>
      <SSettingRow stacked :label="t('settings.uaPreset')" :description="t('settings.uaPresetHint')">
        <div class="cx-settings-ua">
          <UserAgentPresetPicker
            :model-value="uaValue"
            :originator="originatorValue"
            :disabled="!settings.canEdit.value"
            testid-prefix="codex-settings-ua"
            @update:model-value="onPresetUpdate"
            @focus-custom="focusCustomUA"
          />
        </div>
      </SSettingRow>
      <SSettingRow prop="user_agent" :label="t('settings.userAgent')" :description="t('settings.userAgentHint')">
        <SInput ref="settingsUaInput" v-bind="settings.bind('user_agent')" mono autocomplete="off" spellcheck="false" placeholder="codex-tui/0.178.0" data-testid="codex-settings-user-agent" />
      </SSettingRow>
      <SSettingRow prop="originator" :label="t('settings.originator')" :description="t('settings.originatorHint')">
        <SInput
          :model-value="originatorValue"
          mono
          autocomplete="off"
          spellcheck="false"
          placeholder="codex-tui"
          data-testid="codex-settings-originator"
          @update:model-value="onOriginatorUpdate"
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
          :max="64"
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
      <SSettingRow prop="native_websocket" :label="t('settings.nativeWebSocket')" :description="t('settings.nativeWebSocketHint')">
        <SSwitch v-bind="settings.bind('native_websocket')" data-testid="codex-settings-native-websocket" />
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
    </SSettingsGroup>
  </SSettingsPage>
</template>

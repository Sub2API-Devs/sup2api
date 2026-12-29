<script setup lang="ts">
// Antigravity plugin settings (manifest ui.settings.component): the connection to the hub, which the core stores, and
// the hub's own settings.
import { SSettingsPage } from '@sub2api/ui'
import { HubConnectionGroup, HubRemoteGroups, useHubPluginSettings } from '@subhub/plugin-ui'
import { fetchHubRemoteSettings, hubUi, saveHubRemoteSettings, testHubConnection, useAntigravityHost } from './host'
import AntigravityProtectionGroup from './settings-panels/AntigravityProtectionGroup.vue'
import AntigravitySessionGroup from './settings-panels/AntigravitySessionGroup.vue'
import { ANTIGRAVITY_HUB, normalizeRemoteSettings, REMOTE_SETTINGS_DEFAULTS, settingsRules } from './settings'

const { t } = useAntigravityHost()
const form = useHubPluginSettings({
  ui: hubUi,
  remoteDefaults: REMOTE_SETTINGS_DEFAULTS,
  rules: settingsRules(t),
  fetchRemote: fetchHubRemoteSettings,
  saveRemote: saveHubRemoteSettings,
  normalize: normalizeRemoteSettings,
  // The environment of the hub sets it.
  readOnly: ['agy_bin']
})
const { settings, canEditRemote } = form
</script>

<template>
  <SSettingsPage :settings="settings">
    <HubConnectionGroup
      :ui="hubUi"
      :rules="ANTIGRAVITY_HUB"
      :form="form"
      :test="testHubConnection"
      address-placeholder="http://127.0.0.1:18920"
    />
    <HubRemoteGroups :ui="hubUi" :form="form">
      <AntigravitySessionGroup :settings="settings" :can-edit="canEditRemote" />
      <AntigravityProtectionGroup :settings="settings" :can-edit="canEditRemote" />
    </HubRemoteGroups>
  </SSettingsPage>
</template>

<script setup lang="ts">
// Plugin settings (manifest ui.settings.component): the connection to Grok Hub, which Sup2API stores, the import of
// older accounts, and the settings Grok Hub owns.
import { SSettingsPage } from '@sub2api/ui'
import { HubConnectionGroup, HubRemoteGroups, useHubPluginSettings } from '@subhub/plugin-ui'
import GrokLegacySync from './GrokLegacySync.vue'
import GrokRemoteSettings from './GrokRemoteSettings.vue'
import { fetchHubSettings, hubUi, saveHubSettings, testHubConnection, useGrokBuildHost } from './host'
import { GROK_HUB, REMOTE_DEFAULTS, settingsRules } from './settings'

const { t } = useGrokBuildHost()
const form = useHubPluginSettings({
  ui: hubUi,
  remoteDefaults: REMOTE_DEFAULTS,
  rules: settingsRules(t),
  fetchRemote: fetchHubSettings,
  saveRemote: saveHubSettings,
})
const { settings, remoteLocked } = form
</script>

<template>
  <SSettingsPage :settings="settings">
    <HubConnectionGroup
      :ui="hubUi"
      :rules="GROK_HUB"
      :form="form"
      :test="testHubConnection"
      address-placeholder="http://127.0.0.1:18910"
    />
    <GrokLegacySync :disabled="remoteLocked" />
    <HubRemoteGroups :ui="hubUi" :form="form">
      <GrokRemoteSettings :settings="settings" />
    </HubRemoteGroups>
  </SSettingsPage>
</template>

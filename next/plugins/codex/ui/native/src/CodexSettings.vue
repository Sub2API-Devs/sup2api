<script setup lang="ts">
// Codex plugin settings (manifest ui.settings.component): the connection to Codex Hub, which the core stores, and the
// settings Codex Hub owns.
import { computed, onScopeDispose, ref, watch } from 'vue'
import { SSettingsPage } from '@sub2api/ui'
import { HEADER_VALUE, HubConnectionGroup, HubRemoteGroups, useHubPluginSettings } from '@subhub/plugin-ui'
import { clearAutomation, setAutomationDefaults } from './automation'
import CodexAutomationSettings from './CodexAutomationSettings.vue'
import CodexClientSettings from './CodexClientSettings.vue'
import { fetchHubRemoteSettings, hubUi, saveHubRemoteSettings, testHubConnection, useCodexHost } from './host'
import { CODEX_HUB, isTimezone, REMOTE_DEFAULTS, REMOTE_SETTINGS_RULES } from './settings'

const { t } = useCodexHost()
const headerRule = { type: 'string', pattern: HEADER_VALUE, message: () => t('agent.invalid') } as const

/** What the time zone setting 'server' stands for on the Hub. */
const serverTimezone = ref('')

async function fetchRemote() {
  const res = await fetchHubRemoteSettings()
  serverTimezone.value = res?.server_timezone ?? ''
  return res
}

const form = useHubPluginSettings({
  ui: hubUi,
  remoteDefaults: REMOTE_DEFAULTS,
  rules: {
    ...REMOTE_SETTINGS_RULES,
    ...CODEX_HUB.connection(t),
    user_agent: [{ required: true }, headerRule],
    originator: headerRule,
    timezone: { validator: (v) => v === 'server' || isTimezone(v) || t('timezone.invalid') }
  },
  fetchRemote,
  saveRemote: saveHubRemoteSettings,
  onRemote: setAutomationDefaults
})
const { settings, canEditRemote } = form

// A Hub without the time zone setting: not shown, so not listed among the settings shown with a default either.
const hasTimezone = computed(() => !form.missing.value.includes('timezone'))
const shownForm = { ...form, missing: computed(() => form.missing.value.filter((key) => key !== 'timezone')) }

const releaseOriginator = settings.claim('originator', () => t('settings.upstreamIdentity'))
const releaseThreshold = settings.claim('auto_reset_threshold_dir', () => t('settings.autoResetThreshold'))
onScopeDispose(() => {
  releaseOriginator()
  releaseThreshold()
})

// The summaries of the account list hold what the policy was before the save.
watch(settings.saving, (saving, was) => {
  if (!was || saving || settings.dirty.value) return
  clearAutomation()
  if (!form.remoteLocked.value) setAutomationDefaults(settings.value())
})
</script>

<template>
  <SSettingsPage :settings="settings">
    <HubConnectionGroup :ui="hubUi" :rules="CODEX_HUB" :form="form" :test="testHubConnection" address-placeholder="127.0.0.1:18900" />
    <HubRemoteGroups :ui="hubUi" :form="shownForm">
      <CodexClientSettings
        :settings="settings"
        :can-edit="canEditRemote"
        :has-timezone="hasTimezone"
        :server-timezone="serverTimezone"
      />
      <CodexAutomationSettings :settings="settings" :can-edit="canEditRemote" />
    </HubRemoteGroups>
  </SSettingsPage>
</template>

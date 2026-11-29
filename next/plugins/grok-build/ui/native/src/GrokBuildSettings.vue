<script setup lang="ts">
import { SInput, SSettingRow, SSettingsGroup, SSettingsPage, usePluginSettings } from '@sub2api/ui'
import { useGrokBuildHost } from './host'
import { SETTINGS_DEFAULTS, SETTINGS_RULES, type GrokBuildSettingsValue } from './settings'

const host = useGrokBuildHost()
const t = host.t
const settings = usePluginSettings<GrokBuildSettingsValue>({
  pluginKey: host.plugin.key,
  api: host.api,
  rules: SETTINGS_RULES,
  defaults: SETTINGS_DEFAULTS,
})
</script>

<template>
  <SSettingsPage :settings="settings">
    <SSettingsGroup>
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
    </SSettingsGroup>
  </SSettingsPage>
</template>

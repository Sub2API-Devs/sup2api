<script setup lang="ts">
import { SInput, SSettingRow, SSettingsGroup, SSettingsPage, usePluginSettings } from '@sub2api/ui'
import { useGrokBuildHost } from './host'

interface GrokBuildSettingsValue extends Record<string, unknown> {
  base_url: string
  client_version: string
  client_identifier: string
  user_agent: string
}

const host = useGrokBuildHost()
const t = host.t
const settings = usePluginSettings<GrokBuildSettingsValue>({
  pluginKey: host.plugin.key,
  api: host.api,
  rules: {},
  defaults: {
    base_url: '',
    client_version: '',
    client_identifier: '',
    user_agent: '',
  },
})
</script>

<template>
  <SSettingsPage :settings="settings">
    <SSettingsGroup>
      <SSettingRow prop="base_url" :label="t('settings.baseUrl')" :description="t('settings.baseUrlHint')">
        <SInput
          v-bind="settings.bind('base_url')"
          mono
          autocomplete="off"
          placeholder="https://cli-chat-proxy.grok.com/v1"
          data-testid="grok-build-settings-base-url"
        />
      </SSettingRow>
      <SSettingRow prop="client_version" :label="t('settings.clientVersion')" :description="t('settings.clientVersionHint')">
        <SInput
          v-bind="settings.bind('client_version')"
          mono
          autocomplete="off"
          placeholder="1.0.45"
          data-testid="grok-build-settings-client-version"
        />
      </SSettingRow>
      <SSettingRow prop="client_identifier" :label="t('settings.clientIdentifier')" :description="t('settings.clientIdentifierHint')">
        <SInput
          v-bind="settings.bind('client_identifier')"
          mono
          autocomplete="off"
          placeholder="grok-shell"
          data-testid="grok-build-settings-client-identifier"
        />
      </SSettingRow>
      <SSettingRow prop="user_agent" :label="t('settings.userAgent')" :description="t('settings.userAgentHint')">
        <SInput
          v-bind="settings.bind('user_agent')"
          mono
          autocomplete="off"
          placeholder="grok-shell/1.0.45 (linux; x86_64)"
          data-testid="grok-build-settings-user-agent"
        />
      </SSettingRow>
    </SSettingsGroup>
  </SSettingsPage>
</template>

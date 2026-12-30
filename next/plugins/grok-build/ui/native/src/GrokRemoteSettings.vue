<script setup lang="ts">
// The settings Grok Hub owns, for all its accounts.
import { SInput, SSettingRow, SSettingsGroup, SSwitch, type PluginSettingsForm } from '@sub2api/ui'
import { useGrokBuildHost } from './host'
import type { GrokBuildSettingsValue } from './settings'

const { settings } = defineProps<{ settings: PluginSettingsForm<GrokBuildSettingsValue> }>()
const { t } = useGrokBuildHost()
</script>

<template>
  <SSettingsGroup :title="t('settings.remoteGroup')" :description="t('settings.remoteGroupHint')">
    <SSettingRow prop="default_base_url" :label="t('settings.defaultBaseUrl')" :description="t('settings.defaultBaseUrlHint')">
      <SInput
        v-bind="settings.bind('default_base_url')"
        mono
        autocomplete="off"
        spellcheck="false"
        placeholder="https://cli-chat-proxy.grok.com/v1"
        data-testid="grok-build-settings-default-base-url"
      />
    </SSettingRow>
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
    <SSettingRow prop="session_pool_size" :label="t('settings.sessionPoolSize')" :description="t('settings.sessionPoolSizeHint')">
      <SInput
        v-bind="settings.bindNumber('session_pool_size')"
        type="number"
        :min="0"
        :max="64"
        placeholder="4"
        data-testid="grok-build-settings-session-pool-size"
      />
    </SSettingRow>
    <SSettingRow prop="session_ttl_minutes" :label="t('settings.sessionTtlMinutes')" :description="t('settings.sessionTtlMinutesHint')">
      <SInput
        v-bind="settings.bindNumber('session_ttl_minutes')"
        type="number"
        :min="5"
        :max="1440"
        placeholder="240"
        data-testid="grok-build-settings-session-ttl-minutes"
      />
    </SSettingRow>
    <SSettingRow
      prop="proactive_refresh_enabled"
      :label="t('settings.proactiveRefresh')"
      :description="t('settings.proactiveRefreshHint')"
    >
      <SSwitch v-bind="settings.bind('proactive_refresh_enabled')" data-testid="grok-build-settings-proactive-refresh" />
    </SSettingRow>
    <SSettingRow prop="require_proxy" :label="t('settings.requireProxy')" :description="t('settings.requireProxyHint')">
      <SSwitch v-bind="settings.bind('require_proxy')" data-testid="grok-build-settings-require-proxy" />
    </SSettingRow>
    <SSettingRow prop="web_sso_enabled" :label="t('settings.webSso')" :description="t('settings.webSsoHint')">
      <SSwitch v-bind="settings.bind('web_sso_enabled')" data-testid="grok-build-settings-web-sso" />
    </SSettingRow>
  </SSettingsGroup>
</template>

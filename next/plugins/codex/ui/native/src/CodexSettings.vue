<script setup lang="ts">
// The codex plugin settings (manifest ui.settings.component), shown in the
// plugin's settings tab: the client headers of the accounts that set none of
// their own (GET / PUT /plugins/codex/settings through usePluginSettings).
// The plugin checks them again (ValidateSettings), as an account's own.
import { computed, nextTick, ref } from 'vue'
import { SInput, SSettingRow, SSettingsGroup, SSettingsPage, usePluginSettings } from '@sub2api/ui'
import { useCodexHost } from './host'
import { SETTINGS_DEFAULTS, SETTINGS_RULES, type CodexSettingsValue } from './settings'
import { syncPresetOriginator } from './uaPresets'
import UserAgentPresetPicker from './UserAgentPresetPicker.vue'

const host = useCodexHost()
const t = host.t
const settings = usePluginSettings<CodexSettingsValue>({ pluginKey: host.plugin.key, api: host.api, rules: SETTINGS_RULES, defaults: SETTINGS_DEFAULTS })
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
        <SInput ref="settingsUaInput" v-bind="settings.bind('user_agent')" mono autocomplete="off" spellcheck="false" placeholder="codex_cli_rs/0.172.0" data-testid="codex-settings-user-agent" />
      </SSettingRow>
      <SSettingRow prop="originator" :label="t('settings.originator')" :description="t('settings.originatorHint')">
        <SInput
          :model-value="originatorValue"
          mono
          autocomplete="off"
          spellcheck="false"
          placeholder="codex_cli_rs"
          data-testid="codex-settings-originator"
          @update:model-value="onOriginatorUpdate"
        />
      </SSettingRow>
    </SSettingsGroup>
  </SSettingsPage>
</template>

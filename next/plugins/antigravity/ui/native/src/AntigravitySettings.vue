<script setup lang="ts">
// Antigravity plugin settings (manifest ui.settings.component = "AntigravitySettings"): the connection to the hub,
// and the hub's own settings.
import { SAlert, SButton, SSettingsPage } from '@sub2api/ui'
import { useAntigravityHost } from './host'
import AntigravityConnectionGroup from './settings-panels/AntigravityConnectionGroup.vue'
import AntigravityProtectionGroup from './settings-panels/AntigravityProtectionGroup.vue'
import AntigravitySessionGroup from './settings-panels/AntigravitySessionGroup.vue'
import { useAntigravitySettings } from './useAntigravitySettings'

const { t } = useAntigravityHost()
const { settings, remoteState, remoteLocked, canEditRemote, remoteFailureText, remoteSaveFailed, remoteSaveFailureText } =
  useAntigravitySettings()
</script>

<template>
  <SSettingsPage :settings="settings">
    <AntigravityConnectionGroup :settings="settings">
      <div v-if="remoteState === 'failed'" class="antigravity-group-alert">
        <SAlert
          tone="warning"
          dense
          :title="t('settings.remoteWarningTitle')"
          data-testid="antigravity-settings-remote-warning"
        >
          <span class="antigravity-break">{{ remoteFailureText }}</span>
          <template #actions>
            <SButton
              size="sm"
              icon="refresh"
              :disabled="settings.dirty.value || settings.saving.value"
              data-testid="antigravity-settings-remote-retry"
              @click="settings.reload()"
            >
              {{ t('settings.remoteRetry') }}
            </SButton>
          </template>
        </SAlert>
      </div>
    </AntigravityConnectionGroup>

    <SAlert
      v-if="remoteSaveFailed"
      tone="danger"
      dense
      :title="t('settings.remoteSaveFailedTitle')"
      data-testid="antigravity-settings-remote-save-error"
    >
      <span class="antigravity-break">{{ remoteSaveFailureText }}</span>
    </SAlert>
    <SAlert v-if="remoteLocked" tone="info" dense data-testid="antigravity-settings-remote-locked">
      {{ t(remoteState === 'loaded' ? 'settings.lockedUrlChanged' : 'settings.lockedNotLoaded') }}
    </SAlert>

    <fieldset class="antigravity-remote-groups" :disabled="remoteLocked" data-testid="antigravity-settings-remote-groups">
      <AntigravitySessionGroup :settings="settings" :can-edit="canEditRemote" />
      <AntigravityProtectionGroup :settings="settings" :can-edit="canEditRemote" />
    </fieldset>
  </SSettingsPage>
</template>

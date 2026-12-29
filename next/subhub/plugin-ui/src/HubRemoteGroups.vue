<script setup lang="ts">
// The settings the Hub owns (default slot): locked until they were read from the saved address.
import { SAlert } from '@sub2api/ui'
import type { HubUi } from './hubUi'
import type { HubPluginSettings } from './useHubPluginSettings'

const props = defineProps<{ ui: HubUi; form: HubPluginSettings<any> }>()
const t = props.ui.t
</script>

<template>
  <SAlert
    v-if="form.remoteSaveFailureText.value"
    tone="danger"
    dense
    :title="t('settings.remoteSaveFailedTitle')"
    :data-testid="ui.id('settings-remote-save-error')"
  >
    <span :class="ui.cls('break')">{{ form.remoteSaveFailureText.value }}</span>
  </SAlert>
  <SAlert v-if="form.remoteLocked.value" tone="info" dense :data-testid="ui.id('settings-remote-locked')">
    {{ form.remoteState.value === 'loaded' ? t('settings.lockedUrlChanged') : t('settings.lockedNotLoaded') }}
  </SAlert>
  <SAlert v-else-if="form.missing.value.length" tone="warning" dense :data-testid="ui.id('settings-remote-incomplete')">
    {{ t('settings.remoteIncomplete', { fields: form.missing.value.join(', ') }) }}
  </SAlert>
  <fieldset :class="ui.cls('remote-groups')" :disabled="form.remoteLocked.value" :data-testid="ui.id('settings-remote-groups')">
    <slot />
  </fieldset>
</template>

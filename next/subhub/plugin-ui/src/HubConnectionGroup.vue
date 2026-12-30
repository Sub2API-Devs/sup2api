<script setup lang="ts">
// The Hub's address and management key, the test of both, and why the Hub's settings could not be read.
import { computed, ref, shallowRef, watch } from 'vue'
import { SAlert, SButton, SHint, SInput, SSecretInput, SSettingRow, SSettingsGroup } from '@sub2api/ui'
import type { HubRules } from './hubRules'
import type { HubUi } from './hubUi'
import type { HubConnection, HubPluginSettings, HubTestAnswer } from './useHubPluginSettings'

const props = defineProps<{
  ui: HubUi
  rules: HubRules
  form: HubPluginSettings<any>
  test: (connection: HubConnection) => Promise<HubTestAnswer>
  addressPlaceholder: string
}>()

const t = props.ui.t
const settings = props.form.settings
const testing = ref(false)
const result = shallowRef<HubTestAnswer | null>(null)
const failure = shallowRef<unknown>(null)
const failureText = computed(() => (failure.value === null ? '' : props.ui.errorMessage(failure.value, t('actionFailed'))))
const text = (key: keyof HubConnection) => String(settings.get(key) ?? '')

const resultText = computed(() => {
  const r = result.value
  if (!r) return ''
  const counts =
    r.total_accounts === undefined
      ? ''
      : t('settings.testAccountsSummary', { total: r.total_accounts, active: r.active_accounts ?? 0 })
  return `${r.normalized_url} — ${props.ui.localizeMessage(r.message)}${counts}`
})

function clear() {
  result.value = null
  failure.value = null
}

async function onTest() {
  clear()
  if (!(await settings.validate())) return
  testing.value = true
  try {
    // The core lets the plugin reach a saved address only.
    if (settings.dirty.value && settings.canEdit.value && !(await settings.save())) return
    result.value = await props.test({ hub_base_url: text('hub_base_url'), hub_api_key: text('hub_api_key') })
  } catch (e) {
    failure.value = e
  } finally {
    testing.value = false
  }
}

watch(
  () => [text('hub_base_url'), text('hub_api_key')],
  () => {
    if (!testing.value) clear()
  }
)
</script>

<template>
  <SSettingsGroup :title="t('settings.hubGroup')" :description="t('settings.hubGroupHint')">
    <div v-if="form.remoteFailureText.value" :class="ui.cls('group-alert')">
      <SAlert tone="warning" dense :title="t('settings.remoteWarningTitle')" :data-testid="ui.id('settings-remote-warning')">
        <span :class="ui.cls('break')">{{ form.remoteFailureText.value }}</span>
        <template #actions>
          <SButton
            size="sm"
            icon="refresh"
            :disabled="settings.dirty.value || settings.saving.value"
            :data-testid="ui.id('settings-remote-retry')"
            @click="settings.reload()"
          >
            {{ t('settings.remoteRetry') }}
          </SButton>
        </template>
      </SAlert>
    </div>

    <SSettingRow prop="hub_base_url" :label="t('settings.hubBaseUrl')" :description="t('settings.hubBaseUrlHint')">
      <div :class="ui.cls('field-stack')">
        <SInput
          v-bind="settings.bind('hub_base_url')"
          mono
          autocomplete="off"
          spellcheck="false"
          :placeholder="addressPlaceholder"
          :data-testid="ui.id('settings-hub-base-url')"
        />
        <SHint size="xs" :data-testid="ui.id('settings-private-ip-hint')">{{ t('settings.hubPrivateIpHint') }}</SHint>
      </div>
    </SSettingRow>

    <SSettingRow prop="hub_api_key" :label="t('settings.hubApiKey')" :description="t('settings.hubApiKeyHint')">
      <SSecretInput
        v-bind="settings.bind('hub_api_key')"
        clearable
        :placeholder="`${rules.adminPrefix}...`"
        :data-testid="ui.id('settings-hub-api-key')"
      />
    </SSettingRow>

    <SSettingRow stacked :label="t('settings.testConnection')" :description="t('settings.testConnectionHint')">
      <div :class="ui.cls('field-stack')">
        <div :class="ui.cls('row')">
          <SButton
            size="sm"
            variant="secondary"
            icon="refresh"
            :loading="testing"
            :disabled="!text('hub_base_url').trim() || testing"
            :data-testid="ui.id('settings-test-btn')"
            @click="onTest"
          >
            {{ t('settings.testConnection') }}
          </SButton>
        </div>
        <SAlert v-if="result" tone="success" dense :title="t('settings.testSuccessTitle')" :data-testid="ui.id('settings-test-ok')">
          <span :class="ui.cls('break')">{{ resultText }}</span>
        </SAlert>
        <SAlert v-if="failureText" tone="danger" dense :title="t('settings.testFailedTitle')" :data-testid="ui.id('settings-test-error')">
          <span :class="ui.cls('break')">{{ failureText }}</span>
        </SAlert>
      </div>
    </SSettingRow>
  </SSettingsGroup>
</template>

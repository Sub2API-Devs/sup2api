<script setup lang="ts">
// The hub's address and management key, and the test of both. The default slot is for what is wrong with them.
import { computed, ref, watch } from 'vue'
import { SAlert, SButton, SHint, SInput, SSecretInput, SSettingRow, SSettingsGroup, type PluginSettingsForm } from '@sub2api/ui'
import { errorMessage, localizeMessage, testHubConnection, useAntigravityHost, type HubTestResponse } from '../host'
import type { AntigravitySettingsValue } from '../settings'

const props = defineProps<{ settings: PluginSettingsForm<AntigravitySettingsValue> }>()
const { t } = useAntigravityHost()

const testingHub = ref(false)
const testResult = ref<HubTestResponse | null>(null)
const testFailure = ref<unknown>(null)
const testError = computed(() => (testFailure.value === null ? '' : errorMessage(testFailure.value, t('actionFailed'))))

const hubBaseUrlTrimmed = computed(() => String(props.settings.get('hub_base_url') ?? '').trim())

const testSuccessDetail = computed(() => {
  const r = testResult.value
  if (!r) return ''
  const counts =
    typeof r.total_accounts === 'number' && typeof r.active_accounts === 'number'
      ? t('settings.testAccountsSummary', { total: r.total_accounts, active: r.active_accounts })
      : ''
  return `${r.normalized_url} — ${localizeMessage(r.message)}${counts}`
})

async function onTestConnection() {
  testResult.value = null
  testFailure.value = null
  if (!(await props.settings.validate())) return
  testingHub.value = true
  try {
    if (props.settings.dirty.value && props.settings.canEdit.value) {
      const saved = await props.settings.save()
      if (!saved) return
    }
    testResult.value = await testHubConnection({
      hub_base_url: String(props.settings.get('hub_base_url') ?? ''),
      hub_api_key: String(props.settings.get('hub_api_key') ?? '')
    })
  } catch (e) {
    testFailure.value = e
  } finally {
    testingHub.value = false
  }
}

watch(
  () => [props.settings.get('hub_base_url'), props.settings.get('hub_api_key')] as const,
  () => {
    if (!testingHub.value) {
      testResult.value = null
      testFailure.value = null
    }
  }
)
</script>

<template>
  <SSettingsGroup :title="t('settings.hubGroup')" :description="t('settings.hubGroupHint')">
    <slot />

    <SSettingRow prop="hub_base_url" :label="t('settings.hubBaseUrl')" :description="t('settings.hubBaseUrlHint')">
      <div class="antigravity-field-stack">
        <SInput
          v-bind="settings.bind('hub_base_url')"
          mono
          autocomplete="off"
          spellcheck="false"
          placeholder="http://127.0.0.1:18920"
          data-testid="antigravity-settings-hub-base-url"
        />
        <SHint size="xs" data-testid="antigravity-settings-private-ip-hint">{{ t('settings.hubPrivateIpHint') }}</SHint>
      </div>
    </SSettingRow>

    <SSettingRow prop="hub_api_key" :label="t('settings.hubApiKey')" :description="t('settings.hubApiKeyHint')">
      <SSecretInput
        v-bind="settings.bind('hub_api_key')"
        clearable
        placeholder="agh_adm_..."
        data-testid="antigravity-settings-hub-api-key"
      />
    </SSettingRow>

    <SSettingRow stacked :label="t('settings.testConnection')" :description="t('settings.testConnectionHint')">
      <div class="antigravity-field-stack">
        <div class="antigravity-row">
          <SButton
            size="sm"
            variant="secondary"
            icon="refresh"
            :loading="testingHub"
            :disabled="!hubBaseUrlTrimmed || testingHub"
            data-testid="antigravity-settings-test-btn"
            @click="onTestConnection"
          >
            {{ t('settings.testConnection') }}
          </SButton>
        </div>
        <SAlert
          v-if="testResult"
          tone="success"
          dense
          :title="t('settings.testSuccessTitle')"
          data-testid="antigravity-settings-test-ok"
        >
          <span class="antigravity-break">{{ testSuccessDetail }}</span>
        </SAlert>
        <SAlert
          v-if="testError"
          tone="danger"
          dense
          :title="t('settings.testFailedTitle')"
          data-testid="antigravity-settings-test-error"
        >
          <span class="antigravity-break">{{ testError }}</span>
        </SAlert>
      </div>
    </SSettingRow>
  </SSettingsGroup>
</template>

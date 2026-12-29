<script setup lang="ts">
// What Codex Hub does by default once an account's quota is used up: reset credits and Credits.
import { computed } from 'vue'
import {
  SHint,
  SInput,
  SSegmented,
  SSettingRow,
  SSettingsGroup,
  SSwitch,
  type PluginSettingsForm,
  type SelectOption
} from '@sub2api/ui'
import { formatDays } from './automation'
import { useCodexHost, type ThresholdDir } from './host'
import { DEFAULT_AUTOMATION, type CodexSettingsValue } from './settings'

const props = defineProps<{ settings: PluginSettingsForm<CodexSettingsValue>; canEdit: boolean }>()
const { t } = useCodexHost()

const autoResetEnabled = computed(() => Boolean(props.settings.get('auto_reset_enabled')))
const autoResetDir = computed<ThresholdDir>(() => (props.settings.get('auto_reset_threshold_dir') === 'lte' ? 'lte' : 'gte'))
const autoResetDaysDisplay = computed(() => {
  const raw = props.settings.get('auto_reset_days')
  const n = typeof raw === 'number' && Number.isFinite(raw) ? raw : DEFAULT_AUTOMATION.auto_reset_days
  return formatDays(n)
})
const autoResetThresholdError = computed(
  () => props.settings.error('auto_reset_days') || props.settings.error('auto_reset_threshold_dir')
)
const thresholdDirOptions = computed<SelectOption[]>(() => [
  { value: 'gte', label: t('automation.dirGte') },
  { value: 'lte', label: t('automation.dirLte') }
])
const autoResetExplainText = computed(() => {
  const base = t(
    autoResetDir.value === 'lte' ? 'settings.autoResetExplainLte' : 'settings.autoResetExplainGte',
    { days: autoResetDaysDisplay.value }
  )
  return autoResetEnabled.value ? base : `${base} ${t('settings.autoResetSavedAsDefault')}`
})

function onSelectAutoResetDir(raw: SelectOption['value']) {
  props.settings.set('auto_reset_threshold_dir', raw === 'lte' ? 'lte' : 'gte')
}
</script>

<template>
  <SSettingsGroup :title="t('settings.automationGroup')" :description="t('settings.automationGroupHint')">
    <SSettingRow prop="auto_reset_enabled" :label="t('settings.autoResetEnabled')" :description="t('settings.autoResetEnabledHint')">
      <SSwitch v-bind="settings.bind('auto_reset_enabled')" data-testid="codex-settings-auto-reset-enabled" />
    </SSettingRow>
    <SSettingRow
      stacked
      prop="auto_reset_days"
      :label="t('settings.autoResetThreshold')"
      :description="t('settings.autoResetThresholdHint')"
      :error="autoResetThresholdError"
    >
      <div class="codex-field-stack" :class="{ 'codex-field-stack--dim': !autoResetEnabled }">
        <div class="codex-threshold-row">
          <SSegmented
            :model-value="autoResetDir"
            :options="thresholdDirOptions"
            :aria-label="t('settings.autoResetThreshold')"
            :disabled="!canEdit"
            size="sm"
            data-testid="codex-settings-auto-reset-dir"
            @update:model-value="onSelectAutoResetDir"
          />
          <SInput
            v-bind="settings.bindNumber('auto_reset_days')"
            type="number"
            size="sm"
            class="codex-days-input codex-num"
            :min="0"
            :max="7"
            :step="0.5"
            placeholder="3"
            :suffix="t('automation.daysUnit')"
            :disabled="!canEdit"
            data-testid="codex-settings-auto-reset-days"
          />
        </div>
        <SHint size="xs" data-testid="codex-settings-auto-reset-hint">{{ autoResetExplainText }}</SHint>
      </div>
    </SSettingRow>
    <SSettingRow prop="auto_credits_enabled" :label="t('settings.autoCreditsEnabled')" :description="t('settings.autoCreditsEnabledHint')">
      <SSwitch v-bind="settings.bind('auto_credits_enabled')" data-testid="codex-settings-auto-credits-enabled" />
    </SSettingRow>
  </SSettingsGroup>
</template>

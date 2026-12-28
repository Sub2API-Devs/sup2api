<script setup lang="ts">
// Per-account quota & Credits automation overrides panel extracted from CodexAuthForm.vue.
import { computed, onScopeDispose, ref, watch } from 'vue'
import {
  SAlert,
  SBadge,
  SField,
  SHint,
  SInput,
  SSegmented,
  useCredentialForm,
  type SelectOption
} from '@sub2api/ui'
import {
  fetchAutomationDefaults,
  summarizeAutomation,
  useCodexHost,
  type AutoMode,
  type AutomationDefaults,
  type CreditsSnapshot,
  type ThresholdDir
} from './host'
import { AUTOMATION_FIELDS } from './flow'
import {
  autoCreditsFormHint,
  automationOf,
  autoResetFormHint,
  cachedAutomationDefaults,
  creditsSnapshotText,
  formatDays,
  resolveEffectivePolicy,
  setAccountAutomation,
  setAutomationDefaults
} from './automation'

type CredentialFormHandle = ReturnType<typeof useCredentialForm>

const props = defineProps<{
  accountId?: number
  modelValue: Record<string, unknown>
  form: CredentialFormHandle
  remoteCredits?: CreditsSnapshot | null
}>()

const emit = defineEmits<{
  (e: 'patch-model', patch: (cur: Record<string, unknown>) => Record<string, unknown>): void
}>()

const host = useCodexHost()
const t = host.t

const releaseAuto = AUTOMATION_FIELDS.map((k) => props.form.claim(k, () => t('automation.panelTitle')))
onScopeDispose(() => {
  for (const r of releaseAuto) r()
})

const automationDefaults = ref<AutomationDefaults>(cachedAutomationDefaults())
const accountCredits = ref<CreditsSnapshot | null>(null)
const effectiveCredits = computed<CreditsSnapshot | null>(() => {
  const rem = props.remoteCredits ?? null
  const local = accountCredits.value
  if (rem && local) return rem.updated_at >= local.updated_at ? rem : local
  return rem ?? local
})

async function loadAccountAutomation(id: number | undefined) {
  accountCredits.value = id ? (automationOf(id)?.credits ?? null) : null
  if (host.can?.('codex:view') !== true) return
  if (!id) {
    try {
      const d = await fetchAutomationDefaults()
      if (d) {
        setAutomationDefaults(d)
        automationDefaults.value = cachedAutomationDefaults()
      }
    } catch {
      // Silent fallback to built-in / cached defaults.
    }
    return
  }
  try {
    const res = await summarizeAutomation([id], false)
    if (res?.defaults) {
      setAutomationDefaults(res.defaults)
      automationDefaults.value = cachedAutomationDefaults()
    }
    const summary = res?.accounts?.[String(id)]
    if (summary) setAccountAutomation(id, summary)
    if (props.accountId === id) accountCredits.value = summary?.credits ?? null
  } catch {
    // Silent fallback when summary cache is unreachable.
  }
}

watch(
  () => props.accountId,
  (id) => {
    void loadAccountAutomation(id)
  },
  { immediate: true }
)

const effectivePolicy = computed(() => resolveEffectivePolicy(props.modelValue, automationDefaults.value))
const autoModeOptions = computed<SelectOption[]>(() => [
  { value: 'inherit', label: t('automation.modeInherit') },
  { value: 'on', label: t('automation.modeOn') },
  { value: 'off', label: t('automation.modeOff') }
])
const thresholdDirOptions = computed<SelectOption[]>(() => [
  { value: 'gte', label: t('automation.dirGte') },
  { value: 'lte', label: t('automation.dirLte') }
])
const autoResetDaysInput = computed<string | number | null>(() => {
  const raw = props.modelValue.auto_reset_days
  return raw === undefined || raw === null || raw === '' ? null : (raw as string | number)
})
const autoResetDaysPlaceholder = computed(() =>
  t('automation.daysPlaceholder', { days: formatDays(automationDefaults.value.auto_reset_days) })
)
const autoResetHintText = computed(() => autoResetFormHint(t, effectivePolicy.value))
const autoCreditsHintText = computed(() => autoCreditsFormHint(t, effectivePolicy.value, effectiveCredits.value))
const automationError = computed(
  () =>
    props.form.error('auto_reset_mode') ||
    props.form.error('auto_reset_threshold_dir') ||
    (effectivePolicy.value.auto_reset_mode !== 'on' ? props.form.error('auto_reset_days') : undefined) ||
    props.form.error('auto_credits_mode')
)

function onSelectAutoResetMode(raw: SelectOption['value']) {
  const mode: AutoMode = raw === 'on' || raw === 'off' ? raw : 'inherit'
  emit('patch-model', (cur) => {
    const next: Record<string, unknown> = { ...cur, auto_reset_mode: mode }
    if (mode !== 'on') {
      delete next.auto_reset_threshold_dir
      delete next.auto_reset_days
    }
    return next
  })
  props.form.clearValidate(['auto_reset_mode', 'auto_reset_threshold_dir', 'auto_reset_days'])
}

function onSelectAutoResetDir(raw: SelectOption['value']) {
  const dir: ThresholdDir = raw === 'lte' ? 'lte' : 'gte'
  emit('patch-model', (cur) => ({
    ...cur,
    auto_reset_mode: 'on',
    auto_reset_threshold_dir: dir
  }))
  props.form.clearValidate('auto_reset_threshold_dir')
}

function onUpdateAutoResetDays(raw: string | number | FileList | null) {
  const isEmpty = raw === null || raw === undefined || raw === '' || (typeof raw === 'string' && !raw.trim())
  emit('patch-model', (cur) => {
    const next: Record<string, unknown> = { ...cur, auto_reset_mode: 'on' }
    if (isEmpty) {
      delete next.auto_reset_days
    } else {
      next.auto_reset_days = typeof raw === 'number' ? raw : Number(raw)
    }
    return next
  })
  if (isEmpty) {
    props.form.clearValidate('auto_reset_days')
  }
}

function onSelectAutoCreditsMode(raw: SelectOption['value']) {
  const mode: AutoMode = raw === 'on' || raw === 'off' ? raw : 'inherit'
  emit('patch-model', (cur) => ({
    ...cur,
    auto_credits_mode: mode
  }))
  props.form.clearValidate('auto_credits_mode')
}
</script>

<template>
  <div class="cx-panel" data-testid="codex-automation">
    <div class="cx-panel-head cx-panel-head--between">
      <span class="cx-title">{{ t('automation.panelTitle') }}</span>
      <SBadge v-if="effectiveCredits" size="xs" tone="gray" class="cx-num" data-testid="codex-auto-credits-snapshot">
        {{ creditsSnapshotText(t, effectiveCredits) }}
      </SBadge>
    </div>

    <div class="cx-auto-block">
      <div class="cx-panel-head cx-panel-head--between">
        <span class="cx-auto-label">{{ t('automation.autoResetTitle') }}</span>
        <SSegmented
          :model-value="effectivePolicy.auto_reset_mode"
          :options="autoModeOptions"
          :aria-label="t('automation.autoResetTitle')"
          size="sm"
          data-testid="codex-auto-reset-mode"
          @update:model-value="onSelectAutoResetMode"
        />
      </div>

      <SField v-if="effectivePolicy.auto_reset_mode === 'on'" prop="auto_reset_days" size="sm">
        <div class="cx-threshold-row">
          <SSegmented
            :model-value="effectivePolicy.effective_threshold_dir"
            :options="thresholdDirOptions"
            :aria-label="t('settings.autoResetThreshold')"
            size="sm"
            data-testid="codex-auto-reset-dir"
            @update:model-value="onSelectAutoResetDir"
          />
          <SInput
            :model-value="autoResetDaysInput"
            type="number"
            size="sm"
            class="cx-days-input cx-num"
            :min="0"
            :max="7"
            :step="0.5"
            :placeholder="autoResetDaysPlaceholder"
            :suffix="t('automation.daysUnit')"
            data-testid="codex-auto-reset-days"
            @update:model-value="onUpdateAutoResetDays"
          />
        </div>
      </SField>

      <SHint size="xs" data-testid="codex-auto-reset-hint">{{ autoResetHintText }}</SHint>
    </div>

    <div class="cx-divider" />

    <div class="cx-auto-block">
      <div class="cx-panel-head cx-panel-head--between">
        <span class="cx-auto-label">{{ t('automation.autoCreditsTitle') }}</span>
        <SSegmented
          :model-value="effectivePolicy.auto_credits_mode"
          :options="autoModeOptions"
          :aria-label="t('automation.autoCreditsTitle')"
          size="sm"
          data-testid="codex-auto-credits-mode"
          @update:model-value="onSelectAutoCreditsMode"
        />
      </div>

      <SHint size="xs" data-testid="codex-auto-credits-hint">{{ autoCreditsHintText }}</SHint>
    </div>

    <SAlert v-if="automationError" tone="danger" dense data-testid="codex-automation-error">{{ automationError }}</SAlert>
  </div>
</template>

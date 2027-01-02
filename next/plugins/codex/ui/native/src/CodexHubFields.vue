<script setup lang="ts">
// Time zone and online session of one account. Only Codex Hub stores them, so the form holds a value only after the
// operator picked one; a setting the Hub does not report (an older version) is not shown.
import { computed, onScopeDispose, ref, watch } from 'vue'
import { SAlert, SField, SHint, SSegmented, SSelect, type SelectOption, type useCredentialForm } from '@sub2api/ui'
import { HUB_ONLY_FIELDS, type HubOnlyField } from './credentials'
import { fetchHubRemoteSettings, useCodexHost, type RemoteAccountView } from './host'
import { isTimezone, TIMEZONE_OPTIONS } from './settings'
import type { ModelPatch } from './useCodexRemoteAccount'

const props = defineProps<{
  creating: boolean
  modelValue: Record<string, unknown>
  form: ReturnType<typeof useCredentialForm>
  remote: RemoteAccountView | null
  /** The account could not be read: what it has is unknown, but can be set. */
  remoteFailed: boolean
}>()
const emit = defineEmits<{ (e: 'patch-model', patch: ModelPatch): void }>()

const host = useCodexHost()
const t = host.t

const releases = [props.form.claim('timezone', () => t('timezone.label')), props.form.claim('telemetry_mode', () => t('settings.telemetryEnabled'))]
onScopeDispose(() => releases.forEach((release) => release()))

/** Whether the Hub has these settings for an account it does not have yet: it got the time zone last. */
const hubHasFields = ref(false)
async function askHub() {
  if (!host.can('codex:view')) return
  try {
    hubHasFields.value = (await fetchHubRemoteSettings())?.settings?.timezone !== undefined
  } catch {
    // Unknown: the settings stay hidden, and the account gets the defaults of the Hub.
  }
}
watch(() => props.creating, (creating) => creating && void askHub(), { immediate: true })

function shows(field: HubOnlyField): boolean {
  if (props.creating) return hubHasFields.value
  return props.remote ? props.remote[field] !== undefined : props.remoteFailed
}
const shown = computed(() => HUB_ONLY_FIELDS.filter(shows))

const valueOf = (field: HubOnlyField) => (props.modelValue[field] ?? props.remote?.[field]) as string | undefined

/** Holds a pick in the form, unless it is what the Hub has. */
function pick(field: HubOnlyField, value: string) {
  emit('patch-model', ({ [field]: _, ...rest }) => (value === props.remote?.[field] ? rest : { ...rest, [field]: value }))
  props.form.clearValidate(field)
}

const timezone = computed(() => valueOf('timezone'))
const timezoneMode = computed(() =>
  timezone.value === undefined || timezone.value === 'proxy' || timezone.value === 'global' ? timezone.value : 'fixed'
)
const timezoneModes = computed<SelectOption[]>(() => [
  { value: 'proxy', label: t('timezone.proxy') },
  { value: 'global', label: t('agent.modeGlobal') },
  { value: 'fixed', label: t('timezone.fixed') }
])
const lookupPending = computed(() => Boolean(props.remote?.has_proxy) && !props.remote?.proxy_timezone)

function pickTimezoneMode(mode: unknown) {
  const stored = props.remote?.timezone
  pick('timezone', mode === 'fixed' ? (isTimezone(stored) ? String(stored) : '') : String(mode))
}

const sessionModes = computed<SelectOption[]>(() => [
  { value: 'inherit', label: t('agent.modeGlobal') },
  { value: 'on', label: t('automation.modeOn') },
  { value: 'off', label: t('automation.modeOff') }
])
</script>

<template>
  <div v-if="shown.length" class="codex-panel" data-testid="codex-hub-fields">
    <div v-if="shown.includes('timezone')" class="codex-auto-block" data-testid="codex-timezone">
      <div class="codex-between">
        <span class="codex-auto-label">{{ t('timezone.label') }}</span>
        <SSegmented
          :model-value="timezoneMode"
          :options="timezoneModes"
          :aria-label="t('timezone.label')"
          size="sm"
          class="codex-wrap"
          data-testid="codex-timezone-mode"
          @update:model-value="pickTimezoneMode"
        />
      </div>
      <SField v-if="timezoneMode === 'fixed'" prop="timezone" size="sm">
        <SSelect
          :model-value="timezone"
          :options="TIMEZONE_OPTIONS"
          :placeholder="t('timezone.placeholder')"
          :aria-label="t('timezone.label')"
          searchable
          clearable
          data-testid="codex-timezone-select"
          @update:model-value="pick('timezone', String($event ?? ''))"
        />
      </SField>
      <SAlert v-else-if="form.error('timezone')" tone="danger" dense>{{ form.error('timezone') }}</SAlert>
      <SHint v-if="remote?.effective_timezone" size="xs" data-testid="codex-timezone-current">
        {{ t('timezone.current', { zone: remote.effective_timezone }) }}
      </SHint>
      <SHint v-if="timezoneMode === 'proxy'" size="xs">{{ t('timezone.proxyHint') }}</SHint>
      <SHint v-else-if="timezoneMode === 'global'" size="xs">{{ t('timezone.globalHint') }}</SHint>
      <SAlert v-if="timezoneMode === 'proxy' && lookupPending" tone="warning" dense data-testid="codex-timezone-pending">
        {{ t('timezone.pending') }}
      </SAlert>
    </div>

    <div v-if="shown.length > 1" class="codex-divider" />

    <div v-if="shown.includes('telemetry_mode')" class="codex-auto-block" data-testid="codex-session">
      <div class="codex-between">
        <span class="codex-auto-label">{{ t('settings.telemetryEnabled') }}</span>
        <SSegmented
          :model-value="valueOf('telemetry_mode')"
          :options="sessionModes"
          :aria-label="t('settings.telemetryEnabled')"
          size="sm"
          data-testid="codex-session-mode"
          @update:model-value="pick('telemetry_mode', String($event))"
        />
      </div>
      <SHint size="xs">{{ t('session.hint') }}</SHint>
      <SAlert v-if="form.error('telemetry_mode')" tone="danger" dense>{{ form.error('telemetry_mode') }}</SAlert>
    </div>

    <SHint v-if="creating" size="xs" data-testid="codex-hub-fields-unset">{{ t('session.unsetHint') }}</SHint>
  </div>
</template>

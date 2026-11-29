<script setup lang="ts">
// Structured built-in Codex CLI User-Agent selector (OS + OS version/arch +
// terminal/shell) paired with the raw User-Agent input. Selecting an OS
// scopes both version/architecture and terminal/shell options strictly to
// authentic combinations of that OS, so an impossible cross-OS User-Agent can
// never be assembled by accident.
import { computed, ref, unref, watch } from 'vue'
import { localizedText, SButton, SField, SSelect, type SelectOption } from '@sub2api/ui'
import { useCodexHost } from './host'
import {
  buildUserAgentForOS,
  findOSPreset,
  formatPresetUserAgent,
  parsePresetUserAgent,
  pickRandomPresetUserAgent,
  UA_OS_PRESETS,
  type PresetOSId,
  type UserAgentMode
} from './uaPresets'

const props = withDefaults(
  defineProps<{
    modelValue: string
    originator?: string
    disabled?: boolean
    testidPrefix?: string
  }>(),
  { originator: '', disabled: false, testidPrefix: 'codex-ua' }
)

const emit = defineEmits<{
  (e: 'update:modelValue', value: string): void
  (e: 'focusCustom'): void
}>()

const host = useCodexHost()
const t = host.t
const locale = computed(() => {
  const raw = String(unref(host.i18n?.locale) || 'en')
  return raw.toLowerCase().startsWith('zh') ? 'zh' : raw
})

/** Keeps "Custom" selected when the operator explicitly chooses it before editing the raw input. */
const forceCustom = ref(false)

watch(
  () => props.modelValue,
  (next) => {
    if (next.trim() !== '' && parsePresetUserAgent(next).mode !== 'custom') {
      forceCustom.value = false
    }
  }
)

const parsed = computed(() => parsePresetUserAgent(props.modelValue))
const activeMode = computed<UserAgentMode>(() => (forceCustom.value ? 'custom' : parsed.value.mode))
const activeOSGroup = computed(() =>
  activeMode.value !== 'custom' && parsed.value.osId ? findOSPreset(parsed.value.osId) : undefined
)

const osOptions = computed<SelectOption[]>(() => [
  { value: 'default', label: t('agent.uaModeDefault') },
  ...UA_OS_PRESETS.map((g) => ({ value: g.id, label: localizedText(g.label, locale.value) })),
  { value: 'custom', label: t('agent.uaModeCustom') }
])

const versionOptions = computed<SelectOption[]>(() =>
  (activeOSGroup.value?.versions ?? []).map((v) => ({
    value: v.id,
    label: localizedText(v.label, locale.value)
  }))
)

const shellOptions = computed<SelectOption[]>(() =>
  (activeOSGroup.value?.shells ?? []).map((s) => ({
    value: s.token,
    label: localizedText(s.label, locale.value)
  }))
)

function onSelectMode(raw: SelectOption['value']) {
  const next = String(raw ?? 'default') as UserAgentMode
  if (next === 'default') {
    forceCustom.value = false
    if (props.modelValue !== '') emit('update:modelValue', '')
    return
  }
  if (next === 'custom') {
    forceCustom.value = true
    emit('focusCustom')
    return
  }
  forceCustom.value = false
  emit('update:modelValue', buildUserAgentForOS(next as PresetOSId, parsed.value.shellToken, props.originator))
}

function onSelectVersion(raw: SelectOption['value']) {
  const group = activeOSGroup.value
  if (!group || !raw) return
  const verId = String(raw)
  const shell = parsed.value.shellToken ?? group.shells[0].token
  emit('update:modelValue', formatPresetUserAgent(group.id, verId, shell, props.originator))
}

function onSelectShell(raw: SelectOption['value']) {
  const group = activeOSGroup.value
  if (!group || !raw) return
  const verId = parsed.value.versionId ?? group.versions[0].id
  emit('update:modelValue', formatPresetUserAgent(group.id, verId, String(raw), props.originator))
}

function onRandomize() {
  forceCustom.value = false
  emit('update:modelValue', pickRandomPresetUserAgent(props.modelValue, props.originator))
}
</script>

<template>
  <div class="cx-ua-picker" :data-testid="`${testidPrefix}-picker`">
    <div class="cx-ua-bar">
      <div class="cx-ua-os">
        <SField :label="t('agent.uaOs')" size="sm">
          <SSelect
            :model-value="activeMode"
            :options="osOptions"
            :disabled="disabled"
            size="sm"
            :data-testid="`${testidPrefix}-os`"
            @update:model-value="onSelectMode"
          />
        </SField>
      </div>
      <div class="cx-ua-random">
        <SButton
          size="sm"
          variant="secondary"
          icon="refresh"
          :disabled="disabled"
          :data-testid="`${testidPrefix}-random`"
          @click="onRandomize"
        >
          {{ t('agent.uaRandom') }}
        </SButton>
      </div>
    </div>

    <div v-if="activeOSGroup" class="cx-ua-grid" :data-testid="`${testidPrefix}-details`">
      <SField :label="t('agent.uaVersion')" size="sm">
        <SSelect
          :model-value="parsed.versionId"
          :options="versionOptions"
          :disabled="disabled"
          size="sm"
          :data-testid="`${testidPrefix}-version`"
          @update:model-value="onSelectVersion"
        />
      </SField>
      <SField :label="t('agent.uaShell')" size="sm">
        <SSelect
          :model-value="parsed.shellToken"
          :options="shellOptions"
          :disabled="disabled"
          size="sm"
          :data-testid="`${testidPrefix}-shell`"
          @update:model-value="onSelectShell"
        />
      </SField>
    </div>
  </div>
</template>

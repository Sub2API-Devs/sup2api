<script setup lang="ts">
// Structured built-in Codex CLI User-Agent selector (OS + OS version/arch +
// terminal/shell) paired with the raw User-Agent input. Selecting an OS
// scopes version/architecture and built-in terminal/shell options (starting
// with that OS's default) while also allowing a custom terminal/shell token.
import { computed, nextTick, ref, unref, watch } from 'vue'
import { localizedText, SButton, SField, SInput, SSelect, type SelectOption } from '@sub2api/ui'
import { useCodexHost } from './host'
import {
  buildUserAgentForOS,
  CUSTOM_SHELL_VALUE,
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

/** Keeps full "Custom User-Agent" selected when explicitly chosen before editing the raw input. */
const forceCustom = ref(false)
/** Keeps "Custom terminal / shell" open when explicitly chosen or while typing a custom token. */
const forceCustomShell = ref(false)
const customShellDraft = ref('')
const customShellInput = ref<{ focus?: () => void; $el?: HTMLElement }>()

const parsed = computed(() => parsePresetUserAgent(props.modelValue))
const activeMode = computed<UserAgentMode>(() => (forceCustom.value ? 'custom' : parsed.value.mode))
const activeOSGroup = computed(() =>
  activeMode.value !== 'custom' && parsed.value.osId ? findOSPreset(parsed.value.osId) : undefined
)
const showCustomShell = computed(
  () => Boolean(activeOSGroup.value) && (forceCustomShell.value || Boolean(parsed.value.customShell))
)
const activeShellValue = computed(() =>
  showCustomShell.value ? CUSTOM_SHELL_VALUE : (parsed.value.shellToken ?? activeOSGroup.value?.shells[0]?.token)
)

watch(
  () => props.modelValue,
  (next) => {
    const trimmed = next.trim()
    if (trimmed === '') {
      forceCustomShell.value = false
      customShellDraft.value = ''
      return
    }
    const p = parsePresetUserAgent(next)
    if (p.mode !== 'custom') {
      forceCustom.value = false
      if ((p.shellToken ?? '') !== customShellDraft.value.trim()) {
        customShellDraft.value = p.shellToken ?? ''
      }
    } else {
      forceCustomShell.value = false
    }
  },
  { immediate: true }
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

const shellOptions = computed<SelectOption[]>(() => [
  ...(activeOSGroup.value?.shells ?? []).map((s) => ({
    value: s.token,
    label: localizedText(s.label, locale.value)
  })),
  { value: CUSTOM_SHELL_VALUE, label: t('agent.uaShellCustomOption') }
])

function focusCustomShell() {
  nextTick(() => {
    if (typeof customShellInput.value?.focus === 'function') {
      customShellInput.value.focus()
      return
    }
    customShellInput.value?.$el?.querySelector?.('input')?.focus()
  })
}

function onSelectMode(raw: SelectOption['value']) {
  const next = String(raw ?? 'default') as UserAgentMode
  if (next === 'default') {
    forceCustom.value = false
    forceCustomShell.value = false
    if (props.modelValue !== '') emit('update:modelValue', '')
    return
  }
  if (next === 'custom') {
    forceCustom.value = true
    forceCustomShell.value = false
    emit('focusCustom')
    return
  }
  forceCustom.value = false
  forceCustomShell.value = false
  const preserveShell = parsed.value.customShell ? undefined : parsed.value.shellToken
  emit('update:modelValue', buildUserAgentForOS(next as PresetOSId, preserveShell, props.originator))
}

function onSelectVersion(raw: SelectOption['value']) {
  const group = activeOSGroup.value
  if (!group || !raw) return
  const verId = String(raw)
  const shell = showCustomShell.value ? customShellDraft.value : (parsed.value.shellToken ?? group.shells[0].token)
  emit('update:modelValue', formatPresetUserAgent(group.id, verId, shell, props.originator, showCustomShell.value))
}

function onSelectShell(raw: SelectOption['value']) {
  const group = activeOSGroup.value
  if (!group || !raw) return
  const picked = String(raw)
  if (picked === CUSTOM_SHELL_VALUE) {
    forceCustomShell.value = true
    customShellDraft.value = parsed.value.shellToken ?? ''
    focusCustomShell()
    return
  }
  forceCustomShell.value = false
  const verId = parsed.value.versionId ?? group.versions[0].id
  emit('update:modelValue', formatPresetUserAgent(group.id, verId, picked, props.originator))
}

function onCustomShellInput(raw: unknown) {
  const group = activeOSGroup.value
  if (!group) return
  const text = String(raw ?? '')
  forceCustomShell.value = true
  customShellDraft.value = text
  const verId = parsed.value.versionId ?? group.versions[0].id
  emit('update:modelValue', formatPresetUserAgent(group.id, verId, text, props.originator, true))
}

function onRandomize() {
  forceCustom.value = false
  forceCustomShell.value = false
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
          :model-value="activeShellValue"
          :options="shellOptions"
          :disabled="disabled"
          size="sm"
          :data-testid="`${testidPrefix}-shell`"
          @update:model-value="onSelectShell"
        />
      </SField>
    </div>

    <SField v-if="activeOSGroup && showCustomShell" :label="t('agent.uaShellCustom')" size="sm">
      <SInput
        ref="customShellInput"
        :model-value="customShellDraft"
        mono
        size="sm"
        autocomplete="off"
        spellcheck="false"
        :disabled="disabled"
        :placeholder="activeOSGroup.shellPlaceholder"
        :data-testid="`${testidPrefix}-shell-custom`"
        @update:model-value="onCustomShellInput"
      />
    </SField>
  </div>
</template>

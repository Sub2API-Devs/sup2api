<script setup lang="ts">
// Structured official Codex upstream identity selector (Client preset + Version
// policy + OS & architecture + Terminal identifier) with a read-only monospace
// User-Agent preview card. Automatically generates both `user_agent` and
// `originator` (`Codex Desktop` or `codex-tui`) without manual text inputs.
import { computed, nextTick, ref, unref, watch } from 'vue'
import { localizedText, SButton, SCopyButton, SField, SInput, SSelect, type SelectOption } from '@sub2api/ui'
import { useCodexHost } from './host'
import {
  CODEX_CLI_VERSION,
  CUSTOM_SHELL_VALUE,
  DEFAULT_CLIENT_PRESET_ID,
  DEFAULT_ORIGINATOR,
  findClientPreset,
  UA_CLIENT_PRESETS,
  type ClientPresetId,
  type PresetIdentity
} from './presets/catalog'
import { isFirstPartyOriginator, parsePresetUserAgent, upgradeFirstPartyUserAgent } from './presets/parser'
import {
  defaultPresetIdentity,
  formatPresetIdentity,
  pickRandomPresetIdentity,
  switchClientPreset
} from './presets/selector'

const props = withDefaults(
  defineProps<{
    userAgent: string
    originator?: string
    pinVersion?: boolean
    allowPin?: boolean
    disabled?: boolean
    testidPrefix?: string
  }>(),
  { originator: '', pinVersion: false, allowPin: false, disabled: false, testidPrefix: 'codex-ua' }
)

const emit = defineEmits<{
  (e: 'change', value: PresetIdentity): void
  (e: 'update:pinVersion', value: boolean): void
}>()

const host = useCodexHost()
const t = host.t
const locale = computed(() => {
  const raw = String(unref(host.i18n?.locale) || 'en')
  return raw.toLowerCase().startsWith('zh') ? 'zh' : raw
})

/** Keeps custom terminal token input open when explicitly picked or cleared to "". */
const forceCustomShell = ref(false)
const customShellDraft = ref('')
const customShellInput = ref<{ focus?: () => void; $el?: HTMLElement }>()

const parsed = computed(() => parsePresetUserAgent(props.userAgent, props.originator))
const isLegacyCustom = computed(() => parsed.value.mode === 'legacy')
const activePreset = computed(
  () => findClientPreset(parsed.value.presetId) ?? findClientPreset(DEFAULT_CLIENT_PRESET_ID)!
)
const showCustomShell = computed(
  () => !isLegacyCustom.value && (forceCustomShell.value || Boolean(parsed.value.customShell))
)

const activePresetValue = computed<SelectOption['value']>(() =>
  parsed.value.mode === 'preset' ? activePreset.value.id : null
)
const activePolicyValue = computed<SelectOption['value']>(() => {
  if (isLegacyCustom.value) return null
  if (props.allowPin && props.pinVersion) return 'pinned'
  return parsed.value.legacyVersion ? 'stored' : 'latest'
})
const activeVersionValue = computed<SelectOption['value']>(() =>
  parsed.value.mode === 'preset'
    ? (parsed.value.versionId ?? activePreset.value.versions[0].id)
    : null
)
const activeShellValue = computed<SelectOption['value']>(() => {
  if (isLegacyCustom.value) return null
  if (showCustomShell.value) return CUSTOM_SHELL_VALUE
  return parsed.value.shellToken ?? activePreset.value.shells[0].token
})

watch(
  () => [props.userAgent, props.originator] as const,
  ([nextUA, nextOrig]) => {
    const p = parsePresetUserAgent(nextUA, nextOrig)
    if (p.mode === 'empty' || p.mode === 'legacy') {
      forceCustomShell.value = false
      customShellDraft.value = ''
      return
    }
    if (p.customShell && (p.shellToken ?? '') !== customShellDraft.value.trim()) {
      customShellDraft.value = p.shellToken ?? ''
    }
  },
  { immediate: true }
)

const presetOptions = computed<SelectOption[]>(() =>
  UA_CLIENT_PRESETS.map((p) => ({
    value: p.id,
    label: localizedText(p.label, locale.value)
  }))
)

const policyOptions = computed<SelectOption[]>(() => {
  const latest: SelectOption = {
    value: 'latest',
    label: t('agent.uaVersionLatest', { version: CODEX_CLI_VERSION })
  }
  if (parsed.value.mode === 'preset' && parsed.value.legacyVersion) {
    const base: SelectOption[] = [
      {
        value: 'stored',
        label: t('agent.uaVersionStored', { version: parsed.value.legacyVersion }),
        disabled: true
      },
      latest
    ]
    if (props.allowPin) {
      base.push({
        value: 'pinned',
        label: t('agent.uaVersionPinned', { version: parsed.value.legacyVersion })
      })
    }
    return base
  }
  if (props.allowPin && !isLegacyCustom.value) {
    return [
      latest,
      {
        value: 'pinned',
        label: t('agent.uaVersionPinned', { version: CODEX_CLI_VERSION })
      }
    ]
  }
  return [latest]
})

const versionOptions = computed<SelectOption[]>(() =>
  activePreset.value.versions.map((v) => ({
    value: v.id,
    label: localizedText(v.label, locale.value)
  }))
)

const shellOptions = computed<SelectOption[]>(() => [
  ...activePreset.value.shells.map((s) => ({
    value: s.token,
    label: localizedText(s.label, locale.value)
  })),
  { value: CUSTOM_SHELL_VALUE, label: t('agent.uaShellCustomOption') }
])

const previewUA = computed(() => {
  const trimmed = props.userAgent.trim()
  if (!trimmed) return isLegacyCustom.value ? '—' : defaultPresetIdentity().userAgent
  return upgradeFirstPartyUserAgent(trimmed, props.pinVersion)
})

const previewCopyText = computed(() => {
  const trimmed = props.userAgent.trim()
  return trimmed ? upgradeFirstPartyUserAgent(trimmed, props.pinVersion) : ''
})

const firstPartyOriginatorPrefix = (ua: string): string => {
  const slash = ua.indexOf('/')
  if (slash <= 0) return ''
  const orig = ua.slice(0, slash).trim()
  return isFirstPartyOriginator(orig) ? orig : ''
}

const effectiveOriginator = computed(() => {
  const trimmedOrig = props.originator.trim()
  if (isLegacyCustom.value) {
    return trimmedOrig || firstPartyOriginatorPrefix(props.userAgent.trim()) || DEFAULT_ORIGINATOR
  }
  return trimmedOrig || activePreset.value.originator
})

const previewMeta = computed(() => {
  if (isLegacyCustom.value) {
    return t('agent.uaPreviewLegacyCustom', { originator: effectiveOriginator.value })
  }
  if (props.allowPin && props.pinVersion) {
    return t('agent.uaPreviewPinned', {
      originator: effectiveOriginator.value,
      version: parsed.value.legacyVersion ?? CODEX_CLI_VERSION
    })
  }
  if (parsed.value.legacyVersion) {
    return t('agent.uaPreviewLegacyVersion', {
      stored: parsed.value.legacyVersion,
      originator: effectiveOriginator.value,
      version: CODEX_CLI_VERSION
    })
  }
  return t('agent.uaPreviewAuto', {
    originator: effectiveOriginator.value,
    version: CODEX_CLI_VERSION
  })
})

function focusCustomShell() {
  nextTick(() => {
    if (typeof customShellInput.value?.focus === 'function') {
      customShellInput.value.focus()
      return
    }
    customShellInput.value?.$el?.querySelector?.('input')?.focus()
  })
}

function onSelectPreset(raw: SelectOption['value']) {
  if (!raw) return
  forceCustomShell.value = false
  customShellDraft.value = ''
  emit('change', switchClientPreset(String(raw) as ClientPresetId, parsed.value))
}

function onSelectPolicy(raw: SelectOption['value']) {
  if (raw === 'pinned') {
    if (props.allowPin) emit('update:pinVersion', true)
    return
  }
  if (raw !== 'latest') return
  if (props.allowPin && props.pinVersion) {
    emit('update:pinVersion', false)
  }
  if (!parsed.value.legacyVersion && parsed.value.mode === 'preset') return
  const preset = activePreset.value
  const verId = parsed.value.mode === 'preset' ? (parsed.value.versionId ?? preset.versions[0].id) : preset.versions[0].id
  const shell =
    parsed.value.mode === 'preset'
      ? (showCustomShell.value ? customShellDraft.value : (parsed.value.shellToken ?? preset.shells[0].token))
      : preset.shells[0].token
  emit('change', formatPresetIdentity(preset.id, verId, shell))
}

function onSelectVersion(raw: SelectOption['value']) {
  if (!raw) return
  const preset = activePreset.value
  const verId = String(raw)
  const shell =
    parsed.value.mode === 'preset'
      ? (showCustomShell.value ? customShellDraft.value : (parsed.value.shellToken ?? preset.shells[0].token))
      : preset.shells[0].token
  emit('change', formatPresetIdentity(preset.id, verId, shell))
}

function onSelectShell(raw: SelectOption['value']) {
  if (!raw) return
  const picked = String(raw)
  const preset = activePreset.value
  const verId = parsed.value.mode === 'preset' ? (parsed.value.versionId ?? preset.versions[0].id) : preset.versions[0].id
  if (picked === CUSTOM_SHELL_VALUE) {
    const initial = parsed.value.mode === 'preset' && parsed.value.customShell ? (parsed.value.shellToken ?? '') : ''
    forceCustomShell.value = true
    customShellDraft.value = initial
    emit('change', formatPresetIdentity(preset.id, verId, initial))
    focusCustomShell()
    return
  }
  forceCustomShell.value = false
  customShellDraft.value = ''
  emit('change', formatPresetIdentity(preset.id, verId, picked))
}

function onCustomShellInput(raw: unknown) {
  const text = String(raw ?? '')
  const preset = activePreset.value
  const verId = parsed.value.mode === 'preset' ? (parsed.value.versionId ?? preset.versions[0].id) : preset.versions[0].id
  forceCustomShell.value = true
  customShellDraft.value = text
  emit('change', formatPresetIdentity(preset.id, verId, text))
}

function onRandomize() {
  forceCustomShell.value = false
  customShellDraft.value = ''
  emit('change', pickRandomPresetIdentity(props.userAgent))
}
</script>

<template>
  <div class="cx-ua-picker" :data-testid="`${testidPrefix}-picker`">
    <div class="cx-ua-grid" :data-testid="`${testidPrefix}-details`">
      <SField :label="t('agent.uaPreset')" size="sm">
        <div class="cx-link-row">
          <SSelect
            :model-value="activePresetValue"
            :options="presetOptions"
            :placeholder="isLegacyCustom ? t('agent.uaLegacyOption') : undefined"
            :disabled="disabled"
            size="sm"
            class="cx-grow"
            :data-testid="`${testidPrefix}-preset`"
            @update:model-value="onSelectPreset"
          />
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
      </SField>

      <SField :label="t('agent.uaVersionPolicy')" size="sm">
        <SSelect
          :model-value="activePolicyValue"
          :options="policyOptions"
          :placeholder="isLegacyCustom ? t('agent.uaLegacyOption') : undefined"
          :disabled="disabled"
          size="sm"
          :data-testid="`${testidPrefix}-policy`"
          @update:model-value="onSelectPolicy"
        />
      </SField>

      <SField :label="t('agent.uaSystem')" size="sm">
        <SSelect
          :model-value="activeVersionValue"
          :options="versionOptions"
          :placeholder="isLegacyCustom ? t('agent.uaLegacyOption') : undefined"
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
          :placeholder="isLegacyCustom ? t('agent.uaLegacyOption') : undefined"
          :disabled="disabled"
          size="sm"
          :data-testid="`${testidPrefix}-shell`"
          @update:model-value="onSelectShell"
        />
      </SField>
    </div>

    <SField
      v-if="showCustomShell"
      :label="t('agent.uaShellCustom')"
      :hint="t('agent.uaShellCustomHint')"
      size="sm"
    >
      <SInput
        ref="customShellInput"
        :model-value="customShellDraft"
        mono
        size="sm"
        autocomplete="off"
        spellcheck="false"
        :disabled="disabled"
        :placeholder="activePreset.shellPlaceholder"
        :data-testid="`${testidPrefix}-shell-custom`"
        @update:model-value="onCustomShellInput"
      />
    </SField>

    <div class="cx-ua-preview" :data-testid="`${testidPrefix}-preview`">
      <div class="cx-ua-preview-row">
        <code class="cx-ua-preview-code" :data-testid="`${testidPrefix}-preview-ua`">{{ previewUA }}</code>
        <SCopyButton
          :text="previewCopyText"
          :label="t('agent.uaPreviewCopy')"
          icon-only
          size="sm"
          variant="ghost"
          :data-testid="`${testidPrefix}-preview-copy`"
        />
      </div>
      <div class="cx-ua-preview-meta" :data-testid="`${testidPrefix}-preview-meta`">{{ previewMeta }}</div>
    </div>
  </div>
</template>

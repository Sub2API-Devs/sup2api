<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { usePreferences } from '@/composables/usePreferences'
import {
  OFFICIAL_CLIENT_PRESETS,
  detectClientPreset,
  findOfficialPreset,
  type ClientPresetKey
} from '@/utils/presets'

const { t } = usePreferences()

const props = defineProps<{
  originator: string
  userAgent: string
  /** What empty fields fall back to: the global settings, or the built-in default. */
  inheritFrom: 'global' | 'default'
  /** Values in effect while the fields are empty, when known. */
  fallbackOriginator?: string
  fallbackUserAgent?: string
}>()

const emit = defineEmits<{
  (e: 'update:originator', val: string): void
  (e: 'update:userAgent', val: string): void
}>()

const selectedPreset = ref<ClientPresetKey>(detectClientPreset(props.originator, props.userAgent))
// Values last emitted from here. Only changes made elsewhere (load, reset) re-detect the
// preset, so an explicit "custom" choice stays even while its values match a preset.
let ownEdit: { originator: string; userAgent: string } | null = null

watch(
  () => [props.originator, props.userAgent] as const,
  ([orig, ua]) => {
    const isOwnEdit = ownEdit?.originator === orig && ownEdit.userAgent === ua
    if (isOwnEdit) return
    ownEdit = null
    selectedPreset.value = detectClientPreset(orig, ua)
  }
)

function updateIdentity(originator: string, userAgent: string) {
  ownEdit = { originator, userAgent }
  emit('update:originator', originator)
  emit('update:userAgent', userAgent)
}

const inheritCopy = computed(() =>
  props.inheritFrom === 'global'
    ? { label: t('common.followGlobal'), hint: t('identity.inheritHint') }
    : { label: t('identity.followDefault'), hint: t('identity.followDefaultHint') }
)

const preview = computed(() => ({
  originator: props.originator || props.fallbackOriginator,
  userAgent: props.userAgent || props.fallbackUserAgent
}))

const presetOptions = computed(() => {
  const list: { key: ClientPresetKey; label: string }[] = [
    { key: 'inherit', label: inheritCopy.value.label }
  ]
  for (const p of OFFICIAL_CLIENT_PRESETS) {
    list.push({ key: p.key, label: p.label })
  }
  list.push({ key: 'custom', label: t('common.custom') })
  return list
})

function onSelectPreset(val: ClientPresetKey) {
  selectedPreset.value = val
  if (val === 'inherit') {
    updateIdentity('', '')
    return
  }
  if (val === 'custom') {
    if (!props.originator && !props.userAgent) {
      const def = OFFICIAL_CLIENT_PRESETS[0]
      updateIdentity(def.originator, def.userAgent)
    }
    return
  }
  const preset = findOfficialPreset(val)
  if (preset) {
    updateIdentity(preset.originator, preset.userAgent)
  }
}
</script>

<template>
  <div class="cxh-identity-fields">
    <el-radio-group
      :model-value="selectedPreset"
      size="small"
      class="cxh-preset-radios"
      @update:model-value="(v) => onSelectPreset(v as ClientPresetKey)"
    >
      <el-radio-button v-for="opt in presetOptions" :key="opt.key" :value="opt.key">
        {{ opt.label }}
      </el-radio-button>
    </el-radio-group>

    <div v-if="selectedPreset === 'inherit'" class="cxh-identity-hint">
      {{ inheritCopy.hint }}
    </div>

    <div
      v-if="selectedPreset !== 'custom' && preview.originator && preview.userAgent"
      class="cxh-identity-preview"
    >
      <div class="cxh-preview-row">
        <span class="cxh-preview-label">Originator:</span>
        <code class="cxh-mono cxh-preview-code">{{ preview.originator }}</code>
      </div>
      <div class="cxh-preview-row">
        <span class="cxh-preview-label">User-Agent:</span>
        <code class="cxh-mono cxh-ua-code">{{ preview.userAgent }}</code>
      </div>
    </div>

    <div v-if="selectedPreset === 'custom'" class="cxh-custom-inputs">
      <div class="cxh-custom-item">
        <span class="cxh-custom-label">Originator</span>
        <el-input
          :model-value="originator"
          :placeholder="fallbackOriginator || t('identity.originatorPlaceholder')"
          clearable
          @update:model-value="(v) => updateIdentity(v, userAgent)"
        />
      </div>
      <div class="cxh-custom-item">
        <span class="cxh-custom-label">User-Agent</span>
        <el-input
          :model-value="userAgent"
          :placeholder="fallbackUserAgent || t('identity.userAgentPlaceholder')"
          clearable
          @update:model-value="(v) => updateIdentity(originator, v)"
        />
      </div>
    </div>
  </div>
</template>

<style scoped>
.cxh-identity-fields {
  width: 100%;
}

.cxh-preset-radios {
  flex-wrap: wrap;
  row-gap: 6px;
}

.cxh-identity-hint {
  margin-top: 8px;
  font-size: 12px;
  color: var(--cxh-muted);
  line-height: 1.5;
}

.cxh-identity-preview {
  margin-top: 10px;
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--cxh-code-bg);
  border: 1px solid var(--cxh-code-border);
  font-size: 12px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.cxh-preview-row {
  display: flex;
  align-items: baseline;
  gap: 8px;
  line-height: 1.45;
}

.cxh-preview-label {
  color: var(--cxh-muted);
  flex-shrink: 0;
  min-width: 74px;
}

.cxh-preview-code {
  color: var(--cxh-text);
}

.cxh-ua-code {
  word-break: break-all;
  color: var(--cxh-text);
}

.cxh-custom-inputs {
  margin-top: 10px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.cxh-custom-item {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.cxh-custom-label {
  font-size: 12px;
  color: var(--cxh-text-secondary);
  font-weight: 500;
}
</style>

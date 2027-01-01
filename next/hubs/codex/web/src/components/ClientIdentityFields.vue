<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { t } from '@/kit'
import {
  OFFICIAL_CLIENT_PRESETS,
  detectClientPreset,
  findOfficialPreset,
  type ClientPresetKey
} from '@/utils/presets'

const props = defineProps<{
  originator: string
  userAgent: string
  /** The global identity: there is nothing to follow, so a User-Agent must be given. */
  required?: boolean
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

const userAgentMissing = computed(() => props.required && !props.userAgent.trim())

const presetOptions = computed(() => {
  const list: { key: ClientPresetKey; label: string }[] = []
  if (!props.required) list.push({ key: 'inherit', label: t('common.followGlobal') })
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
      {{ t('identity.inheritHint') }}
    </div>

    <div v-else-if="selectedPreset !== 'custom'" class="cxh-identity-preview">
      <div class="cxh-preview-row">
        <span class="cxh-preview-label">Originator:</span>
        <code class="cxh-mono cxh-preview-code">{{ originator }}</code>
      </div>
      <div class="cxh-preview-row">
        <span class="cxh-preview-label">User-Agent:</span>
        <code class="cxh-mono cxh-ua-code">{{ userAgent }}</code>
      </div>
    </div>

    <div v-else class="cxh-custom-inputs">
      <div class="cxh-custom-item">
        <span class="cxh-custom-label">Originator</span>
        <el-input
          :model-value="originator"
          :placeholder="t('identity.originatorPlaceholder')"
          clearable
          @update:model-value="(v) => updateIdentity(v, userAgent)"
        />
        <span v-if="required" class="cxh-custom-hint">{{ t('identity.originatorOptionalHint') }}</span>
      </div>
      <div class="cxh-custom-item">
        <span class="cxh-custom-label">User-Agent</span>
        <el-input
          :model-value="userAgent"
          :placeholder="t('identity.userAgentPlaceholder')"
          clearable
          @update:model-value="(v) => updateIdentity(originator, v)"
        />
        <span v-if="userAgentMissing" class="cxh-custom-error" role="alert">
          {{ t('identity.userAgentRequired') }}
        </span>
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

.cxh-custom-hint,
.cxh-custom-error {
  font-size: 12px;
  line-height: 1.5;
  color: var(--cxh-muted);
}

.cxh-custom-error {
  color: var(--cxh-danger-text);
}
</style>

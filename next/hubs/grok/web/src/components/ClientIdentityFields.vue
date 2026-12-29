<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { ClientIdentity } from '@/api/types'
import { t } from '@/kit'
import {
  BUILT_IN_IDENTITY,
  IDENTITY_PRESETS,
  detectIdentityPreset,
  emptyIdentity,
  isEmptyIdentity,
  sameIdentity,
  type IdentityPresetKey
} from '@/utils/identity'

const props = defineProps<{
  modelValue: ClientIdentity
  /** What empty fields follow: the global settings, or the built-in default. */
  inheritFrom: 'global' | 'default'
  /** The identity in effect while the fields are empty, when known. */
  fallback?: ClientIdentity
}>()

const emit = defineEmits<{ (e: 'update:modelValue', val: ClientIdentity): void }>()

const selected = ref<IdentityPresetKey>(detectIdentityPreset(props.modelValue))
// The value last emitted from here. Only changes made elsewhere (load, reset) re-detect the
// preset, so an explicit "custom" choice stays even while its values match a preset.
let ownEdit: ClientIdentity | null = null

watch(
  () => props.modelValue,
  (value) => {
    if (ownEdit && sameIdentity(ownEdit, value)) return
    ownEdit = null
    selected.value = detectIdentityPreset(value)
  },
  { deep: true }
)

function update(identity: ClientIdentity): void {
  ownEdit = identity
  emit('update:modelValue', identity)
}

function select(key: IdentityPresetKey): void {
  selected.value = key
  if (key === 'inherit') update(emptyIdentity())
  else if (key !== 'custom') update({ ...IDENTITY_PRESETS.find((p) => p.key === key)!.identity })
  else if (isEmptyIdentity(props.modelValue)) update({ ...(props.fallback ?? BUILT_IN_IDENTITY) })
}

const options = computed<{ key: IdentityPresetKey; label: string }[]>(() => [
  { key: 'inherit', label: props.inheritFrom === 'global' ? t('common.followGlobal') : t('identity.followDefault') },
  ...IDENTITY_PRESETS,
  { key: 'custom', label: t('common.custom') }
])

const FIELDS = [
  { key: 'client_version', labelKey: 'identity.clientVersion' },
  { key: 'client_identifier', labelKey: 'identity.clientIdentifier' },
  { key: 'user_agent', labelKey: 'identity.userAgent' }
] as const

const placeholders = computed(() => props.fallback ?? BUILT_IN_IDENTITY)
const preview = computed(() => (selected.value === 'inherit' ? props.fallback : props.modelValue))
</script>

<template>
  <div class="cxh-identity">
    <el-radio-group
      :model-value="selected"
      size="small"
      class="cxh-identity-presets"
      @update:model-value="(v) => select(v as IdentityPresetKey)"
    >
      <el-radio-button v-for="opt in options" :key="opt.key" :value="opt.key">{{ opt.label }}</el-radio-button>
    </el-radio-group>

    <div v-if="selected === 'inherit'" class="cxh-identity-hint">
      {{ inheritFrom === 'global' ? t('identity.followGlobalHint') : t('identity.followDefaultHint') }}
    </div>

    <div v-if="selected === 'custom'" class="cxh-identity-box">
      <label v-for="field in FIELDS" :key="field.key" class="cxh-identity-input">
        <span>{{ t(field.labelKey) }}</span>
        <el-input
          :model-value="modelValue[field.key]"
          :placeholder="placeholders[field.key]"
          :data-testid="`identity-${field.key}`"
          clearable
          @update:model-value="(v: string) => update({ ...modelValue, [field.key]: v })"
        />
      </label>
    </div>
    <div v-else-if="preview" class="cxh-identity-box" data-testid="identity-preview">
      <div v-for="field in FIELDS" :key="field.key" class="cxh-identity-row">
        <span>{{ t(field.labelKey) }}</span>
        <code class="cxh-mono">{{ preview[field.key] }}</code>
      </div>
    </div>
  </div>
</template>

<style scoped>
.cxh-identity { width: 100%; }
.cxh-identity-presets { flex-wrap: wrap; row-gap: 6px; }
.cxh-identity-hint { margin-top: 8px; font-size: 12px; line-height: 1.5; color: var(--cxh-muted); }
.cxh-identity-box {
  margin-top: 10px;
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--cxh-code-bg);
  border: 1px solid var(--cxh-code-border);
  display: flex;
  flex-direction: column;
  gap: 8px;
  font-size: 12px;
  line-height: 1.45;
}
.cxh-identity-input { display: flex; flex-direction: column; gap: 4px; color: var(--cxh-text-secondary); font-weight: 500; }
.cxh-identity-row { display: flex; align-items: baseline; gap: 8px; }
.cxh-identity-row span { min-width: 96px; flex-shrink: 0; color: var(--cxh-muted); }
.cxh-identity-row code { color: var(--cxh-text); word-break: break-all; }
</style>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  CODEX_OFFICIAL_VERSION,
  OFFICIAL_CLIENT_PRESETS,
  detectClientPreset,
  findOfficialPreset,
  type ClientPresetKey
} from '@/utils/presets'

const props = withDefaults(
  defineProps<{
    originator: string
    userAgent: string
    allowInherit?: boolean
  }>(),
  {
    allowInherit: true
  }
)

const emit = defineEmits<{
  (e: 'update:originator', val: string): void
  (e: 'update:userAgent', val: string): void
}>()

const selectedPreset = ref<ClientPresetKey>(
  detectClientPreset(props.originator, props.userAgent, props.allowInherit)
)

watch(
  () => [props.originator, props.userAgent, props.allowInherit] as const,
  ([orig, ua, allowInherit]) => {
    const detected = detectClientPreset(orig, ua, allowInherit)
    if (selectedPreset.value !== 'custom' || detected !== 'custom') {
      selectedPreset.value = detected
    }
  }
)

const presetOptions = computed(() => {
  const list: { key: ClientPresetKey; label: string; desc?: string }[] = []
  if (props.allowInherit) {
    list.push({ key: 'inherit', label: '跟随全局' })
  }
  for (const p of OFFICIAL_CLIENT_PRESETS) {
    list.push({ key: p.key, label: p.label, desc: p.description })
  }
  list.push({ key: 'custom', label: '自定义' })
  return list
})

function onSelectPreset(val: ClientPresetKey) {
  selectedPreset.value = val
  if (val === 'inherit') {
    emit('update:originator', '')
    emit('update:userAgent', '')
    return
  }
  if (val === 'custom') {
    if (!props.originator && !props.userAgent) {
      const def = OFFICIAL_CLIENT_PRESETS[0]
      emit('update:originator', def.originator)
      emit('update:userAgent', def.userAgent)
    }
    return
  }
  const preset = findOfficialPreset(val)
  if (preset) {
    emit('update:originator', preset.originator)
    emit('update:userAgent', preset.userAgent)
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
      当前跟随 Codex Hub 全局客户端身份（默认官方 {{ CODEX_OFFICIAL_VERSION }} 预设），授权、请求转发、测活与配额查询保持一致。
    </div>

    <div v-else-if="selectedPreset !== 'custom'" class="cxh-identity-preview">
      <div class="cxh-preview-row">
        <span class="cxh-preview-label">Originator:</span>
        <code class="cxh-mono">{{ originator }}</code>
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
          placeholder="例如 Codex Desktop 或 codex-tui"
          clearable
          @update:model-value="(v) => emit('update:originator', v)"
        />
      </div>
      <div class="cxh-custom-item">
        <span class="cxh-custom-label">User-Agent</span>
        <el-input
          :model-value="userAgent"
          placeholder="官方 Codex 0.180.0 User-Agent 字符串"
          clearable
          @update:model-value="(v) => emit('update:userAgent', v)"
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
  background: #f8fafc;
  border: 1px solid #e2e8f0;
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
  color: #64748b;
  flex-shrink: 0;
  min-width: 74px;
}

.cxh-ua-code {
  word-break: break-all;
  color: #0f172a;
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
  color: #475569;
  font-weight: 500;
}
</style>

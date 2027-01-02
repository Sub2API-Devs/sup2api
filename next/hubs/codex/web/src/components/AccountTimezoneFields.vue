<script setup lang="ts">
import { computed } from 'vue'
import { t } from '@/kit'
import type { GptAccount } from '@/api/types'
import TimezoneSelect from './TimezoneSelect.vue'

type TimezoneMode = 'proxy' | 'global' | 'fixed'

const props = defineProps<{
  /** 'proxy', 'global' or an IANA name; empty while a timezone is still to be chosen. */
  modelValue: string
  account: GptAccount | null
}>()

const emit = defineEmits<{ (e: 'update:modelValue', val: string): void }>()

const mode = computed<TimezoneMode>(() =>
  props.modelValue === 'proxy' || props.modelValue === 'global' ? props.modelValue : 'fixed'
)
const lookupPending = computed(() => Boolean(props.account?.proxy_display) && !props.account?.proxy_timezone)

function selectMode(next: TimezoneMode) {
  emit('update:modelValue', next === 'fixed' ? '' : next)
}
</script>

<template>
  <div class="cxh-timezone-fields">
    <div class="cxh-timezone-current">
      {{ t('accountEdit.currentTimezone') }}
      <code class="cxh-mono">{{ account?.effective_timezone }}</code>
    </div>
    <el-radio-group
      :model-value="mode"
      size="small"
      @update:model-value="(v) => selectMode(v as TimezoneMode)"
    >
      <el-radio-button value="proxy">{{ t('accountEdit.timezoneProxy') }}</el-radio-button>
      <el-radio-button value="global">{{ t('common.followGlobal') }}</el-radio-button>
      <el-radio-button value="fixed">{{ t('accountEdit.timezoneFixed') }}</el-radio-button>
    </el-radio-group>

    <template v-if="mode === 'proxy'">
      <div class="cxh-timezone-hint">{{ t('accountEdit.timezoneProxyHint') }}</div>
      <div v-if="lookupPending" class="cxh-timezone-hint cxh-timezone-pending" data-testid="timezone-pending">
        {{ t('accountEdit.timezonePending') }}
      </div>
    </template>
    <div v-else-if="mode === 'global'" class="cxh-timezone-hint">{{ t('accountEdit.timezoneGlobalHint') }}</div>
    <TimezoneSelect
      v-else
      class="cxh-timezone-picker"
      :model-value="modelValue"
      @update:model-value="(v) => emit('update:modelValue', v)"
    />
  </div>
</template>

<style scoped>
.cxh-timezone-fields {
  width: 100%;
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--cxh-code-bg);
  border: 1px solid var(--cxh-code-border);
}

.cxh-timezone-current {
  font-size: 12px;
  color: var(--cxh-text-secondary);
  margin-bottom: 8px;
}

.cxh-timezone-hint {
  margin-top: 8px;
  font-size: 12px;
  color: var(--cxh-muted);
  line-height: 1.5;
}

.cxh-timezone-pending {
  color: var(--cxh-warn-text);
}

.cxh-timezone-picker {
  margin-top: 8px;
}
</style>

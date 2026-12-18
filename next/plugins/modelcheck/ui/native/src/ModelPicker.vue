<script setup lang="ts">
import { computed, ref } from 'vue'
import { SButton, SCheckbox, SHint, SInput } from '@sub2api/ui'
import { useMcHost } from './host'

// The models to verify: a checkbox per candidate (the inspectable models of
// the accounts in question) and per model already chosen, plus a field to
// add a model id by hand when `addable`.
const props = defineProps<{ modelValue: string[]; candidates: string[]; addable?: boolean; disabled?: boolean }>()
const emit = defineEmits<{ (e: 'update:modelValue', v: string[]): void }>()
const t = useMcHost().t

const shown = computed(() => [...new Set([...props.candidates, ...props.modelValue])])
const typed = ref('')

function toggle(model: string, on: boolean) {
  const rest = props.modelValue.filter(m => m !== model)
  emit('update:modelValue', on ? [...rest, model] : rest)
}

function add() {
  const ids = typed.value.split(/[\s,]+/).map(s => s.trim()).filter(Boolean)
  if (!ids.length) return
  emit('update:modelValue', [...new Set([...props.modelValue, ...ids])])
  typed.value = ''
}
</script>

<template>
  <div class="mc-models">
    <div v-if="shown.length" class="mc-model-grid">
      <SCheckbox
        v-for="m in shown"
        :key="m"
        :model-value="modelValue.includes(m)"
        :disabled="disabled"
        :data-testid="`mc-model-${m}`"
        @update:model-value="toggle(m, $event)"
      >
        <span class="mc-mono">{{ m }}</span>
      </SCheckbox>
    </div>
    <SHint v-else size="xs">{{ t('models.none') }}</SHint>
    <div v-if="addable && !disabled" class="mc-model-add">
      <SInput v-model="typed" size="sm" :placeholder="t('models.placeholder')" :aria-label="t('models.placeholder')" @keydown.enter.prevent="add" />
      <SButton size="sm" icon="plus" :disabled="!typed.trim()" @click="add">{{ t('models.add') }}</SButton>
    </div>
  </div>
</template>

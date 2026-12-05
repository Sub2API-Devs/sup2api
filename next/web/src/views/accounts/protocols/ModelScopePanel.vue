<script setup lang="ts">
// The models a protocol serves: all of them, or the chosen ones (chips of
// the account's model list, or typed when it has none). The account's only
// exit cannot be limited to chosen models; one saved so can go back to all.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SChip, SHint, SSegmented, STagInput } from '@sub2api/ui'
import type { Scope } from './protocolScope'

const props = defineProps<{
  scope: Scope
  served: readonly string[]
  models: string[]
  mapping?: Record<string, string>
  disabled?: boolean
  /** The account's only exit (useProtocolScope.onlyExit). */
  onlyExit?: boolean
}>()
const emit = defineEmits<{ scope: [Scope]; models: [string[]] }>()
const { t } = useI18n()
const locked = (value: Scope) => value === 'some' && props.onlyExit && props.scope !== 'some'
const scopes = computed(() => (['all', 'some'] as Scope[]).map(value => ({ value, label: t(`accounts.protocols.scope.${value}`), disabled: locked(value) })))
const toggle = (m: string, pick: boolean) => emit('models', pick ? [...props.served, m] : props.served.filter(x => x !== m))
</script>

<template>
  <div class="space-y-2 rounded-lg bg-surface-2 p-3" data-testid="protocol-models-panel">
    <SSegmented size="sm" :options="scopes" :model-value="scope" :disabled="disabled" @update:model-value="emit('scope', $event as Scope)" />
    <SHint v-if="onlyExit" size="xs" data-testid="protocol-only-exit">{{ t('accounts.protocols.scope.onlyExit') }}</SHint>
    <template v-if="scope === 'some'">
      <div v-if="models.length" class="flex flex-wrap gap-1.5">
        <SChip v-for="m in models" :key="m" size="xs" :pressed="served.includes(m)" :disabled="disabled" :title="mapping?.[m] ? `${m} → ${mapping[m]}` : m" @update:pressed="toggle(m, $event)">{{ m }}</SChip>
      </div>
      <STagInput v-else :model-value="[...served]" size="sm" :disabled="disabled" :placeholder="t('accounts.protocols.scope.addModel')" @update:model-value="emit('models', $event)" />
    </template>
  </div>
</template>

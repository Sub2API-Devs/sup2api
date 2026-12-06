<script setup lang="ts">
// The models a protocol serves: all of them, or the chosen ones (chips of
// the account's model list, a model's mapping as the chip's tooltip, or
// typed when the list is empty); the chips add the models it serves out of
// the list (old data), so they can be seen and taken off. The account's only
// exit cannot be limited to chosen models; one saved so can go back to all.
// An entry's panel offers to follow its exit's models instead of all.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SChip, SHint, SSegmented, STagInput, STooltip } from '@sub2api/ui'
import type { Scope } from './protocolScope'

const props = defineProps<{
  scope: Scope
  served: readonly string[]
  models: readonly string[]
  mapping?: Record<string, string>
  disabled?: boolean
  /** The account's only exit (useProtocolScope.onlyExit). */
  onlyExit?: boolean
  /** The panel of an entry: "all" is to follow its exit's models (useProtocolScope.follows). */
  entry?: boolean
}>()
const emit = defineEmits<{ scope: [Scope]; models: [string[]] }>()
const { t } = useI18n()
const locked = (value: Scope) => value === 'some' && props.onlyExit && props.scope !== 'some'
const label = (value: Scope) => t(`accounts.protocols.card.${props.entry && value === 'all' ? 'follow' : value}`)
const scopes = computed(() => (['all', 'some'] as Scope[]).map(value => ({ value, label: label(value), disabled: locked(value) })))
/** The chips: the models to choose from, then those served out of them. */
const chips = computed(() => [...new Set([...props.models, ...props.served])])
/** Where a model is mapped to, shown on its chip. */
const mapped = (m: string) => (props.mapping?.[m] ? `${m} → ${props.mapping[m]}` : undefined)
const toggle = (m: string, pick: boolean) => emit('models', pick ? [...props.served, m] : props.served.filter(x => x !== m))
</script>

<template>
  <div class="space-y-2 rounded-lg bg-surface-2 p-3" data-testid="protocol-models-panel">
    <SSegmented size="sm" :aria-label="t(`accounts.protocols.card.${entry ? 'entryModels' : 'models'}`)" :options="scopes" :model-value="scope" :disabled="disabled" @update:model-value="emit('scope', $event as Scope)" />
    <SHint v-if="onlyExit" size="xs" data-testid="protocol-only-exit">{{ t('accounts.protocols.card.onlyExit') }}</SHint>
    <template v-if="scope === 'some'">
      <div v-if="models.length" class="flex flex-wrap gap-1.5">
        <STooltip v-for="m in chips" :key="m" :content="mapped(m)">
          <SChip size="xs" :pressed="served.includes(m)" :disabled="disabled" @update:pressed="toggle(m, $event)">{{ m }}</SChip>
        </STooltip>
      </div>
      <STagInput v-else :model-value="[...served]" size="sm" :disabled="disabled" :placeholder="t('accounts.protocols.card.addModel')" @update:model-value="emit('models', $event)" />
    </template>
  </div>
</template>

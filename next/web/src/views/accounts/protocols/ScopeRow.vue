<script setup lang="ts">
// A protocol row of the protocol card (prototype): what the default slot
// names, then the models the protocol serves as a button ("all models" /
// "N models") that folds out a panel to choose them. A native protocol can
// also be closed there; a conversion is removed from the row.
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { SButton, SChip, SSegmented, STagInput } from '@sub2api/ui'
import type { ProtocolColumn } from './protocolBinding'
import type { Scope } from './protocolScope'
import type { ProtocolScope } from './useProtocolScope'

const props = defineProps<{ column: ProtocolColumn; scope: ProtocolScope; models: string[]; mapping?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
const open = ref(false)

const native = computed(() => props.column.via === 'native')
const current = computed(() => props.scope.scopeOf(props.column))
const served = computed(() => props.scope.served(props.column))
const summary = computed(() => t(current.value === 'some' ? 'accounts.protocols.scope.nModels' : `accounts.protocols.scope.${current.value}`, { n: served.value.length }))
const scopes = computed(() => (native.value ? ['all', 'some', 'off'] : ['all', 'some']).map(value => ({ value, label: t(`accounts.protocols.scope.${value}`) })))
const toggle = (m: string, on: boolean) => props.scope.setModels(props.column, on ? [...served.value, m] : served.value.filter(x => x !== m))
</script>

<template>
  <div :data-protocol="column.key">
    <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
      <slot />
      <span class="ms-auto flex items-center gap-1">
        <SButton size="xs" :variant="current === 'all' ? 'ghost' : 'secondary'" :disabled="disabled" data-testid="scope-models" @click="open = !open">{{ summary }}</SButton>
        <SButton v-if="!native" size="xs" variant="ghost" :disabled="disabled" @click="scope.setScope(column, 'off')">{{ t('accounts.protocols.scope.remove') }}</SButton>
      </span>
    </div>
    <slot name="notes" />
    <div v-if="open" class="mt-2 space-y-2 rounded-lg bg-surface-2 p-3">
      <SSegmented size="sm" :options="scopes" :model-value="current" :disabled="disabled" @update:model-value="scope.setScope(column, $event as Scope)" />
      <template v-if="current === 'some'">
        <div v-if="models.length" class="flex flex-wrap gap-1.5">
          <SChip v-for="m in models" :key="m" size="xs" :pressed="served.includes(m)" :disabled="disabled" :title="mapping?.[m] ? `${m} → ${mapping[m]}` : m" @update:pressed="toggle(m, $event)">{{ m }}</SChip>
        </div>
        <STagInput v-else :model-value="served" size="sm" :disabled="disabled" :placeholder="t('accounts.protocols.scope.addModel')" @update:model-value="scope.setModels(column, $event)" />
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
// One protocol conversion the account opens (prototype): client protocol →
// upstream protocol, its grade and what it loses, and the models it serves:
// all, or the chosen ones, picked in a panel the row folds out.
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SButton, SChip, SSegmented, STagInput } from '@sub2api/ui'
import ConversionGradeBadge from '@/components/ConversionGradeBadge.vue'
import type { ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'
import ConversionNotes from './ConversionNotes.vue'
import type { Scope } from './protocolScope'
import type { ProtocolScope } from './useProtocolScope'

const props = defineProps<{ column: ProtocolColumn; scope: ProtocolScope; models: string[]; mapping?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
const labels = useProtocolLabels()
const open = ref(false)

const c = computed(() => props.column)
const current = computed(() => props.scope.scopeOf(c.value))
const served = computed(() => props.scope.models(c.value))
const summary = computed(() => (current.value === 'all' ? t('accounts.protocols.scope.all') : t('accounts.protocols.scope.nModels', { n: served.value.length })))
const scopes = computed(() => (['all', 'some'] as Scope[]).map(value => ({ value, label: t(`accounts.protocols.scope.${value}`) })))
const thirdParty = computed(() => !!(c.value.conversion?.inbound.third_party || c.value.conversion?.outbound.third_party))
const toggle = (m: string, on: boolean) => props.scope.setModels(c.value, on ? [...served.value, m] : served.value.filter(x => x !== m))
</script>

<template>
  <li class="px-4 py-3" :data-protocol="c.key">
    <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
      <span class="text-sm font-medium text-fg">{{ labels.columnName(c) }}</span>
      <span class="text-sm text-fg-subtle">→ {{ labels.targetName(c) }}</span>
      <ConversionGradeBadge :grade="c.grade" size="xs" />
      <SBadge v-if="thirdParty" tone="warning" size="xs">{{ t('accounts.protocols.extra.thirdParty') }}</SBadge>
      <span class="ms-auto flex items-center gap-1">
        <SButton size="xs" variant="secondary" :disabled="disabled" data-testid="conversion-models" @click="open = !open">{{ summary }}</SButton>
        <SButton size="xs" variant="ghost" :disabled="disabled" @click="scope.setScope(c, 'off')">{{ t('accounts.protocols.scope.remove') }}</SButton>
      </span>
    </div>
    <ConversionNotes v-if="c.conversion" :conversion="c.conversion" class="mt-1" />
    <div v-if="open" class="mt-3 space-y-2 rounded-lg bg-surface-2 p-3">
      <SSegmented size="sm" :options="scopes" :model-value="current" :disabled="disabled" @update:model-value="scope.setScope(c, $event as Scope)" />
      <template v-if="current === 'some'">
        <div v-if="models.length" class="flex flex-wrap gap-1.5">
          <SChip v-for="m in models" :key="m" size="xs" :pressed="served.includes(m)" :disabled="disabled" :title="mapping?.[m] ? `${m} → ${mapping[m]}` : m" @update:pressed="toggle(m, $event)">{{ m }}</SChip>
        </div>
        <STagInput v-else :model-value="served" size="sm" :disabled="disabled" :placeholder="t('accounts.protocols.scope.addModel')" @update:model-value="scope.setModels(c, $event)" />
      </template>
    </div>
  </li>
</template>

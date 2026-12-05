<script setup lang="ts">
// The model matrix as one line per model (phone, or more open protocols than
// the width holds): the model, then a chip per open protocol. A model
// following the settings above shows its chips faded; touching one sets the
// model apart, as a cell of the table does.
import { useI18n } from 'vue-i18n'
import { SButton, SChip } from '@sub2api/ui'
import { columnState, protocolsOf, type ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'
import type { ProtocolEditor } from './useProtocolEdit'
import type { ProtocolScope } from './useProtocolScope'

defineProps<{ editor: ProtocolEditor; scope: ProtocolScope; rows: string[]; columns: ProtocolColumn[]; mapping?: Record<string, string>; disabled?: boolean }>()
const { t } = useI18n()
const labels = useProtocolLabels()
</script>

<template>
  <ul class="divide-y divide-line rounded-xl border border-line" data-testid="protocol-chip-rows">
    <li v-for="model in rows" :key="model" class="space-y-1.5 px-3 py-2" :data-model="model">
      <div class="flex items-center gap-2">
        <span class="min-w-0 flex-1 truncate font-mono text-xs" :title="model">{{ model }}<span v-if="mapping?.[model]" class="ms-2 font-sans text-xxs text-fg-subtle">→ {{ mapping[model] }}</span></span>
        <SButton v-if="model in editor.rules.value" size="xs" variant="ghost" :disabled="disabled" @click="scope.reset([model])">{{ t('accounts.protocols.scope.reset') }}</SButton>
        <span v-else class="text-xxs text-fg-subtle">{{ t('accounts.protocols.scope.follows') }}</span>
      </div>
      <div class="flex flex-wrap gap-1.5" :class="model in editor.rules.value ? '' : 'opacity-50'">
        <SChip
          v-for="c in columns"
          :key="c.key"
          size="xs"
          :pressed="columnState(protocolsOf(editor.rules.value, model, scope.base.value), c) === 'on'"
          :tone="c.via === 'converted' ? 'warning' : 'neutral'"
          :disabled="disabled"
          :data-protocol="c.key"
          @update:pressed="scope.toggle(model, c)"
        >{{ labels.columnName(c) }}</SChip>
      </div>
    </li>
  </ul>
</template>

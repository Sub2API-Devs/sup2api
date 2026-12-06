<script setup lang="ts">
// The exit of a protocol flow: the type's own protocol requests are sent
// upstream as, ticked to open it, with a button saying which models it
// serves that opens their panel (`panel`, the panel's id).
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SCheckbox } from '@sub2api/ui'
import ModelsButton from './ModelsButton.vue'
import type { ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'
import type { ProtocolScope } from './useProtocolScope'

const props = defineProps<{ exit: ProtocolColumn; scope: ProtocolScope; panel: string; disabled?: boolean }>()
/** Whether the panel of its models is open. */
const open = defineModel<boolean>('open', { required: true })
const { t } = useI18n()
const labels = useProtocolLabels()
const on = computed(() => props.scope.isOn(props.exit))

function tick(next: boolean) {
  props.scope.setExit(props.exit, next ? 'all' : 'off')
  if (!next) open.value = false
}
</script>

<template>
  <div class="rounded-xl border-2 px-3 py-2" :class="on ? 'border-primary-500' : 'border-dashed border-line text-fg-muted'" data-testid="protocol-exit">
    <SCheckbox :model-value="on" :disabled="disabled" :label="labels.columnName(exit)" class="font-semibold" @update:model-value="tick" />
    <div class="mt-1 flex items-center justify-between gap-2 pl-7 text-xs text-fg-subtle">
      <span>{{ t('accounts.protocols.card.flow.exit') }}</span>
      <ModelsButton v-if="on" v-model:open="open" :scope="scope.scopeOf(exit)" :count="scope.served(exit).length" :panel="panel" :disabled="disabled" />
    </div>
  </div>
</template>

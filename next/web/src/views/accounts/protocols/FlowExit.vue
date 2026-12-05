<script setup lang="ts">
// The exit of a protocol flow: the type's own protocol requests are sent
// upstream as, ticked to open it, with a button saying which models it
// serves that opens their panel (`panel`, the panel's id).
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SButton, SCheckbox } from '@sub2api/ui'
import type { ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'
import type { ProtocolScope } from './useProtocolScope'

const props = defineProps<{ exit: ProtocolColumn; scope: ProtocolScope; panel: string; disabled?: boolean }>()
/** Whether the panel of its models is open. */
const open = defineModel<boolean>('open', { required: true })
const { t } = useI18n()
const labels = useProtocolLabels()
const on = computed(() => props.scope.isOn(props.exit))
const limited = computed(() => props.scope.scopeOf(props.exit) === 'some')
const summary = computed(() => (limited.value ? t('accounts.protocols.card.nModels', { n: props.scope.served(props.exit).length }) : t('accounts.protocols.card.all')))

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
      <SButton
        v-if="on"
        size="xs"
        :variant="limited ? 'secondary' : 'ghost'"
        icon-right="chevron-down"
        :disabled="disabled"
        :aria-expanded="open"
        :aria-controls="open ? panel : undefined"
        data-testid="protocol-models"
        @click="open = !open"
      >
        {{ summary }}
      </SButton>
    </div>
  </div>
</template>

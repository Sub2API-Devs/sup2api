<script setup lang="ts">
// The button of a flow node saying which models it serves, "All models" or
// "N models" ("Chosen models" for an entry choosing them, none written yet:
// useProtocolScope.choosing), that opens their panel (`panel`, the panel's
// id): one panel open on the whole card at a time (useProtocolScope.panelOpen).
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SButton } from '@sub2api/ui'
import type { ProtocolColumn } from './protocolBinding'
import type { ProtocolScope } from './useProtocolScope'

const props = defineProps<{ column: ProtocolColumn; scope: ProtocolScope; panel: string; disabled?: boolean }>()
const { t } = useI18n()
const open = computed(() => props.scope.panelOpen(props.column))
const choosing = computed(() => props.scope.choosing(props.column))
const limited = computed(() => choosing.value || props.scope.scopeOf(props.column) === 'some')
const label = computed(() => {
  if (choosing.value) return t('accounts.protocols.card.some')
  return limited.value ? t('accounts.protocols.card.nModels', props.scope.served(props.column).length) : t('accounts.protocols.card.all')
})
</script>

<template>
  <SButton
    size="xs"
    :variant="limited ? 'secondary' : 'ghost'"
    icon-right="chevron-down"
    :disabled="disabled"
    :aria-expanded="open"
    :aria-controls="open ? panel : undefined"
    data-testid="protocol-models"
    @click="scope.setPanelOpen(column, !open)"
  >
    {{ label }}
  </SButton>
</template>

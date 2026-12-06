<script setup lang="ts">
// The button of a flow node saying which models it serves, "All models" or
// "N models", that opens their panel (`panel`, the panel's id).
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SButton } from '@sub2api/ui'
import type { Scope } from './protocolScope'

const props = defineProps<{ scope: Scope; count: number; panel: string; disabled?: boolean }>()
/** Whether the panel of its models is open. */
const open = defineModel<boolean>('open', { required: true })
const { t } = useI18n()
const limited = computed(() => props.scope === 'some')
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
    @click="open = !open"
  >
    {{ limited ? t('accounts.protocols.card.nModels', count) : t('accounts.protocols.card.all') }}
  </SButton>
</template>

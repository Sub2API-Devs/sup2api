<script setup lang="ts">
// The protocols an account type can open through a conversion, to tick
// (bulk edit, §UB.1.5): each with the protocol it is sent upstream as and the
// conversion's grade. `stale` lists ticked protocols no conversion serves
// now: they can only be picked to be taken out. The options go by what the
// protocol carries (chat, images, embeddings, ...), titled when there is
// more than one.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SCheckbox, SHint } from '@sub2api/ui'
import type { SelectableProtocol } from '@/api/types'
import ConversionGradeBadge from '@/components/ConversionGradeBadge.vue'
import { byDomain, useDomainName } from './protocolDomains'
import { useProtocolLabels } from './protocolLabels'

const props = defineProps<{ options: SelectableProtocol[]; stale?: string[]; modelValue: string[]; disabled?: boolean }>()
const emit = defineEmits<{ (e: 'update:modelValue', v: string[]): void }>()
const { t } = useI18n()
const labels = useProtocolLabels()
const domainName = useDomainName()
const groups = computed(() => byDomain(props.options, o => o.domain))

const toggle = (id: string, on: boolean) => emit('update:modelValue', on ? [...props.modelValue, id] : props.modelValue.filter(x => x !== id))
</script>

<template>
  <SHint v-if="!options.length && !stale?.length" size="xs" data-testid="extra-choices-none">{{ t('accounts.protocols.bulk.extraNone') }}</SHint>
  <ul v-else class="divide-y divide-line rounded-xl border border-line" data-testid="extra-choices">
    <template v-for="g in groups" :key="g.domain">
    <li v-if="groups.length > 1" class="bg-surface-2 px-3 py-1 text-xxs font-semibold uppercase tracking-wide text-fg-muted" :data-domain="g.domain" data-testid="extra-choices-domain">{{ domainName(g.domain) }}</li>
    <li v-for="o in g.items" :key="o.protocol" class="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2" :data-protocol="o.protocol">
      <SCheckbox :model-value="modelValue.includes(o.protocol)" :disabled="disabled" :label="labels.protocolName(o.protocol, o.label)" class="min-w-[11rem] font-medium" @update:model-value="toggle(o.protocol, $event)" />
      <span class="text-xs text-fg-muted">→ {{ labels.protocolName(o.target_protocol) }}</span>
      <ConversionGradeBadge :grade="o.grade" />
    </li>
    </template>
    <li v-for="id in stale" :key="id" class="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2" :data-protocol="id" data-stale>
      <SCheckbox :model-value="modelValue.includes(id)" :disabled="disabled" :label="labels.protocolName(id)" class="min-w-[11rem] font-medium" @update:model-value="toggle(id, $event)" />
      <SBadge tone="warning">{{ t('accounts.protocols.extraState.stale') }}</SBadge>
    </li>
  </ul>
</template>

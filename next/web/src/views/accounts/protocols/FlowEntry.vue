<script setup lang="ts">
// An entry of the protocol flow: a protocol clients call. The exit's own
// protocol, passed through, is only named (the exit is ticked instead); a
// converted one is ticked to open it, says its grade and, as a tooltip,
// what it loses. A protocol of several endpoints says how many it opens on
// a focusable badge (a note, so the name is read), listing them in the same
// tooltip and in its accessible name; a tap focuses it, which shows the
// tooltip. A long name is cut short before the badges;
// on a phone only the grade and the endpoint count are shown. The default
// slot goes on the right (the models button of a ticked converted entry),
// on a line of its own on a phone.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SCheckbox, STooltip } from '@sub2api/ui'
import ConversionGradeBadge from '@/components/ConversionGradeBadge.vue'
import type { ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'

const props = defineProps<{ column: ProtocolColumn; on: boolean; disabled?: boolean; passthrough?: boolean }>()
const emit = defineEmits<{ tick: [boolean] }>()
const { t } = useI18n()
const labels = useProtocolLabels()
const converted = computed(() => props.column.via !== 'native')
const conversion = computed(() => props.column.conversion)
const thirdParty = computed(() => !!(conversion.value?.inbound.third_party || conversion.value?.outbound.third_party))
const count = computed(() => (props.column.endpoints.length > 1 ? t('accounts.endpointCount', { n: props.column.endpoints.length }) : ''))
const endpoints = computed(() => count.value && [count.value, ...props.column.endpoints].join('\n'))
const tip = computed(() => [conversion.value?.lossy_hints?.join('\n'), endpoints.value].filter(Boolean).join('\n\n') || undefined)
</script>

<template>
  <div class="flex min-h-9 w-full min-w-0 flex-wrap items-center gap-x-2 gap-y-1 rounded-lg border px-2.5 text-sm max-sm:py-1.5 sm:h-9 sm:flex-nowrap" :class="on ? 'border-primary-500/60 bg-surface' : 'border-dashed border-line text-fg-muted'" :data-protocol="column.key">
    <STooltip :content="tip" class="min-w-0 flex-1 items-center gap-2">
      <span v-if="passthrough" class="truncate">{{ labels.columnName(column) }}</span>
      <label v-else class="flex min-w-0 items-center gap-2" :class="disabled ? 'cursor-not-allowed' : 'cursor-pointer'">
        <SCheckbox bare :model-value="on" :disabled="disabled" @update:model-value="emit('tick', $event)" />
        <span class="truncate">{{ labels.columnName(column) }}</span>
      </label>
      <span class="ml-auto flex shrink-0 items-center gap-1 text-xs text-fg-subtle">
        <template v-if="passthrough">{{ t('accounts.protocols.card.flow.direct') }}</template>
        <SBadge v-if="endpoints" size="xs" role="note" tabindex="0" :aria-label="endpoints" class="focus:outline-none focus-visible:ring-2 focus-visible:ring-primary-500/40" data-testid="protocol-endpoints">{{ count }}</SBadge>
        <ConversionGradeBadge v-if="converted" :grade="column.grade" size="xs" />
        <SBadge v-if="converted && conversion?.suggested" tone="info" size="xs" class="max-sm:hidden">{{ t('accounts.protocols.extra.suggested') }}</SBadge>
        <SBadge v-if="thirdParty" tone="warning" size="xs" class="max-sm:hidden">{{ t('accounts.protocols.extra.thirdParty') }}</SBadge>
      </span>
    </STooltip>
    <div v-if="$slots.default" class="flex shrink-0 justify-end max-sm:basis-full"><slot /></div>
  </div>
</template>

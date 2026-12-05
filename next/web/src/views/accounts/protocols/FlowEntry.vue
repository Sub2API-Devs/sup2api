<script setup lang="ts">
// An entry of the protocol flow: a protocol clients call, ticked to open it;
// a converted one says its grade and, as a tooltip, what it loses. A long
// name is cut short before the badges; on a phone only the grade is shown.
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { SBadge, SCheckbox } from '@sub2api/ui'
import ConversionGradeBadge from '@/components/ConversionGradeBadge.vue'
import type { ProtocolColumn } from './protocolBinding'
import { useProtocolLabels } from './protocolLabels'

const props = defineProps<{ column: ProtocolColumn; on: boolean; disabled?: boolean }>()
const emit = defineEmits<{ tick: [boolean] }>()
const { t, te } = useI18n()
const labels = useProtocolLabels()
const c = computed(() => props.column)
const converted = computed(() => c.value.via !== 'native')
const thirdParty = computed(() => !!(c.value.conversion?.inbound.third_party || c.value.conversion?.outbound.third_party))
const lossy = computed(() => c.value.conversion?.lossy_hints?.join('\n') || undefined)
/** What a node ticking several protocols covers ("generation + edits"), when the console names it. */
const mergedNote = computed(() => {
  const k = `accounts.protocols.scope.merged.${c.value.key.replace('.', '_')}`
  return c.value.ids.length > 1 && te(k) ? t(k) : ''
})
</script>

<template>
  <div class="flex h-9 w-full min-w-0 items-center gap-2 rounded-lg border px-2.5" :class="on ? 'border-primary-500/60 bg-surface' : 'border-dashed border-line text-fg-muted'" :title="lossy" :data-protocol="c.key">
    <SCheckbox :model-value="on" :disabled="disabled" :label="labels.columnName(c)" class="min-w-0 [&>span]:truncate" @update:model-value="emit('tick', $event)" />
    <span v-if="mergedNote" class="shrink-0 text-xs text-fg-subtle">{{ mergedNote }}</span>
    <span class="ml-auto flex shrink-0 items-center gap-1">
      <ConversionGradeBadge v-if="converted" :grade="c.grade" size="xs" />
      <SBadge v-if="converted && c.conversion?.suggested" tone="info" size="xs" class="max-sm:hidden">{{ t('accounts.protocols.extra.suggested') }}</SBadge>
      <SBadge v-if="thirdParty" tone="warning" size="xs" class="max-sm:hidden">{{ t('accounts.protocols.extra.thirdParty') }}</SBadge>
    </span>
  </div>
</template>
